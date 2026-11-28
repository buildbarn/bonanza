package btree_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestFindWithPredecessors(t *testing.T) {
	// Leaves containing the values 10, 20, 30, 40 and 50.
	list := make([]model_core_pb.DecodableReferenceView, 0, 5)
	for i := byte(1); i <= 5; i++ {
		list = append(list, util.Must(protorecord.Parse[model_core_pb.DecodableReferenceView](protorecord.Marshal(
			(&model_core_pb.DecodableReferenceBuilder{}).SetDecodingParameters([]byte{i * 10}),
		), protorecord.UnknownLinkTableSize)))
	}
	find := func(value byte) (model_core_pb.DecodableReferenceView, []int) {
		var predecessorCounts []int
		entry, err := btree.FindWithPredecessors(
			t.Context(),
			nil,
			model_core.NewSimpleMessage[object.LocalReference](protorecord.NewRepeatedFromSlice(list)),
			func(entry model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference]) (int, model_core_pb.DecodableReferenceView) {
				return int(value) - int(entry.Message.GetDecodingParameters()[0]), model_core_pb.DecodableReferenceView{}
			},
			func(_ model_core.Message[protorecord.Repeated[model_core_pb.DecodableReferenceView], object.LocalReference], predecessorsCount int) {
				predecessorCounts = append(predecessorCounts, predecessorsCount)
			},
		)
		require.NoError(t, err)
		return entry.Message, predecessorCounts
	}

	t.Run("Found", func(t *testing.T) {
		for i, value := range []byte{10, 20, 30, 40, 50} {
			entry, predecessorCounts := find(value)
			require.Equal(t, value, entry.GetDecodingParameters()[0])
			require.Equal(t, []int{i}, predecessorCounts, "%d", value)
		}
	})

	t.Run("NotFound", func(t *testing.T) {
		// Predecessors should only be reported for entries that
		// are selected.
		for _, value := range []byte{5, 15, 55} {
			entry, predecessorCounts := find(value)
			require.False(t, entry.IsSet())
			require.Empty(t, predecessorCounts, "%d", value)
		}
	})
}
