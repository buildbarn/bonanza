package analysis

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetLogTail(t *testing.T) {
	t.Run("Complete", func(t *testing.T) {
		require.Equal(t, "héllo\n", getLogTail([]byte("héllo\n"), false))
	})

	t.Run("TruncatedInsideRune", func(t *testing.T) {
		// The first byte is the second byte of "é".
		require.Equal(t, "llo\n", getLogTail([]byte("héllo\n")[2:], true))
	})

	t.Run("InvalidUTF8", func(t *testing.T) {
		require.Equal(t, "�abc", getLogTail([]byte("\xffabc"), false))
	})
}
