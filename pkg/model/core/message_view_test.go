package core_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"
)

func TestViewsEqual(t *testing.T) {
	referenceA := object.MustNewSHA256V1LocalReference("1111111111111111111111111111111111111111111111111111111111111111", 100, 0, 0, 0)
	referenceB := object.MustNewSHA256V1LocalReference("2222222222222222222222222222222222222222222222222222222222222222", 200, 0, 0, 0)
	newView := func(index uint32, decodingParameters string, references ...object.LocalReference) model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference] {
		view := model_core.MustBuildView[model_core_pb.DecodableReferenceView]((&model_core_pb.DecodableReferenceBuilder{}).
			SetReference((&model_core_pb.ReferenceBuilder{}).
				SetIndex(index).Build()).
			SetDecodingParameters([]byte(decodingParameters)))
		return model_core.NewMessage(view, object.OutgoingReferencesList[object.LocalReference](references))
	}

	t.Run("SameReferenceDifferentIndex", func(t *testing.T) {
		// Messages belonging to different objects may use
		// different indices to refer to the same object.
		require.True(t, model_core.ViewsEqual(
			newView(0, "x", referenceA),
			newView(1, "x", referenceB, referenceA),
		))
	})

	t.Run("DifferentReference", func(t *testing.T) {
		require.False(t, model_core.ViewsEqual(
			newView(0, "x", referenceA),
			newView(0, "x", referenceB),
		))
	})

	t.Run("DifferentData", func(t *testing.T) {
		require.False(t, model_core.ViewsEqual(
			newView(0, "x", referenceA),
			newView(0, "y", referenceA),
		))
	})

	t.Run("List", func(t *testing.T) {
		l1 := model_core.Nested(newView(0, "x", referenceA), protorecord.NewRepeatedMessageFromSlice([]model_core_pb.DecodableReferenceView{
			newView(0, "x").Message,
		}))
		l2 := model_core.Nested(newView(1, "x", referenceB, referenceA), protorecord.NewRepeatedMessageFromSlice([]model_core_pb.DecodableReferenceView{
			newView(1, "x").Message,
		}))
		require.True(t, model_core.ViewsEqualList(l1, l2))
		require.False(t, model_core.ViewsEqualList(l1, model_core.Nested(l2, protorecord.RepeatedMessage[model_core_pb.DecodableReferenceView]{})))
	})
}
