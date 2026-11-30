package cmd

import (
	"encoding/json"
	"fmt"
	"github.com/qovery/qovery-cli/utils"
	"github.com/spf13/cobra"
	"os"
	"strings"
)

var parseHerokuJson bool

var envParseCmd = &cobra.Command{
	Use:   "parse",
	Short: "Parse environment variables and create .env (dot env) file",
	Run: func(cmd *cobra.Command, args []string) {
		utils.Capture(cmd)

		if len(args) > 1 {
			utils.PrintlnError(fmt.Errorf("more than one arg is not allowed"))
			return
		}

		if !parseHerokuJson {
			utils.PrintlnError(fmt.Errorf("you need to specify an option like '--heroku-json' or other. Type -h to see different options"))
			return
		}

		dotEnvFilePath := ""
		if len(args) == 0 && !parseHerokuJson {
			file, err := scanAndSelectDotEnvFile()
			if err != nil {
				utils.PrintlnError(err)
				return
			}

			dotEnvFilePath = file
		} else if len(args) == 1 && !parseHerokuJson {
			dotEnvFilePath = args[0]
		} else if !parseHerokuJson {
			utils.PrintlnError(fmt.Errorf("more than one arg is not allowed"))
			return
		}

		if dotEnvFilePath == "" && !parseHerokuJson {
			utils.PrintlnError(fmt.Errorf("no dot env file specified"))
			return
		}

		var envs map[string]string
		var err error

		if parseHerokuJson {
			envs = make(map[string]string)
			err = json.NewDecoder(os.Stdin).Decode(&envs)
		}

		if err != nil {
			utils.PrintlnError(err)
			utils.Println("Did you execute 'heroku config -a <your_heroku_app_name> --json' command?")
			return
		}

		for key, value := range envs {
			quoted, ok := dotEnvValue(value)
			if !ok {
				utils.PrintlnInfoToStderr(unquotableWarning(key))
			}
			fmt.Printf("%s=%s\n", key, quoted)
		}
	},
}

var dotEnvEscaper = strings.NewReplacer(`\`, `\\`, "\n", `\n`, "\r", `\r`, `"`, `\"`, `$`, `\$`)

// dotEnvValue quotes value so that `qovery env import`, which reads the file with godotenv,
// gets it back unchanged. Written bare, a newline ends the value (and the next line fails to
// parse), " #" starts a comment, $NAME is expanded, and surrounding spaces and quotes are stripped.
// It returns false when no godotenv quoting reads the value back, and the value is written bare.
func dotEnvValue(value string) (string, bool) {
	switch {
	case !strings.HasSuffix(value, `\`) && !strings.HasSuffix(value, `"`):
		return `"` + dotEnvEscaper.Replace(value) + `"`, true
	case strings.HasSuffix(value, `"`) && !strings.ContainsAny(value, "'\r"):
		// godotenv drops a trailing \" inside double quotes; single quotes are read verbatim
		// (except CRLF, which godotenv turns into LF before parsing).
		return "'" + value + "'", true
	default:
		// No godotenv quoting reads these back (a value ending in \, or ending in " with a '
		// or a CR inside), so keep the old bare form.
		return value, false
	}
}

func unquotableWarning(key string) string {
	return fmt.Sprintf("%s ends with a backslash, or with a quote and has an apostrophe or carriage return, so it is written unquoted and qovery env import may read it back differently", key)
}

func init() {
	envCmd.AddCommand(envParseCmd)
	envParseCmd.Flags().BoolVarP(&parseHerokuJson, "heroku-json", "j", false, "Parse environment variables from a Heroku JSON payload")
}
