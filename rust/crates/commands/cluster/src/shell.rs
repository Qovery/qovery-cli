//! Websocket helpers with gorilla/websocket compatible errors, and a local port of `pkg.ExecShell`
//! (pkg/shell.go, pkg/wserror.go) used by `cluster debug-pod`.
//!
//! `pkg.ExecShell` is shared with the `shell` command: this is a private copy (to be moved to a shared crate),
//! with the same reconnect schedule, give-up and `external_request_id`.

use futures_util::{SinkExt, StreamExt};
use is_terminal::IsTerminal;
use std::future::Future;
use std::io::{Read, Write};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};
use std::time::Duration;
use tokio::sync::{mpsc, watch};
use tokio_tungstenite::tungstenite::{
    self, Message, client::IntoClientRequest, protocol::frame::coding::CloseCode,
};

pub type WsStream =
    tokio_tungstenite::WebSocketStream<tokio_tungstenite::MaybeTlsStream<tokio::net::TcpStream>>;

const STDIN_BUFFER_SIZE: usize = 4096;
/// The first wait before a reconnect; each failed attempt in a row doubles the next one, up to
/// `MAX_RECONNECT_DELAY`.
const RECONNECT_DELAY: Duration = Duration::from_secs(5);
const MAX_RECONNECT_DELAY: Duration = Duration::from_secs(60);
/// Failed attempts in a row that end the shell: each attempt passes the gateway's permission check, and each
/// check writes an audit entry.
const MAX_FAILED_ATTEMPTS: u32 = 8;
/// Overrides `RECONNECT_DELAY` with a Go duration up to `MAX_RECONNECT_DELAY`, the later waits scaling with it.
const RECONNECT_DELAY_ENV: &str = "QOVERY_SHELL_RECONNECT_DELAY";
const PING_INTERVAL: Duration = Duration::from_secs(30);
const READ_TIMEOUT: Duration = Duration::from_secs(75);

/// The websocket url of `path` with an already encoded query (`utils.WebsocketUrl() + path`).
pub fn ws_url(path: &str, raw_query: &str) -> String {
    let base = qovery_core::client::websocket_url();
    if raw_query.is_empty() {
        format!("{base}{path}")
    } else {
        format!("{base}{path}?{raw_query}")
    }
}

/// Go dial error (`dial tcp host:port: connect: connection refused`).
fn go_dial_error(url: &str, e: &std::io::Error) -> String {
    let (host, port) = match url::Url::parse(url) {
        Ok(u) => {
            let host = u.host_str().unwrap_or_default().to_string();
            let port = u.port_or_known_default().unwrap_or(80);
            let host = if host.contains(':') && !host.starts_with('[') {
                format!("[{host}]")
            } else {
                host
            };
            (host, port)
        }
        Err(_) => (String::new(), 0),
    };
    let reason = match e.kind() {
        std::io::ErrorKind::ConnectionRefused => "connect: connection refused".to_string(),
        std::io::ErrorKind::TimedOut => "i/o timeout".to_string(),
        _ => {
            let s = e.to_string();
            match s.find(" (os error") {
                Some(i) => s[..i].to_lowercase(),
                None => s,
            }
        }
    };
    format!("dial tcp {host}:{port}: {reason}")
}

/// Result of a websocket dial: the connection, or the error with the HTTP response headers when one was received.
pub struct DialError {
    pub message: String,
    pub request_id: Option<String>,
}

/// `websocket.DefaultDialer.Dial(url, {"Authorization": ...})`.
pub async fn dial(url: &str, authorization: &str) -> Result<(WsStream, Option<String>), DialError> {
    let mut request = url.into_client_request().map_err(|e| DialError {
        message: e.to_string(),
        request_id: None,
    })?;
    if let Ok(v) = authorization.parse() {
        request.headers_mut().insert("Authorization", v);
    }
    match tokio_tungstenite::connect_async(request).await {
        Ok((ws, resp)) => {
            let rid = resp
                .headers()
                .get("X-Qovery-Request-Id")
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default()
                .to_string();
            Ok((ws, Some(rid)))
        }
        Err(tungstenite::Error::Http(resp)) => {
            let rid = resp
                .headers()
                .get("X-Qovery-Request-Id")
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default()
                .to_string();
            Err(DialError {
                message: "websocket: bad handshake".to_string(),
                request_id: Some(rid),
            })
        }
        Err(tungstenite::Error::Io(e)) => Err(DialError {
            message: go_dial_error(url, &e),
            request_id: None,
        }),
        Err(e) => Err(DialError {
            message: e.to_string(),
            request_id: None,
        }),
    }
}

/// `local->peer` addresses of the TCP connection, as printed in Go `*net.OpError`s.
fn addrs(ws: &WsStream) -> (String, String) {
    let tcp = match ws.get_ref() {
        tokio_tungstenite::MaybeTlsStream::Plain(s) => Some(s),
        tokio_tungstenite::MaybeTlsStream::Rustls(s) => Some(s.get_ref().0),
        _ => None,
    };
    let fmt =
        |a: std::io::Result<std::net::SocketAddr>| a.map(|a| a.to_string()).unwrap_or_default();
    match tcp {
        Some(s) => (fmt(s.local_addr()), fmt(s.peer_addr())),
        None => (String::new(), String::new()),
    }
}

/// The error of a read that hit its deadline.
fn read_timeout_error(local: &str, peer: &str) -> String {
    format!("read tcp {local}->{peer}: i/o timeout")
}

/// gorilla `CloseError`.
#[derive(Debug, Clone)]
pub struct CloseError {
    pub code: u16,
    pub text: String,
}

impl std::fmt::Display for CloseError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        let name = match self.code {
            1000 => " (normal)",
            1001 => " (going away)",
            1002 => " (protocol error)",
            1003 => " (unsupported data)",
            1005 => " (no status)",
            1006 => " (abnormal closure)",
            1007 => " (invalid payload data)",
            1008 => " (policy violation)",
            1009 => " (message too big)",
            1010 => " (mandatory extension missing)",
            1011 => " (internal server error)",
            1015 => " (TLS handshake error)",
            _ => "",
        };
        write!(f, "websocket: close {}{}", self.code, name)?;
        if !self.text.is_empty() {
            write!(f, ": {}", self.text)?;
        }
        Ok(())
    }
}

/// A message read like gorilla's `ReadMessage`: close frames are errors.
pub enum ReadResult {
    Text(Vec<u8>),
    Binary(Vec<u8>),
    Close(CloseError),
    Err(String),
}

/// Read the next data message (ping/pong are handled by tungstenite).
pub async fn read_message(ws: &mut WsStream) -> ReadResult {
    loop {
        match ws.next().await {
            None => {
                return ReadResult::Close(CloseError {
                    code: 1006,
                    text: "unexpected EOF".to_string(),
                });
            }
            Some(Ok(Message::Text(t))) => return ReadResult::Text(t.as_bytes().to_vec()),
            Some(Ok(Message::Binary(b))) => return ReadResult::Binary(b.to_vec()),
            Some(Ok(Message::Close(frame))) => {
                return ReadResult::Close(match frame {
                    Some(f) => CloseError {
                        code: u16::from(f.code),
                        text: f.reason.to_string(),
                    },
                    None => CloseError {
                        code: u16::from(CloseCode::Status),
                        text: String::new(),
                    },
                });
            }
            Some(Ok(_)) => continue,
            Some(Err(tungstenite::Error::ConnectionClosed))
            | Some(Err(tungstenite::Error::AlreadyClosed)) => {
                return ReadResult::Close(CloseError {
                    code: 1006,
                    text: String::new(),
                });
            }
            Some(Err(tungstenite::Error::Protocol(
                tungstenite::error::ProtocolError::ResetWithoutClosingHandshake,
            ))) => {
                return ReadResult::Err("unexpected EOF".to_string());
            }
            Some(Err(e)) => return ReadResult::Err(e.to_string()),
        }
    }
}

/// `IsAgentResponseTimeout`.
pub fn is_agent_response_timeout(e: &CloseError) -> bool {
    e.code == 1011
        && (e.text.contains("exceeded for receiving agent response")
            || e.text.contains("while connecting to pod")
            || e.text.contains("while setting up port forward")
            || e.text.contains("Retry budget exhausted"))
}

/// `ServiceUnavailableMessage(feature)`.
pub fn service_unavailable_message(feature: &str) -> String {
    format!(
        "{feature} is not available. Please verify that the cluster hosting this service is running and healthy."
    )
}

/// `isPotentialBracketedPastePrefix`.
fn is_potential_bracketed_paste_prefix(data: &[u8]) -> bool {
    const START: [u8; 6] = [0x1b, b'[', b'2', b'0', b'0', b'~'];
    const END: [u8; 6] = [0x1b, b'[', b'2', b'0', b'1', b'~'];
    if data.is_empty() || data.len() >= 6 {
        return false;
    }
    data.iter().enumerate().all(|(i, b)| *b == START[i])
        || data.iter().enumerate().all(|(i, b)| *b == END[i])
}

/// `handleBracketedPasteFragmentation`: (data to send, pending bytes of an incomplete sequence).
pub fn handle_bracketed_paste_fragmentation(data: &[u8]) -> (Vec<u8>, Vec<u8>) {
    if data.is_empty() {
        return (Vec::new(), Vec::new());
    }
    for check_len in 1..6 {
        if check_len > data.len() {
            break;
        }
        let tail = &data[data.len() - check_len..];
        if is_potential_bracketed_paste_prefix(tail) {
            return (data[..data.len() - check_len].to_vec(), tail.to_vec());
        }
    }
    (data.to_vec(), Vec::new())
}

/// Terminal raw mode, restored on drop (`console.Current().SetRaw()` / `Reset()`).
struct RawMode;

impl Drop for RawMode {
    fn drop(&mut self) {
        let _ = crossterm::terminal::disable_raw_mode();
    }
}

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

/// Port of `pkg.ExecShell(req, path)`: `query` builds the encoded query string from the tty size and the
/// `external_request_id` of the run.
pub fn exec_shell(query: &dyn Fn(u16, u16, &str) -> String, path: &str) {
    let rt = tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
        .expect("tokio runtime");
    rt.block_on(exec_shell_async(query, path));
    rt.shutdown_background();
}

async fn exec_shell_async(query: &dyn Fn(u16, u16, &str) -> String, path: &str) {
    let state = Arc::new(State::new());
    // Every dial of the run carries it, so that the gateway's logs tie the attempts of a run together
    let session_id = uuid::Uuid::new_v4().to_string();
    let mut attempts = Attempts::new(first_reconnect_delay());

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

    let interactive = std::io::stdin().is_terminal();
    let (mut width, mut height) = (0u16, 0u16);
    let _raw = if interactive {
        if let Err(e) = crossterm::terminal::enable_raw_mode() {
            qovery_log::logrus::fatal(format!("error while setting up console{e}"));
        }
        match crossterm::terminal::size() {
            Ok((w, h)) => {
                width = w;
                height = h;
            }
            Err(e) => qovery_log::logrus::fatal(format!("Cannot get terminal size{e}")),
        }
        Some(RawMode)
    } else {
        None
    };

    let (stdin_tx, mut stdin_rx) = mpsc::channel::<Vec<u8>>(1);
    {
        let st = state.clone();
        std::thread::spawn(move || {
            read_user_console(st, interactive, |buf| std::io::stdin().read(buf), stdin_tx)
        });
    }

    loop {
        if state.done() {
            qovery_log::logrus::info("Shell exited, not reconnecting.");
            break;
        }
        qovery_log::logrus::info("Attempting to (re)connect");

        let dial_unless_cancelled = state.unless_cancelled(async {
            // On its own thread: a blocking token lookup would hold back the cancellation
            let authorization = tokio::task::spawn_blocking(qovery_core::auth::authorization)
                .await
                .unwrap_or_else(|e| Err(e.to_string()));
            match authorization {
                Err(e) => Err(DialError {
                    message: e,
                    request_id: None,
                }),
                Ok(authorization) => {
                    dial(
                        &ws_url(path, &query(width, height, &session_id)),
                        &authorization,
                    )
                    .await
                }
            }
        });
        let dial_result = dial_unless_cancelled.await.unwrap_or_else(|| {
            Err(DialError {
                message: "context canceled".to_string(),
                request_id: None,
            })
        });
        let (ws, request_id) = match dial_result {
            Ok((ws, rid)) => {
                let rid = rid.unwrap_or_default();
                qovery_log::logrus::info(format!("Connected to shell with requestId: {rid}"));
                (ws, rid)
            }
            Err(e) => {
                let rid = e.request_id.clone().unwrap_or_default();
                if e.request_id.is_some() {
                    qovery_log::logrus::info(format!("Connected to shell with requestId: {rid}"));
                }
                if state.done() {
                    qovery_log::logrus::info(
                        "User cancelled or shell exited during connection attempt.",
                    );
                    continue;
                }
                qovery_log::logrus::error(format!(
                    "WebSocket connection failed: {} {}",
                    e.message, rid
                ));
                retry_after_failure(&state, &mut attempts, &e.message).await;
                continue;
            }
        };
        if interactive {
            let (tx, rx) = mpsc::channel(1);
            stdin_rx = rx;
            state.set_open_session(Some(tx));
        }

        let (local, peer) = addrs(&ws);
        let (mut sink, mut stream) = ws.split();
        let (done_tx, mut done_rx) = tokio::sync::oneshot::channel::<()>();
        let end = Arc::new(Mutex::new(SessionEnd::default()));
        let reader = {
            let state = state.clone();
            let request_id = request_id.clone();
            let end = end.clone();
            tokio::spawn(async move {
                let _done = done_tx;
                let mut out = std::io::stdout();
                let ended = |reason: String| end.lock().unwrap().reason = reason;
                loop {
                    let next = match tokio::time::timeout(READ_TIMEOUT, stream.next()).await {
                        Ok(n) => n,
                        Err(_) => {
                            let reason = read_timeout_error(&local, &peer);
                            qovery_log::logrus::error(format!(
                                "error while reading on websocket {request_id}: {reason}  "
                            ));
                            ended(reason);
                            return;
                        }
                    };
                    let close = match next {
                        Some(Ok(Message::Binary(b))) => {
                            end.lock().unwrap().output = true;
                            if let Err(e) = out.write_all(&b).and_then(|_| out.flush()) {
                                qovery_log::logrus::error(format!(
                                    "error while writing in console: {e}"
                                ));
                                return;
                            }
                            continue;
                        }
                        Some(Ok(Message::Close(frame))) => match frame {
                            Some(f) => CloseError {
                                code: u16::from(f.code),
                                text: f.reason.to_string(),
                            },
                            None => CloseError {
                                code: 1005,
                                text: String::new(),
                            },
                        },
                        Some(Ok(_)) => continue,
                        None => CloseError {
                            code: 1006,
                            text: "unexpected EOF".to_string(),
                        },
                        Some(Err(e)) => {
                            qovery_log::logrus::error(format!(
                                "error while reading on websocket {request_id}: {e}  "
                            ));
                            ended(e.to_string());
                            return;
                        }
                    };
                    on_close(&state, &close, &request_id);
                    ended(close.to_string());
                    return;
                }
            })
        };

        let mut write_error = None;
        let mut ping = tokio::time::interval(PING_INTERVAL);
        ping.tick().await;
        loop {
            if state.done() {
                break;
            }
            tokio::select! {
                _ = state.cancelled() => break,
                _ = &mut done_rx => break,
                Some(msg) = stdin_rx.recv() => {
                    if let Err(e) = sink.send(Message::Binary(msg)).await {
                        qovery_log::logrus::error(format!("Write error:{e}"));
                        write_error = Some(e.to_string());
                        break;
                    }
                }
                _ = ping.tick() => {
                    if let Err(e) = sink.send(Message::Ping(Vec::new())).await {
                        qovery_log::logrus::error(format!("Ping error:{e}"));
                        write_error = Some(e.to_string());
                        break;
                    }
                }
            }
        }
        if interactive {
            state.set_open_session(None);
            // Fails a blocked send, so that the stdin reader sees the next Ctrl+C
            stdin_rx.close();
        }
        let _ = sink.close().await;
        reader.abort();
        let session_end = std::mem::take(&mut *end.lock().unwrap());

        if state.normal_exit() || state.user_cancelled() {
            state.cancel();
        }
        if state.done() {
            continue;
        }
        if session_end.output {
            wait_to_retry(&state, attempts.succeeded()).await;
            continue;
        }
        let reason = write_error.unwrap_or(session_end.reason);
        retry_after_failure(&state, &mut attempts, &reason).await;
    }
    let _ = std::io::stdout().flush();
}

/// What a close frame does to the shell: 1000 ends it, 1007 and 1008 refuse it for good, the others retry.
fn on_close(state: &State, close: &CloseError, request_id: &str) {
    match close.code {
        1000 => {
            qovery_log::logrus::info("** shell terminated bye **");
            state.normal_exit.store(true, Ordering::SeqCst);
        }
        1007 | 1008 => {
            qovery_log::logrus::error(format!(
                "Shell connection {request_id} rejected: check your permissions or run 'qovery auth'"
            ));
            state.cancel();
        }
        _ if is_agent_response_timeout(close) => qovery_log::logrus::warn(format!(
            "Shell session {request_id} timed out while the agent was preparing your connection. Retrying..."
        )),
        1011 => qovery_log::logrus::warn(format!(
            "{} Closing {request_id} and Retrying...",
            service_unavailable_message("Shell")
        )),
        _ => {
            qovery_log::logrus::error(format!("connection {request_id} closed by server: {close}"))
        }
    }
}

/// How a connection ended: whether the remote shell sent anything, and the error that closed it.
#[derive(Debug, Default)]
struct SessionEnd {
    output: bool,
    reason: String,
}

/// The failed attempts in a row of one run, and the wait before the next attempt.
struct Attempts {
    first_delay: Duration,
    failures: u32,
}

impl Attempts {
    fn new(first_delay: Duration) -> Self {
        Attempts {
            first_delay,
            failures: 0,
        }
    }

    /// The wait after one more failed attempt, or `None` to give up.
    fn failed(&mut self) -> Option<Duration> {
        self.failures += 1;
        (self.failures < MAX_FAILED_ATTEMPTS).then(|| retry_delay(self.first_delay, self.failures))
    }

    /// The wait after a session that showed output: the next attempt starts a new series.
    fn succeeded(&mut self) -> Duration {
        self.failures = 0;
        retry_delay(self.first_delay, 1)
    }
}

/// `retryDelay`: the wait after `failures` failed attempts in a row (from 1), `first` doubled at each failure, at
/// most `MAX_RECONNECT_DELAY / RECONNECT_DELAY` times `first`. It saturates instead of overflowing.
fn retry_delay(first: Duration, failures: u32) -> Duration {
    let ceiling =
        first.saturating_mul((MAX_RECONNECT_DELAY.as_secs() / RECONNECT_DELAY.as_secs()) as u32);
    let mut delay = first;
    for _ in 1..failures {
        if delay >= ceiling {
            break;
        }
        delay = delay.saturating_mul(2);
    }
    delay.min(ceiling)
}

/// `firstReconnectDelay`: `RECONNECT_DELAY`, or the Go duration set in `RECONNECT_DELAY_ENV` when it is positive and
/// at most `MAX_RECONNECT_DELAY`.
fn first_reconnect_delay() -> Duration {
    first_reconnect_delay_from(&std::env::var(RECONNECT_DELAY_ENV).unwrap_or_default())
}

fn first_reconnect_delay_from(value: &str) -> Duration {
    match qovery_log::gofmt::parse_duration(value) {
        Ok(delay) if !delay.is_zero() && delay <= MAX_RECONNECT_DELAY => delay,
        _ => RECONNECT_DELAY,
    }
}

/// Waits before the next attempt, or gives up and cancels the shell after `MAX_FAILED_ATTEMPTS` failed ones in a row.
async fn retry_after_failure(state: &State, attempts: &mut Attempts, reason: &str) {
    match attempts.failed() {
        Some(delay) => wait_to_retry(state, delay).await,
        None => {
            qovery_log::logrus::error(give_up_message(reason));
            state.cancel();
        }
    }
}

fn give_up_message(reason: &str) -> String {
    format!(
        "Shell connection failed {MAX_FAILED_ATTEMPTS} times in a row, last error: {reason}. Run the command again."
    )
}

/// The `%g` of Go's `delay.Seconds()`.
fn retry_hint(delay: Duration) -> String {
    format!(
        "Retrying in {} seconds, press Ctrl+C to stop.",
        delay.as_secs_f64()
    )
}

/// `waitToRetry`.
async fn wait_to_retry(state: &State, delay: Duration) {
    qovery_log::logrus::info(retry_hint(delay));
    state.unless_cancelled(tokio::time::sleep(delay)).await;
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
    mut stdin: mpsc::Sender<Vec<u8>>,
) {
    let mut buffer = vec![0u8; STDIN_BUFFER_SIZE];
    let mut pending: Vec<u8> = Vec::new();
    loop {
        if state.is_cancelled() || state.normal_exit() {
            return;
        }
        let count = match read(&mut buffer) {
            Ok(0) if !interactive => {
                if !pending.is_empty() && stdin.blocking_send(pending).is_err() {
                    return;
                }
                let _ = stdin.blocking_send(vec![0x04]);
                return;
            }
            Ok(0) => {
                qovery_log::logrus::error("error while reading on console:EOF");
                state.cancel();
                return;
            }
            Ok(n) => n,
            Err(e) => {
                qovery_log::logrus::error(format!("error while reading on console:{e}"));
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
            read_user_console(state, interactive, read, stdin_tx);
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
        assert_eq!(
            retry_hint(MAX_RECONNECT_DELAY),
            "Retrying in 60 seconds, press Ctrl+C to stop."
        );
        assert_eq!(
            retry_hint(Duration::from_millis(120)),
            "Retrying in 0.12 seconds, press Ctrl+C to stop."
        );
    }

    fn secs(waits: &[u64]) -> Vec<Duration> {
        waits.iter().copied().map(Duration::from_secs).collect()
    }

    #[test]
    fn failed_attempts_back_off_then_give_up_at_the_eighth() {
        let mut attempts = Attempts::new(RECONNECT_DELAY);

        let waits: Vec<_> = std::iter::from_fn(|| attempts.failed()).collect();

        assert_eq!(waits, secs(&[5, 10, 20, 40, 60, 60, 60]));
        assert_eq!(attempts.failures, MAX_FAILED_ATTEMPTS);
    }

    #[test]
    fn output_resets_the_failed_attempts_and_the_wait() {
        let mut attempts = Attempts::new(RECONNECT_DELAY);
        for _ in 0..3 {
            attempts.failed();
        }

        assert_eq!(attempts.succeeded(), Duration::from_secs(5));
        let waits: Vec<_> = std::iter::from_fn(|| attempts.failed()).collect();

        assert_eq!(waits, secs(&[5, 10, 20, 40, 60, 60, 60]));
    }

    #[test]
    fn the_schedule_scales_with_the_first_delay() {
        let first = Duration::from_millis(10);
        assert_eq!(retry_delay(first, 1), first);
        assert_eq!(retry_delay(first, 4), Duration::from_millis(80));
        assert_eq!(retry_delay(first, 7), Duration::from_millis(120));
    }

    #[test]
    fn the_schedule_saturates_instead_of_overflowing() {
        for failures in 1..MAX_FAILED_ATTEMPTS {
            assert_eq!(retry_delay(Duration::MAX, failures), Duration::MAX);
        }
        assert_eq!(retry_delay(Duration::MAX / 3, 7), Duration::MAX);
    }

    #[test]
    fn first_reconnect_delay_values() {
        for (value, want) in [
            ("", RECONNECT_DELAY),
            ("10ms", Duration::from_millis(10)),
            ("2s", Duration::from_secs(2)),
            ("1m", MAX_RECONNECT_DELAY),
            ("61s", RECONNECT_DELAY),
            ("2000000h", RECONNECT_DELAY),
            ("0", RECONNECT_DELAY),
            ("-1s", RECONNECT_DELAY),
            ("seven", RECONNECT_DELAY),
        ] {
            assert_eq!(first_reconnect_delay_from(value), want, "{value:?}");
        }
    }

    #[tokio::test]
    async fn the_eighth_failed_attempt_in_a_row_stops_the_shell() {
        let state = State::new();
        let mut attempts = Attempts::new(Duration::from_millis(1));
        for _ in 1..MAX_FAILED_ATTEMPTS {
            retry_after_failure(&state, &mut attempts, "connection refused").await;
            assert!(!state.done());
        }

        retry_after_failure(&state, &mut attempts, "connection refused").await;

        assert!(state.is_cancelled() && !state.user_cancelled());
    }

    #[test]
    fn give_up_message_text() {
        assert_eq!(
            give_up_message("websocket: bad handshake"),
            "Shell connection failed 8 times in a row, last error: websocket: bad handshake. Run the command again."
        );
    }

    #[test]
    fn read_timeout_error_text() {
        assert_eq!(
            read_timeout_error("127.0.0.1:50000", "127.0.0.1:443"),
            "read tcp 127.0.0.1:50000->127.0.0.1:443: i/o timeout"
        );
    }

    #[test]
    fn a_refusal_stops_the_shell_at_once() {
        for code in [1007, 1008] {
            let state = State::new();

            on_close(
                &state,
                &CloseError {
                    code,
                    text: "permission denied".into(),
                },
                "req-1",
            );

            assert!(state.is_cancelled(), "{code}");
        }
    }

    #[test]
    fn other_closes_retry() {
        for (code, text) in [
            (1011, "boom"),
            (
                1011,
                "Deadline of 90s exceeded for receiving agent response",
            ),
            (1006, "unexpected EOF"),
            (4000, "custom"),
        ] {
            let state = State::new();

            on_close(
                &state,
                &CloseError {
                    code,
                    text: text.into(),
                },
                "req-1",
            );

            assert!(!state.done(), "{code} {text}");
        }
    }

    #[test]
    fn bracketed_paste_fragmentation() {
        assert_eq!(
            handle_bracketed_paste_fragmentation(b"abc"),
            (b"abc".to_vec(), vec![])
        );
        assert_eq!(
            handle_bracketed_paste_fragmentation(b"abc\x1b[20"),
            (b"abc".to_vec(), b"\x1b[20".to_vec())
        );
        assert_eq!(
            handle_bracketed_paste_fragmentation(b"\x1b[200~x"),
            (b"\x1b[200~x".to_vec(), vec![])
        );
        assert_eq!(handle_bracketed_paste_fragmentation(b""), (vec![], vec![]));
    }

    #[test]
    fn close_error_display() {
        assert_eq!(
            CloseError {
                code: 1000,
                text: String::new()
            }
            .to_string(),
            "websocket: close 1000 (normal)"
        );
        assert_eq!(
            CloseError {
                code: 4000,
                text: "x".into()
            }
            .to_string(),
            "websocket: close 4000: x"
        );
    }
}
