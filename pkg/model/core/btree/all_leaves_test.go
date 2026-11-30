package btree

import (
	"errors"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestAllLeaves(t *testing.T) {
	// Leaves containing the values 1, 2 and 3.
	var entries []model_core_pb.DecodableReferenceView
	for value := byte(1); value <= 3; value++ {
		entries = append(entries, util.Must(protorecord.Parse[model_core_pb.DecodableReferenceView](protorecord.Marshal(
			(&model_core_pb.DecodableReferenceBuilder{}).SetDecodingParameters([]byte{value}),
		), protorecord.UnknownLinkTableSize)))
	}
	root := model_core.NewSimpleMessage[object.LocalReference](protorecord.NewRepeatedFromSlice(entries))
	allLeavesOfRoot := func(traverser traverser[model_core_pb.DecodableReferenceView, object.LocalReference], errOut *error) func(yield func(model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference]) bool) {
		return allLeaves(t.Context(), nil, root, traverser, errOut)
	}
	noParents := func(model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference]) (model_core_pb.DecodableReferenceView, error) {
		return model_core_pb.DecodableReferenceView{}, nil
	}

	t.Run("Success", func(t *testing.T) {
		var values []byte
		var errIter error
		for entry := range allLeavesOfRoot(noParents, &errIter) {
			values = append(values, entry.Message.GetDecodingParameters()[0])
		}
		require.NoError(t, errIter)
		require.Equal(t, []byte{1, 2, 3}, values)
	})

	t.Run("TraverserFailure", func(t *testing.T) {
		var values []byte
		var errIter error
		for entry := range allLeavesOfRoot(func(entry model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference]) (model_core_pb.DecodableReferenceView, error) {
			if entry.Message.GetDecodingParameters()[0] == 2 {
				return model_core_pb.DecodableReferenceView{}, errors.New("invalid entry")
			}
			return model_core_pb.DecodableReferenceView{}, nil
		}, &errIter) {
			values = append(values, entry.Message.GetDecodingParameters()[0])
		}
		require.EqualError(t, errIter, "invalid entry")
		require.Equal(t, []byte{1}, values)
	})

	t.Run("StopEarlyRetainsError", func(t *testing.T) {
		// Callers may wrap the iterator, and store errors that
		// are raised while processing leaves in the same error
		// that is provided to allLeaves(). These errors must
		// not be cleared when iteration is stopped as a
		// result.
		errIter := errors.New("error raised by caller")
		for range allLeavesOfRoot(noParents, &errIter) {
			break
		}
		require.EqualError(t, errIter, "error raised by caller")
	})
}
