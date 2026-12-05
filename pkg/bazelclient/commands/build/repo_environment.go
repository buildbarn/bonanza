package build

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// getRepoEnvironment converts the values of --repo_env to a map of
// environment variables. Values without a "=" refer to variables in the
// environment of the client, which are ignored if not set. If a
// variable is provided multiple times, the last value wins.
func getRepoEnvironment(flags []string, lookupEnv func(string) (string, bool)) (map[string]string, error) {
	environment := map[string]string{}
	for _, flag := range flags {
		name, value, hasValue := strings.Cut(flag, "=")
		if name == "" {
			return nil, fmt.Errorf("environment variable name of %#v is empty", flag)
		}
		if !hasValue {
			var ok bool
			if value, ok = lookupEnv(name); !ok {
				continue
			}
		}
		if !utf8.ValidString(name) || !utf8.ValidString(value) {
			return nil, fmt.Errorf("environment variable %#v is not valid UTF-8", name)
		}
		environment[name] = value
	}
	return environment, nil
}
