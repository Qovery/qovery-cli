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
// returns what the command prints.
func runEnvParseHerokuJson(t *testing.T, envs map[string]string) string {
	t.Helper()
	t.Setenv("QOVERY_TELEMETRY", "false")

	payload, err := json.Marshal(envs)
	require.NoError(t, err)
	stdinR, stdinW, err := os.Pipe()
	require.NoError(t, err)
	stdoutR, stdoutW, err := os.Pipe()
	require.NoError(t, err)
	go func() {
		_, _ = stdinW.Write(payload)
		_ = stdinW.Close()
	}()
	printed := make(chan []byte)
	go func() {
		b, _ := io.ReadAll(stdoutR)
		printed <- b
	}()

	oldStdin, oldStdout, oldFlag := os.Stdin, os.Stdout, parseHerokuJson
	os.Stdin, os.Stdout, parseHerokuJson = stdinR, stdoutW, true
	envParseCmd.Run(envParseCmd, nil)
	os.Stdin, os.Stdout, parseHerokuJson = oldStdin, oldStdout, oldFlag
	_ = stdoutW.Close()

	return string(<-printed)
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

	got, err := godotenv.Unmarshal(runEnvParseHerokuJson(t, envs))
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

	got, err := godotenv.Unmarshal(runEnvParseHerokuJson(t, envs))
	require.NoError(t, err)
	assert.Equal(t, envs, got)
}
