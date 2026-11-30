package btree_test

import (
	"testing"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

// newTestNode creates a leaf node of a B-tree under construction,
// referring to a chunk of file contents.
func newTestNode[TMetadata model_core.ReferenceMetadata](reference object.LocalReference, metadata TMetadata, sizeBytes uint64) model_core.PatchedMessage[btree.NodeForTesting, TMetadata] {
	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) btree.NodeForTesting {
		return btree.NewLeaf[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView](
			(&model_filesystem_pb.FilePartBuilder{}).
				SetChunkReference((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference(patcher.AddReference(model_core.MetadataEntry[TMetadata]{
						LocalReference: reference,
						Metadata:       metadata,
					}).Build()).Build()).
				SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).
					SetTotalSizeBytes(sizeBytes).Build()).
				Build(),
			struct{}{},
		)
	})
}

func TestHeightAwareBuilder(t *testing.T) {
	ctrl := gomock.NewController(t)

	t.Run("EmptyTree", func(t *testing.T) {
		chunkerFactory := NewMockChunkerFactoryForTesting(ctrl)
		nodeMerger := NewMockNodeMergerForTesting(ctrl)
		builder := btree.NewHeightAwareBuilder[btree.NodeForTesting, model_core.ReferenceMetadata](chunkerFactory, nodeMerger.Call)

		rootNode, err := builder.FinalizeSingle()
		require.NoError(t, err)
		require.True(t, rootNode.IsSet())
		require.False(t, rootNode.Message.IsSet())
	})

	t.Run("SingleNodeTree", func(t *testing.T) {
		chunkerFactory := NewMockChunkerFactoryForTesting(ctrl)
		nodeMerger := NewMockNodeMergerForTesting(ctrl)
		builder := btree.NewHeightAwareBuilder[btree.NodeForTesting, model_core.ReferenceMetadata](chunkerFactory, nodeMerger.Call)

		chunker0 := NewMockChunkerForTesting(ctrl)
		chunkerFactory.EXPECT().NewChunker().Return(chunker0)
		chunker1 := NewMockChunkerForTesting(ctrl)
		chunkerFactory.EXPECT().NewChunker().Return(chunker1)
		metadata := NewMockReferenceMetadata(ctrl)
		node := newTestNode[model_core.ReferenceMetadata](object.MustNewSHA256V1LocalReference("8e81422ce5470c6fde1f2455d2eb0eb0eec4d6352eada7c36f99c8182dd3a1df", 42, 0, 0, 0), metadata, 42)
		chunker0.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker0.EXPECT().PopMultiple(btree.PopAll)
		chunker1.EXPECT().PushSingle(node)
		chunker1.EXPECT().PopMultiple(btree.PopDefinitive)

		require.NoError(t, builder.PushChild(node))

		chunker0.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker0.EXPECT().PopMultiple(btree.PopAll)
		chunker1.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker1.EXPECT().PopMultiple(btree.PopAll).
			Return(model_core.PatchedMessageList[btree.NodeForTesting, model_core.ReferenceMetadata]{
				node,
			})

		rootNode, err := builder.FinalizeSingle()
		require.NoError(t, err)
		require.True(t, model_core.PatchedMessagesEqual(
			newTestNode[model_core.ReferenceMetadata](object.MustNewSHA256V1LocalReference("8e81422ce5470c6fde1f2455d2eb0eb0eec4d6352eada7c36f99c8182dd3a1df", 42, 0, 0, 0), metadata, 42),
			rootNode,
		))
	})

	t.Run("TwoNodeTree", func(t *testing.T) {
		chunkerFactory := NewMockChunkerFactoryForTesting(ctrl)
		nodeMerger := NewMockNodeMergerForTesting(ctrl)
		builder := btree.NewHeightAwareBuilder[btree.NodeForTesting, model_core.ReferenceMetadata](chunkerFactory, nodeMerger.Call)

		// Pushing the first node should only cause it to be stored.
		metadata1 := NewMockReferenceMetadata(ctrl)
		node1 := newTestNode[model_core.ReferenceMetadata](object.MustNewSHA256V1LocalReference("8e81422ce5470c6fde1f2455d2eb0eb0eec4d6352eada7c36f99c8182dd3a1df", 42, 0, 0, 0), metadata1, 42)
		chunker0 := NewMockChunkerForTesting(ctrl)
		chunkerFactory.EXPECT().NewChunker().Return(chunker0)
		chunker0.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker0.EXPECT().PopMultiple(btree.PopAll)
		chunker1 := NewMockChunkerForTesting(ctrl)
		chunkerFactory.EXPECT().NewChunker().Return(chunker1)
		chunker1.EXPECT().PushSingle(node1)
		chunker1.EXPECT().PopMultiple(btree.PopDefinitive)

		require.NoError(t, builder.PushChild(node1))

		// Pushing the second node should cause a new level to
		// be created.
		metadata2 := NewMockReferenceMetadata(ctrl)
		node2 := newTestNode[model_core.ReferenceMetadata](object.MustNewSHA256V1LocalReference("8a5aae1152fcf85722d50b557e8462c92d0fe02e34f17aae9e70c389d4d0c140", 51, 0, 0, 0), metadata2, 51)
		chunker0.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker0.EXPECT().PopMultiple(btree.PopAll)
		chunker1.EXPECT().PushSingle(node2)
		chunker1.EXPECT().PopMultiple(btree.PopDefinitive)

		require.NoError(t, builder.PushChild(node2))

		// Finalizing the tree should cause the two-node level
		// to be finalized as well. The resulting parent node
		// should be returned as the root of the tree.
		chunker0.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker0.EXPECT().PopMultiple(btree.PopAll)
		chunker1.EXPECT().PopMultiple(btree.PopLargeEnough)
		chunker1.EXPECT().PopMultiple(btree.PopAll).
			Return(model_core.PatchedMessageList[btree.NodeForTesting, model_core.ReferenceMetadata]{
				node1,
				node2,
			})
		metadata3 := NewMockReferenceMetadata(ctrl)
		node3 := newTestNode[model_core.ReferenceMetadata](object.MustNewSHA256V1LocalReference("4a552ba6f6bbd650497185ec68791ba2749364f493b17cbd318d6a53a2fd48eb", 100, 1, 2, 0), metadata3, 93)
		nodeMerger.EXPECT().Call(gomock.Any()).
			DoAndReturn(func(nodes model_core.PatchedMessage[[]btree.NodeForTesting, model_core.ReferenceMetadata]) (model_core.PatchedMessage[btree.NodeForTesting, model_core.ReferenceMetadata], error) {
				require.Len(t, nodes.Message, 2)
				return node3, nil
			})

		rootNode, err := builder.FinalizeSingle()
		require.NoError(t, err)
		require.Equal(t, node3, rootNode)
	})
}
