package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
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
		data := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			SetPreviousExecutions(protorecord.BuildRepeatedMessage(failed().Build())).Build().Marshal()
		require.Equal(t, []byte{0x04, 0x04}, data)

		v, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		executions := v.GetPreviousExecutions()
		require.Equal(t, 1, executions.Len())
		require.Equal(t, model_initialsizeclass_pb.PreviousExecution_Failed_case, executions.At(0).WhichOutcome())
	})

	t.Run("MultipleElements", func(t *testing.T) {
		data := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			SetPreviousExecutions(protorecord.BuildRepeatedMessage(failed().Build(), failed().Build())).Build().Marshal()
		// Field 1 with field layout 2, holding a list of two elements.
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

	t.Run("RepeatedReference", func(t *testing.T) {
		buildReferences := func(indices []uint32) protorecord.Built[protorecord.RepeatedMessage[model_core_pb.ReferenceView]] {
			elements := make([]protorecord.Built[model_core_pb.ReferenceView], 0, len(indices))
			for _, index := range indices {
				elements = append(elements, (&model_core_pb.ReferenceBuilder{}).SetIndex(index).Build())
			}
			return protorecord.BuildRepeatedMessage(elements...)
		}

		for _, indices := range [][]uint32{{2}, {0, 2, 5}} {
			data := (&model_core_pb.OpaqueBuilder{}).
				SetValue([]byte("x")).
				SetReferences(buildReferences(indices)).Build().Marshal()

			v, err := protorecord.Parse[model_core_pb.OpaqueView](data, protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			var got []uint32
			for _, reference := range v.GetReferences().All() {
				got = append(got, reference.GetIndex())
			}
			require.Equal(t, indices, got)
			require.True(t, v.ContainsLinks())

			// The links can be located both with and without a schema.
			slots := v.AppendLinkSlots(nil, 0)
			require.Equal(t, slots, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0))
			var found []uint32
			for _, slot := range slots {
				found = append(found, slot.Index)
			}
			require.Equal(t, indices, found)
		}
	})

	t.Run("EmbedWithSameLinks", func(t *testing.T) {
		// Messages embedded verbatim retain their links,
		// meaning the parent must flag them as such.
		reference, err := protorecord.Parse[model_core_pb.ReferenceView]([]byte{0x02, 0x00, 0x00, 0x00}, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		data := (&model_core_pb.DecodableReferenceBuilder{}).
			SetReference(protorecordtest.EmbedWithSameLinks(reference)).
			SetDecodingParameters([]byte{0xaa}).Build().Marshal()

		v, err := protorecord.Parse[model_core_pb.DecodableReferenceView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.True(t, v.ContainsLinks())
		require.Equal(t, uint32(2), v.GetReference().GetIndex())
	})
}
