//! Port of `pkg.ExecShell` (`pkg/shell.go`): the shell session over the websocket gateway, reconnecting
//! every 5 seconds until the remote shell exits (close 1000), the gateway rejects the session (1007/1008),
//! stdin fails, SIGINT or SIGTERM is received, or the user types Ctrl+C or Ctrl+D while disconnected.
//!
//! * stdin is a terminal: raw mode, the terminal size is sent in the request, input and output go through the
//!   console (Go `console.Current()`: the first of stderr, stdout, stdin that is a terminal). What is typed while
//!   disconnected never reaches a later session.
//! * otherwise (`kubectl exec -i` like): stdin / stdout are piped through, the size stays 0x0, and the end of
//!   stdin sends an EOT (0x04) so that the remote side gets EOF.
//!
//! Like Go, the terminal size is only sent when connecting (no resize handling).

use crate::ShellRequest;
use crate::console::{Console, ConsoleHandle};
use crate::paste::handle_bracketed_paste_fragmentation;
use crate::ws::{self, Frame, WsSource};
use futures_util::SinkExt;
use futures_util::StreamExt;
use is_terminal::IsTerminal;
use qovery_cmd_log::ws::{ReadError, is_agent_response_timeout, service_unavailable_message};
use qovery_core::context::go_path_error;
use qovery_log::logrus;
use std::future::Future;
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::sync::{mpsc, oneshot, watch};
use tokio::time::Instant;
use tokio_tungstenite::tungstenite::Message;

const STDIN_BUFFER_SIZE: usize = 4096;
const RECONNECT_DELAY: Duration = Duration::from_secs(5);
const PING_INTERVAL: Duration = Duration::from_secs(30);
/// Must be > 2 x PING_INTERVAL so that a healthy connection always receives a pong before the deadline fires.
const READ_TIMEOUT: Duration = Duration::from_secs(75);

/// Shared session state: Go's `ctx`/`cancel`, `userCancelled` and `normalExit`.
struct State {
    cancel: watch::Sender<bool>,
    user_cancelled: AtomicBool,
    normal_exit: AtomicBool,
    /// Where the keys typed in the terminal go; `None` while disconnected.
    open_session: Mutex<Option<mpsc::Sender<Vec<u8>>>>,
}

impl State {
    fn new() -> Self {
        State {
            cancel: watch::channel(false).0,
            user_cancelled: AtomicBool::new(false),
            normal_exit: AtomicBool::new(false),
            open_session: Mutex::new(None),
        }
    }
    fn cancel(&self) {
        self.cancel.send_replace(true);
    }
    fn stop(&self) {
        self.user_cancelled.store(true, Ordering::SeqCst);
        self.cancel();
    }
    fn open_session(&self) -> Option<mpsc::Sender<Vec<u8>>> {
        self.open_session.lock().unwrap().clone()
    }
    fn set_open_session(&self, session: Option<mpsc::Sender<Vec<u8>>>) {
        *self.open_session.lock().unwrap() = session;
    }
    /// `None` as soon as the shell is cancelled, whatever `future` waits for.
    async fn unless_cancelled<T>(&self, future: impl Future<Output = T>) -> Option<T> {
        tokio::select! {
            biased;
            _ = self.cancelled() => None,
            output = future => Some(output),
        }
    }
    fn is_cancelled(&self) -> bool {
        *self.cancel.borrow()
    }
    async fn cancelled(&self) {
        let mut rx = self.cancel.subscribe();
        let _ = rx.wait_for(|c| *c).await;
    }
    fn user_cancelled(&self) -> bool {
        self.user_cancelled.load(Ordering::SeqCst)
    }
    fn normal_exit(&self) -> bool {
        self.normal_exit.load(Ordering::SeqCst)
    }
    fn done(&self) -> bool {
        self.is_cancelled() || self.user_cancelled() || self.normal_exit()
    }
}

/// Where the remote output goes / the user input comes from: stdout / stdin, or the console in interactive mode.
#[derive(Clone, Copy)]
enum Io {
    Std,
    Console(ConsoleHandle),
}

impl Io {
    fn write(&self, data: &[u8]) -> Result<(), String> {
        let path = |p: &str| std::path::PathBuf::from(p);
        match self {
            Io::Console(c) => c
                .write_all(data)
                .map_err(|e| go_path_error("write", &path(c.name()), &e)),
            Io::Std => {
                let mut out = std::io::stdout().lock();
                out.write_all(data)
                    .and_then(|_| out.flush())
                    .map_err(|e| go_path_error("write", &path("/dev/stdout"), &e))
            }
        }
    }

    fn name(&self) -> &'static str {
        match self {
            Io::Console(c) => c.name(),
            Io::Std => "/dev/stdin",
        }
    }

    fn read(&self, buf: &mut [u8]) -> std::io::Result<usize> {
        match self {
            Io::Console(c) => c.read(buf),
            Io::Std => std::io::stdin().lock().read(buf),
        }
    }
}

/// `pkg.ExecShell(req, path)`.
pub fn exec_shell(mut req: ShellRequest, path: &str) {
    // Allocate a PTY only when stdin is a real terminal; otherwise behave like `kubectl exec -i`.
    let interactive = std::io::stdin().is_terminal();

    let mut io = Io::Std;
    let mut console = None;
    if interactive {
        let Some(mut current) = Console::current() else {
            logrus::panic("provided file is not a console");
        };
        if let Err(e) = current.set_raw() {
            logrus::fatal(format!("error while setting up console{e}"));
        }
        match current.size() {
            Ok((width, height)) => req.set_tty_size(width, height),
            Err(e) => logrus::fatal(format!("Cannot get terminal size{e}")),
        }
        io = Io::Console(current.handle());
        console = Some(current);
    }

    let rt = ws::runtime();
    rt.block_on(run(req, path, interactive, io));
    // do not wait for the blocking stdin reader thread
    rt.shutdown_background();

    if let Some(c) = console {
        c.reset();
    }
}

async fn run(req: ShellRequest, path: &str, interactive: bool, io: Io) {
    let state = Arc::new(State::new());

    #[cfg(unix)]
    {
        use tokio::signal::unix::{SignalKind, signal};
        for kind in [SignalKind::interrupt(), SignalKind::terminate()] {
            if let Ok(mut signal) = signal(kind) {
                let st = state.clone();
                tokio::spawn(async move {
                    signal.recv().await;
                    st.stop();
                });
            }
        }
    }
    // Go delivers CTRL_CLOSE_EVENT as SIGTERM on Windows, the two others as os.Interrupt
    #[cfg(windows)]
    {
        use tokio::signal::windows::{ctrl_break, ctrl_c, ctrl_close};
        if let (Ok(mut ctrl_c), Ok(mut ctrl_break), Ok(mut ctrl_close)) =
            (ctrl_c(), ctrl_break(), ctrl_close())
        {
            let st = state.clone();
            tokio::spawn(async move {
                tokio::select! {
                    _ = ctrl_c.recv() => {}
                    _ = ctrl_break.recv() => {}
                    _ = ctrl_close.recv() => {}
                }
                st.stop();
            });
        }
    }

    let (stdin_tx, mut stdin_rx) = mpsc::channel::<Vec<u8>>(1);
    {
        let st = state.clone();
        std::thread::spawn(move || {
            read_user_console(st, interactive, |buf| io.read(buf), io.name(), stdin_tx)
        });
    }

    let url = crate::query::websocket_request_url(path, &req.query());

    loop {
        if state.done() {
            logrus::info("Shell exited, not reconnecting.");
            break;
        }

        logrus::info("Attempting to (re)connect");
        let mut request_id = String::new();

        let dial = async {
            match ws::authorization_async().await {
                Ok(auth) => ws::dial(&url, &auth).await,
                Err(e) => (None, Err(e)),
            }
        };
        let (headers, conn) = state
            .unless_cancelled(dial)
            .await
            .unwrap_or_else(|| (None, Err("context canceled".to_string())));
        if let Some(h) = &headers {
            request_id = ws::header(h, "X-Qovery-Request-Id");
            logrus::info(format!("Connected to shell with requestId: {request_id}"));
        }
        let conn = match conn {
            Ok(c) => c,
            Err(e) => {
                if state.done() {
                    logrus::info("User cancelled or shell exited during connection attempt.");
                    continue;
                }
                logrus::error(format!("WebSocket connection failed: {e} {request_id}"));
                wait_to_retry(&state, RECONNECT_DELAY).await;
                continue;
            }
        };
        if interactive {
            let (tx, rx) = mpsc::channel(1);
            stdin_rx = rx;
            state.set_open_session(Some(tx));
        }

        let (local, peer) = ws::addrs(&conn);
        let (mut sink, source) = conn.split();
        let (close_tx, close_rx) = oneshot::channel::<()>();
        let mut reader = tokio::spawn(read_websocket_connection(
            state.clone(),
            source,
            request_id.clone(),
            io,
            close_rx,
            local,
            peer,
        ));
        let mut reader_finished = false;
        let mut ping = tokio::time::interval_at(Instant::now() + PING_INTERVAL, PING_INTERVAL);

        loop {
            tokio::select! {
                _ = state.cancelled() => break,
                _ = &mut reader => {
                    reader_finished = true;
                    break;
                }
                Some(msg) = stdin_rx.recv() => {
                    if let Err(e) = sink.send(Message::Binary(msg)).await {
                        logrus::error(format!("Write error:{e}"));
                        break;
                    }
                }
                _ = ping.tick() => {
                    if let Err(e) = sink.send(Message::Ping(Vec::new())).await {
                        logrus::error(format!("Ping error:{e}"));
                        break;
                    }
                }
            }
            if state.done() {
                break;
            }
        }

        if interactive {
            state.set_open_session(None);
            // Fails a blocked send, so that the stdin reader sees the next Ctrl+C
            stdin_rx.close();
        }

        // wsConn.Close(): a reader blocked on the connection fails with "use of closed network connection"
        if !reader_finished {
            let _ = close_tx.send(());
            let _ = reader.await;
        }
        drop(sink);

        if state.normal_exit() || state.user_cancelled() {
            state.cancel();
        }
        if !state.done() {
            wait_to_retry(&state, RECONNECT_DELAY).await;
        }
    }
}

fn retry_hint(delay: Duration) -> String {
    format!(
        "Retrying in {} seconds, press Ctrl+C to stop.",
        delay.as_secs()
    )
}

/// `waitToRetry`.
async fn wait_to_retry(state: &State, delay: Duration) {
    logrus::info(retry_hint(delay));
    state.unless_cancelled(tokio::time::sleep(delay)).await;
}

/// `readWebsocketConnection`.
async fn read_websocket_connection(
    state: Arc<State>,
    mut source: WsSource,
    request_id: String,
    out: Io,
    mut closed: oneshot::Receiver<()>,
    local: String,
    peer: String,
) {
    let mut deadline = Instant::now() + READ_TIMEOUT;
    loop {
        if state.is_cancelled() {
            return;
        }
        let frame = tokio::select! {
            biased;
            _ = &mut closed => {
                logrus::error(format!(
                    "error while reading on websocket {request_id}: {}  ",
                    ws::closed_connection_error(&local, &peer)
                ));
                return;
            }
            r = tokio::time::timeout_at(deadline, ws::next_frame(&mut source)) => r,
        };
        let frame = match frame {
            Err(_) => {
                logrus::error(format!(
                    "error while reading on websocket {request_id}: {}  ",
                    ws::read_timeout_error(&local, &peer)
                ));
                return;
            }
            Ok(f) => f,
        };
        match frame {
            Ok(Frame::Pong) => deadline = Instant::now() + READ_TIMEOUT,
            Ok(Frame::Text(_)) => continue,
            Ok(Frame::Binary(msg)) => {
                if let Err(e) = out.write(&msg) {
                    logrus::error(format!("error while writing in console: {e}"));
                    return;
                }
            }
            Err(ReadError::Other(e)) => {
                logrus::error(format!(
                    "error while reading on websocket {request_id}: {e}  "
                ));
                return;
            }
            Err(err @ ReadError::Close(_)) => {
                let ReadError::Close(c) = &err else {
                    unreachable!()
                };
                match c.code {
                    1000 => {
                        logrus::info("** shell terminated bye **");
                        state.normal_exit.store(true, Ordering::SeqCst);
                    }
                    1007 | 1008 => {
                        logrus::error(format!(
                            "Shell connection {request_id} rejected: check your permissions or run 'qovery auth'"
                        ));
                        state.cancel();
                    }
                    _ if is_agent_response_timeout(&err) => logrus::warn(format!(
                        "Shell session {request_id} timed out while the agent was preparing your connection. Retrying..."
                    )),
                    1011 => logrus::warn(format!(
                        "{} Closing {request_id} and Retrying...",
                        service_unavailable_message("Shell")
                    )),
                    _ => logrus::error(format!("connection {request_id} closed by server: {c}")),
                }
                return;
            }
        }
    }
}

/// `HasStopKey`: whether keys read from a raw terminal hold a Ctrl+C or a Ctrl+D.
fn has_stop_key(keys: &[u8]) -> bool {
    keys.iter().any(|key| matches!(key, 0x03 | 0x04))
}

/// `readUserConsole`: runs on its own thread (blocking reads). `stdin` gets the piped input; the keys typed in a
/// terminal go to the open session.
fn read_user_console(
    state: Arc<State>,
    interactive: bool,
    mut read: impl FnMut(&mut [u8]) -> std::io::Result<usize>,
    input_name: &str,
    mut stdin: mpsc::Sender<Vec<u8>>,
) {
    let mut buffer = [0u8; STDIN_BUFFER_SIZE];
    // persistent buffer to handle fragmented bracketed paste sequences
    let mut pending: Vec<u8> = Vec::new();

    loop {
        if state.is_cancelled() || state.normal_exit() {
            return;
        }

        let count = match read(&mut buffer) {
            Ok(0) => {
                // In non-interactive mode, EOF means the input stream is exhausted but the remote command may
                // still produce output: flush the buffered bytes, then send EOT (0x04) so that the remote PTY
                // propagates EOF to the remote process. The websocket stays open to drain the remote output.
                if !interactive {
                    if !pending.is_empty()
                        && stdin.blocking_send(std::mem::take(&mut pending)).is_err()
                    {
                        return;
                    }
                    let _ = stdin.blocking_send(vec![0x04]);
                    return;
                }
                logrus::error("error while reading on console:EOF");
                state.cancel();
                return;
            }
            Ok(n) => n,
            Err(e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(e) => {
                let e = go_path_error("read", std::path::Path::new(input_name), &e);
                logrus::error(format!("error while reading on console:{e}"));
                state.cancel();
                return;
            }
        };

        // In an open session Ctrl+C goes to the remote process, to kill commands inside the container
        if interactive {
            let Some(session) = state.open_session() else {
                if has_stop_key(&buffer[..count]) {
                    state.stop();
                    return;
                }
                continue;
            };
            if !session.same_channel(&stdin) {
                stdin = session;
                pending.clear();
            }
        }

        let mut data = std::mem::take(&mut pending);
        data.extend_from_slice(&buffer[..count]);

        let (to_send, rest) = handle_bracketed_paste_fragmentation(&data);
        pending = rest;

        // In a terminal, a failed send is a session that ended: its keys are dropped
        if !to_send.is_empty() && stdin.blocking_send(to_send).is_err() && !interactive {
            return;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc as std_mpsc;

    struct Keyboard {
        keys: std_mpsc::Sender<Vec<u8>>,
        /// A message each time the reader waits for keys.
        idle: std_mpsc::Receiver<()>,
    }

    impl Keyboard {
        /// Returns once the reader handled `keys`: it waits for the next ones, or stopped.
        fn press(&self, keys: &[u8]) {
            self.keys.send(keys.to_vec()).unwrap();
            let _ = self.idle.recv();
        }
    }

    fn start_reader(state: &Arc<State>, interactive: bool) -> (Keyboard, mpsc::Receiver<Vec<u8>>) {
        let (keys, typed) = std_mpsc::channel::<Vec<u8>>();
        let (idle_tx, idle) = std_mpsc::channel();
        let (stdin_tx, stdin_rx) = mpsc::channel(1);
        let state = state.clone();
        std::thread::spawn(move || {
            let read = |buf: &mut [u8]| {
                let _ = idle_tx.send(());
                let keys = typed.recv().unwrap_or_default();
                buf[..keys.len()].copy_from_slice(&keys);
                Ok(keys.len())
            };
            read_user_console(state, interactive, read, "/dev/stdin", stdin_tx);
        });
        idle.recv().unwrap();
        (Keyboard { keys, idle }, stdin_rx)
    }

    fn open_session(state: &State) -> mpsc::Receiver<Vec<u8>> {
        let (tx, rx) = mpsc::channel(1);
        state.set_open_session(Some(tx));
        rx
    }

    #[test]
    fn stop_keys() {
        for keys in [&b"\x03"[..], b"\x04", b"ls\x03"] {
            assert!(has_stop_key(keys), "{keys:?}");
        }
        for keys in [&b""[..], b"ls\r", b"\x1b[200~"] {
            assert!(!has_stop_key(keys), "{keys:?}");
        }
    }

    #[test]
    fn a_stop_key_typed_while_disconnected_stops_the_shell() {
        for key in [b"\x03", b"\x04"] {
            let state = Arc::new(State::new());
            let (keyboard, _stdin) = start_reader(&state, true);

            keyboard.press(key);

            assert!(state.user_cancelled() && state.is_cancelled(), "{key:?}");
        }
    }

    #[test]
    fn keys_typed_while_disconnected_never_reach_a_later_session() {
        let state = Arc::new(State::new());
        let (keyboard, _stdin) = start_reader(&state, true);

        keyboard.press(b"typed while down");
        let mut session = open_session(&state);
        keyboard.press(b"live");

        assert_eq!(session.blocking_recv().unwrap(), b"live");
        assert!(!state.done());
    }

    #[test]
    fn a_live_session_receives_the_stop_keys() {
        let state = Arc::new(State::new());
        let (keyboard, _stdin) = start_reader(&state, true);
        let mut session = open_session(&state);

        for key in [b"\x03", b"\x04"] {
            keyboard.press(key);
            assert_eq!(session.blocking_recv().unwrap(), key);
        }

        assert!(!state.done());
    }

    #[test]
    fn keys_a_session_did_not_take_are_dropped_when_it_ends() {
        let state = Arc::new(State::new());
        let (keyboard, _stdin) = start_reader(&state, true);
        let mut ended = open_session(&state);
        keyboard.press(b"buffered");
        keyboard.keys.send(b"blocked".to_vec()).unwrap();

        state.set_open_session(None);
        ended.close();
        keyboard.idle.recv().unwrap();
        let mut session = open_session(&state);
        keyboard.press(b"live");

        assert_eq!(session.blocking_recv().unwrap(), b"live");
    }

    #[test]
    fn an_escape_held_for_a_session_is_dropped_when_it_ends() {
        let state = Arc::new(State::new());
        let (keyboard, _stdin) = start_reader(&state, true);
        let _ended = open_session(&state);
        keyboard.press(b"\x1b");

        let mut session = open_session(&state);
        keyboard.press(b"live");

        assert_eq!(session.blocking_recv().unwrap(), b"live");
    }

    #[test]
    fn piped_input_waits_for_a_session_then_sends_eot() {
        let state = Arc::new(State::new());
        let (keyboard, mut stdin) = start_reader(&state, false);

        keyboard.press(b"echo \x03\n");
        drop(keyboard);

        assert_eq!(stdin.blocking_recv().unwrap(), b"echo \x03\n");
        assert_eq!(stdin.blocking_recv().unwrap(), b"\x04");
        assert!(!state.done());
    }

    #[tokio::test]
    async fn a_stop_ends_the_wait_and_the_dial() {
        let state = State::new();
        let stopped = async {
            tokio::join!(
                wait_to_retry(&state, Duration::from_secs(3600)),
                state.unless_cancelled(std::future::pending::<()>()),
                async { state.stop() },
            )
        };

        let (_, dialed, _) = tokio::time::timeout(Duration::from_secs(1), stopped)
            .await
            .expect("still waiting 1 s after the stop");

        assert!(dialed.is_none());
    }

    #[test]
    fn retry_hint_text() {
        assert_eq!(
            retry_hint(RECONNECT_DELAY),
            "Retrying in 5 seconds, press Ctrl+C to stop."
        );
    }
}
