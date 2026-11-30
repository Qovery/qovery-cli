package cmd

import (
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/joho/godotenv"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runEnvParseHerokuJson feeds envs to `qovery env parse --heroku-json` as Heroku's JSON and
// returns what the command prints on stdout and on stderr.
func runEnvParseHerokuJson(t *testing.T, envs map[string]string) (string, string) {
	t.Helper()
	t.Setenv("QOVERY_TELEMETRY", "false")

	payload, err := json.Marshal(envs)
	require.NoError(t, err)
	stdinR, stdinW, err := os.Pipe()
	require.NoError(t, err)
	stdoutR, stdoutW, err := os.Pipe()
	require.NoError(t, err)
	stderrR, stderrW, err := os.Pipe()
	require.NoError(t, err)
	go func() {
		_, _ = stdinW.Write(payload)
		_ = stdinW.Close()
	}()
	printed, warned := make(chan []byte), make(chan []byte)
	go func() {
		b, _ := io.ReadAll(stdoutR)
		printed <- b
	}()
	go func() {
		b, _ := io.ReadAll(stderrR)
		warned <- b
	}()

	oldStdin, oldStdout, oldStderr, oldFlag := os.Stdin, os.Stdout, os.Stderr, parseHerokuJson
	os.Stdin, os.Stdout, os.Stderr, parseHerokuJson = stdinR, stdoutW, stderrW, true
	envParseCmd.Run(envParseCmd, nil)
	os.Stdin, os.Stdout, os.Stderr, parseHerokuJson = oldStdin, oldStdout, oldStderr, oldFlag
	_ = stdoutW.Close()
	_ = stderrW.Close()

	return string(<-printed), string(<-warned)
}

// `qovery env parse` writes the .env file that `qovery env import` reads with godotenv,
// so every value must come back from godotenv exactly as Heroku returned it.
func TestEnvParseHerokuJsonOutputReadsBackUnchanged(t *testing.T) {
	envs := map[string]string{
		"PLAIN":            "production",
		"DJANGO_KEY":       "yah11x_6tj0+kcqya1$99opc4fk=@z4bf1o^69-81t4_+nqyky",
		"BCRYPT":           "$2b$12$38xXit9gmGbCLkvbFNrgOeKFxDrMC..7sZ1bBgBUhi4ER/eDRf588",
		"BRACED":           "https://${HOST}/callback",
		"COMMENT":          "see ticket #4521 for details",
		"JSON_ESCAPES":     `{"private_key":"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n"}`,
		"SPACES":           "  padded  ",
		"TRAILING_DQUOTE":  `say "hi"`,
		"BACKSLASH_DOLLAR": `a\$B`,
		"EMPTY":            "",
		"PHONE":            "+15551234567",
		"ZERO_PADDED":      "007",
	}

	printed, warned := runEnvParseHerokuJson(t, envs)
	assert.Empty(t, warned)
	got, err := godotenv.Unmarshal(printed)
	require.NoError(t, err)
	for key, value := range envs {
		assert.Equal(t, value, got[key], key)
	}
	assert.Len(t, got, len(envs))
}

// A multi-line value, or one starting with a quote, used to make the whole file unreadable,
// so `qovery env import` imported nothing.
func TestEnvParseHerokuJsonOutputStaysReadable(t *testing.T) {
	envs := map[string]string{
		"NODE_ENV":       "production",
		"PRIVATE_KEY":    "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\n-----END PRIVATE KEY-----\n",
		"CRLF":           "line one\r\nline two",
		"LEADING_DQUOTE": `"quoted" and more`,
		"LEADING_SQUOTE": `'single' and more`,
	}

	printed, warned := runEnvParseHerokuJson(t, envs)
	assert.Empty(t, warned)
	got, err := godotenv.Unmarshal(printed)
	require.NoError(t, err)
	assert.Equal(t, envs, got)
}

// Values that no godotenv quoting reads back are still written as before, with a warning on
// stderr that names the key, so the .env on stdout stays clean.
func TestEnvParseHerokuJsonWarnsAboutUnquotableValues(t *testing.T) {
	envs := map[string]string{
		"PLAIN":                "production",
		"TRAILING_BACKSLASH":   `C:\dir\`,
		"QUOTE_AND_APOSTROPHE": `it's "hi"`,
	}

	printed, warned := runEnvParseHerokuJson(t, envs)
	assert.Contains(t, printed, "TRAILING_BACKSLASH=C:\\dir\\\n")
	assert.Contains(t, printed, "QUOTE_AND_APOSTROPHE=it's \"hi\"\n")
	assert.Contains(t, warned, "Info: TRAILING_BACKSLASH ends with a backslash")
	assert.Contains(t, warned, "Info: QUOTE_AND_APOSTROPHE ends with a backslash")
	assert.NotContains(t, warned, "PLAIN")
	assert.NotContains(t, printed, "Info:")
}
