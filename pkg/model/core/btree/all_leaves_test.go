package btree_test

import (
	"errors"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// stringNodeView is the type of the nodes of B-trees containing
// strings, which are used by these tests.
type stringNodeView = model_core_btree_pb.NodeView[wellknown.StringValueView, wellknown.EmptyView]

// newStringNodes creates the top level of a B-tree that only consists
// of leaves containing the provided strings.
func newStringNodes(values ...string) model_core.Message[protorecord.RepeatedMessage[stringNodeView], object.LocalReference] {
	nodes := make([]stringNodeView, 0, len(values))
	for _, value := range values {
		nodes = append(nodes, util.Must(protorecord.Parse[stringNodeView](util.Must(protorecord.Marshal((&model_core_btree_pb.NodeBuilder[wellknown.StringValueView, wellknown.EmptyView]{}).
			SetLeaf(wellknown.NewStringValue(value)).Build())),
			protorecord.UnknownLinkTableSize)))
	}
	return model_core.NewSimpleMessage[object.LocalReference](protorecordtest.NewRepeatedMessage(nodes...))
}

func TestAllLeaves(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		var values []string
		var errIter error
		for leaf := range btree.AllLeaves(t.Context(), nil, newStringNodes("a", "b", "c"), &errIter) {
			values = append(values, leaf.Message.GetValue())
		}
		require.NoError(t, errIter)
		require.Equal(t, []string{"a", "b", "c"}, values)
	})

	t.Run("InvalidNode", func(t *testing.T) {
		// Nodes that are neither leaves nor parents should
		// cause iteration to stop.
		nodes := newStringNodes("a")
		nodes.Message = protorecordtest.NewRepeatedMessage(
			nodes.Message.At(0),
			util.Must(protorecord.Parse[stringNodeView](util.Must(protorecord.Marshal((&model_core_btree_pb.NodeBuilder[wellknown.StringValueView, wellknown.EmptyView]{}).Build())), protorecord.UnknownLinkTableSize)),
		)
		var values []string
		var errIter error
		for leaf := range btree.AllLeaves(t.Context(), nil, nodes, &errIter) {
			values = append(values, leaf.Message.GetValue())
		}
		require.EqualError(t, errIter, "node is neither a leaf nor a parent")
		require.Equal(t, []string{"a"}, values)
	})

	t.Run("StopEarlyRetainsError", func(t *testing.T) {
		// Callers may wrap the iterator, and store errors that
		// are raised while processing leaves in the same error
		// that is provided to AllLeaves(). These errors must
		// not be cleared when iteration is stopped as a
		// result.
		errIter := errors.New("error raised by caller")
		for range btree.AllLeaves(t.Context(), nil, newStringNodes("a", "b", "c"), &errIter) {
			break
		}
		require.EqualError(t, errIter, "error raised by caller")
	})
}
