package build

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetRepoEnvironment(t *testing.T) {
	lookupEnv := func(name string) (string, bool) {
		if name == "CLIENT" {
			return "from client", true
		}
		return "", false
	}

	t.Run("Empty", func(t *testing.T) {
		environment, err := getRepoEnvironment(nil, lookupEnv)
		require.NoError(t, err)
		require.Empty(t, environment)
	})

	t.Run("Values", func(t *testing.T) {
		environment, err := getRepoEnvironment([]string{
			"A=1",
			"B=",
			"C=x=y",
			"A=2",
		}, lookupEnv)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"A": "2",
			"B": "",
			"C": "x=y",
		}, environment)
	})

	t.Run("FromClientEnvironment", func(t *testing.T) {
		// Variables that are not set in the client's
		// environment are ignored, without affecting earlier
		// values.
		environment, err := getRepoEnvironment([]string{
			"CLIENT",
			"MISSING=1",
			"MISSING",
		}, lookupEnv)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"CLIENT":  "from client",
			"MISSING": "1",
		}, environment)
	})

	t.Run("InvalidUTF8", func(t *testing.T) {
		_, err := getRepoEnvironment([]string{"A=\xff"}, lookupEnv)
		require.EqualError(t, err, "environment variable \"A\" is not valid UTF-8")
	})

	t.Run("EmptyName", func(t *testing.T) {
		_, err := getRepoEnvironment([]string{"=1"}, lookupEnv)
		require.EqualError(t, err, "environment variable name of \"=1\" is empty")
	})
}
