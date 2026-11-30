package btree_test

import (
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/core/btree"

	"github.com/stretchr/testify/require"
)

func TestFindWithPredecessors(t *testing.T) {
	nodes := newStringNodes("b", "d", "f", "h", "j")
	find := func(value string) (wellknown.StringValueView, int) {
		predecessorsCount := 0
		leaf, err := btree.FindWithPredecessors(
			t.Context(),
			nil,
			nodes,
			btree.Summarizer[wellknown.StringValueView, wellknown.EmptyView, struct{}](btree.NoSummarizer[wellknown.StringValueView]{}),
			func(leaf wellknown.StringValueView) int {
				return strings.Compare(value, leaf.GetValue())
			},
			func(struct{}) int {
				panic("B-tree does not contain any parent nodes")
			},
			func(struct{}) {
				predecessorsCount++
			},
		)
		require.NoError(t, err)
		return leaf.Message, predecessorsCount
	}

	t.Run("Found", func(t *testing.T) {
		for i, value := range []string{"b", "d", "f", "h", "j"} {
			leaf, predecessorsCount := find(value)
			require.Equal(t, value, leaf.GetValue())
			require.Equal(t, i, predecessorsCount, value)
		}
	})

	t.Run("NotFound", func(t *testing.T) {
		// Predecessors should only be reported if a leaf is
		// found.
		for _, value := range []string{"a", "c", "k"} {
			leaf, predecessorsCount := find(value)
			require.False(t, leaf.IsSet())
			require.Zero(t, predecessorsCount, value)
		}
	})
}
