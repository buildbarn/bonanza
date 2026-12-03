package core_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestEmbedView(t *testing.T) {
	// A list that is stored in another object, referring to three
	// objects. One of them is referenced twice.
	referenceA := object.MustNewSHA256V1LocalReference("1111111111111111111111111111111111111111111111111111111111111111", 100, 0, 0, 0)
	referenceB := object.MustNewSHA256V1LocalReference("2222222222222222222222222222222222222222222222222222222222222222", 200, 0, 0, 0)
	referenceC := object.MustNewSHA256V1LocalReference("3333333333333333333333333333333333333333333333333333333333333333", 300, 0, 0, 0)
	sourceReferences := object.OutgoingReferencesList[object.LocalReference]{referenceA, referenceB, referenceC}
	parent := func(index uint32, decodingParameter byte, count uint64) *model_starlark_pb.ValueListBuilder {
		return (&model_starlark_pb.ValueListBuilder{}).
			SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
				SetReference((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference((&model_core_pb.ReferenceBuilder{}).
						SetIndex(index).Build()).
					SetDecodingParameters([]byte{decodingParameter}).Build()).
				SetSummary((&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(count).Build()).Build())
	}
	sourceList := func(indexA, indexC uint32) *list_pb.ListBuilder[model_starlark_pb.ValueListView] {
		return (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(parent(indexC, 2, 10).Build(), (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf((&model_starlark_pb.ValueBuilder{}).
					SetBuiltin("print").Build()).Build(), parent(indexA, 0, 20).Build(), parent(indexC, 2, 30).Build()))
	}

	// The list is copied into a new message, which also contains a
	// reference of its own, which sorts before all others.
	referenceZ := object.MustNewSHA256V1LocalReference("0000000000000000000000000000000000000000000000000000000000000000", 50, 0, 0, 0)
	var createdMetadata []int
	createMetadata := func(index int) model_core.NoopReferenceMetadata {
		createdMetadata = append(createdMetadata, index)
		return model_core.NoopReferenceMetadata{}
	}

	// Expected outcome: references in the copied list are
	// renumbered to account for referenceZ, while referenceB is
	// dropped, as it is not used.
	expectedData := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
		SetElements(protorecord.BuildRepeatedMessage(parent(0, 'z', 7).Build(), (&model_starlark_pb.ValueListBuilder{}).
			SetLeaf((&model_starlark_pb.ValueBuilder{}).
				SetList(sourceList(1, 2).Build()).Build()).Build())).Build().Marshal()

	// Actual outcome: copy the list as is using a view, and
	// construct the new message using builders.
	sourceView := model_core.MustBuildView[list_pb.ListView[model_starlark_pb.ValueListView]](sourceList(0, 2))
	patcher := model_core.NewReferenceMessagePatcher[model_core.NoopReferenceMetadata]()
	embedded := model_core.EmbedView(patcher, model_core.NewMessage(sourceView, sourceReferences), createMetadata)
	builder := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
		SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
			SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
				SetReference(patcher.AddDecodableReference(util.Must(model_core.NewDecodable(
					model_core.MetadataEntry[model_core.NoopReferenceMetadata]{LocalReference: referenceZ},
					[]byte("z"),
				))).Build()).
				SetSummary((&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(7).Build()).Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
			SetLeaf((&model_starlark_pb.ValueBuilder{}).SetList(embedded).Build()).Build()))
	actualReferences, _ := patcher.SortAndSetReferences()
	actualData := builder.Build().Marshal()

	require.Equal(t, object.OutgoingReferencesList[object.LocalReference]{referenceZ, referenceA, referenceC}, actualReferences)
	require.Equal(t, expectedData, actualData)
	// Metadata is only created once per distinct reference.
	require.Equal(t, []int{2, 0}, createdMetadata)
}

func TestWrapTopLevelOpaque(t *testing.T) {
	// Wrapping a payload in an Opaque and flattening it again
	// should yield the original payload and outgoing references,
	// in the same order. Indices of references are zero-based.
	references := object.OutgoingReferencesList[object.LocalReference]{
		object.MustNewSHA256V1LocalReference("1111111111111111111111111111111111111111111111111111111111111111", 100, 0, 0, 0),
		object.MustNewSHA256V1LocalReference("2222222222222222222222222222222222222222222222222222222222222222", 200, 0, 0, 0),
		object.MustNewSHA256V1LocalReference("3333333333333333333333333333333333333333333333333333333333333333", 300, 0, 0, 0),
	}
	for degree := 0; degree <= len(references); degree++ {
		wrapped := model_core.WrapTopLevelOpaque(model_core.NewTopLevelMessage(
			[]byte("payload"),
			object.OutgoingReferences[object.LocalReference](references[:degree]),
		))
		opaque := protorecord.ToView(wrapped.Message.Build())
		flattened, err := model_core.FlattenOpaque(model_core.NewMessage(opaque, wrapped.OutgoingReferences))
		require.NoError(t, err)
		require.Equal(t, []byte("payload"), flattened.Message)
		require.Equal(t, degree, flattened.OutgoingReferences.GetDegree())
		for i := range degree {
			require.Equal(t, references[i], flattened.OutgoingReferences.GetOutgoingReference(i))
		}
	}
}

func TestWrapTopLevelOpaqueNotSet(t *testing.T) {
	// If the payload is not set, the resulting message should not
	// be set either, so that it can be distinguished from an empty
	// payload.
	wrapped := model_core.WrapTopLevelOpaque(model_core.TopLevelMessage[[]byte, object.LocalReference]{})
	require.False(t, wrapped.IsSet())
	require.False(t, wrapped.Message.Build().IsSet())
}

func TestEmbedTopLevelOpaque(t *testing.T) {
	t.Run("Empty", func(t *testing.T) {
		// Empty payloads should yield a set message, so that
		// they can be distinguished from payloads that are not
		// set.
		patcher := model_core.NewReferenceMessagePatcher[model_core.NoopReferenceMetadata]()
		embedded := model_core.EmbedTopLevelOpaque(
			patcher,
			model_core.NewDiscardingObjectCapturer[object.LocalReference](),
			model_core.NewTopLevelMessage([]byte{}, object.OutgoingReferences[object.LocalReference](object.OutgoingReferencesList[object.LocalReference]{})),
		)
		require.True(t, embedded.Build().IsSet())
	})

	t.Run("NotSet", func(t *testing.T) {
		patcher := model_core.NewReferenceMessagePatcher[model_core.NoopReferenceMetadata]()
		embedded := model_core.EmbedTopLevelOpaque(
			patcher,
			model_core.NewDiscardingObjectCapturer[object.LocalReference](),
			model_core.TopLevelMessage[[]byte, object.LocalReference]{},
		)
		require.Nil(t, embedded)
		require.False(t, embedded.Build().IsSet())
	})
}
