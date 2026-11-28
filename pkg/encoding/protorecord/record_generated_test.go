package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"

	"github.com/stretchr/testify/require"
)

func TestRecordGenerated(t *testing.T) {
	failed := func() *model_initialsizeclass_pb.PreviousExecutionBuilder {
		return (&model_initialsizeclass_pb.PreviousExecutionBuilder{}).SetFailed((&wellknown.EmptyBuilder{}).Build())
	}

	t.Run("SingleElement", func(t *testing.T) {
		// A repeated field holding a single element is stored
		// as if the field were singular, without a list header.
		data, err := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions(failed().Build()).
			MarshalBinary()
		require.NoError(t, err)
		require.Equal(t, []byte{0x04, 0x04}, data)

		v, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		executions := v.GetPreviousExecutions()
		require.Equal(t, 1, executions.Len())
		require.Equal(t, model_initialsizeclass_pb.PreviousExecution_Failed_case, executions.At(0).WhichOutcome())
	})

	t.Run("MultipleElements", func(t *testing.T) {
		data, err := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			AddPreviousExecutions(failed().Build()).
			AddPreviousExecutions(failed().Build()).
			MarshalBinary()
		require.NoError(t, err)
		// Field 1 with link kind 2, holding a list of two elements.
		require.Equal(t, []byte{0x06, 0x02, 0x02, 0x04, 0x04}, data)

		v, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, 2, v.GetPreviousExecutions().Len())
	})

	t.Run("SingletonListRejected", func(t *testing.T) {
		// Storing a single element in the list layout is not
		// permitted, as it would give the field two encodings.
		_, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView]([]byte{0x06, 0x00, 0x04}, protorecord.UnknownLinkTableSize)
		require.Error(t, err)
	})

	t.Run("ReferenceSet", func(t *testing.T) {
		for _, indices := range [][]uint32{{2}, {0, 2, 5}} {
			data, err := (&model_core_pb.OpaqueBuilder{}).
				SetValue([]byte("x")).
				SetReferences((&model_core_pb.ReferenceSetBuilder{}).SetIndices(indices).Build()).
				MarshalBinary()
			require.NoError(t, err)

			v, err := protorecord.Parse[model_core_pb.OpaqueView](data, protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			require.Equal(t, indices, v.GetReferences().GetIndices())
			require.True(t, v.ContainsLinks())

			// The links can be located both with and without a schema.
			slots := v.AppendLinkSlots(nil, 0)
			require.Equal(t, slots, protorecord.AppendRecordLinkSlots(nil, data, 0))
			var found []uint32
			for _, slot := range slots {
				found = append(found, slot.Index)
			}
			require.Equal(t, indices, found)
		}
	})

	t.Run("EmbedVerbatim", func(t *testing.T) {
		// Messages embedded verbatim retain their links,
		// meaning the parent must flag them as such.
		reference, err := protorecord.Parse[model_core_pb.ReferenceView]([]byte{0x02, 0x00, 0x00, 0x00}, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		data, err := (&model_core_pb.DecodableReferenceBuilder{}).
			SetReference(protorecord.EmbedVerbatim(reference)).
			SetDecodingParameters([]byte{0xaa}).
			MarshalBinary()
		require.NoError(t, err)

		v, err := protorecord.Parse[model_core_pb.DecodableReferenceView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.True(t, v.ContainsLinks())
		require.Equal(t, uint32(2), v.GetReference().GetIndex())
	})
}
