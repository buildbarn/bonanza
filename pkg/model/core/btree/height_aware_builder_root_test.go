package btree_test

import (
	"context"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_encoding "bonanza.build/pkg/model/encoding"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// sizeSummarizer is a Summarizer for B-trees of file contents that only
// tracks the total size of the leaves.
type sizeSummarizer struct{}

func (sizeSummarizer) Combine(children []uint64) (uint64, error) {
	total := uint64(0)
	for _, child := range children {
		total += child
	}
	return total, nil
}

func (sizeSummarizer) Build(totalSizeBytes uint64) protorecord.Built[model_filesystem_pb.FileSummaryView] {
	return (&model_filesystem_pb.FileSummaryBuilder{}).
		SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).
			SetTotalSizeBytes(totalSizeBytes).Build()).
		Build()
}

func (sizeSummarizer) LeafFromView(part model_filesystem_pb.FilePartView) (uint64, error) {
	return part.GetStats().GetTotalSizeBytes(), nil
}

func (sizeSummarizer) ParentFromView(summary model_filesystem_pb.FileSummaryView) (uint64, error) {
	return summary.GetStats().GetTotalSizeBytes(), nil
}

func TestHeightAwareBuilderRootSize(t *testing.T) {
	const minimumSizeBytes = 1024
	parameters, err := chunking.NewParameters(minimumSizeBytes, 8*1024, object.SHA256V1ReferenceFormat)
	require.NoError(t, err)

	newBuilder := func() btree.Builder[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, uint64, model_core.CreatedObjectTree] {
		return btree.NewBuilder(
			t.Context(),
			btree.Options[model_core.CreatedObjectTree]{
				Capturer: model_core.CreatedObjectCapturerFunc[model_core.CreatedObjectTree](
					func(ctx context.Context, createdObject model_core.CreatedObject[model_core.CreatedObjectTree]) (model_core.CreatedObjectTree, error) {
						return model_core.CreatedObjectTree(createdObject), nil
					},
				),
				Encoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
				ChunkingParameters: parameters,
			},
			btree.Summarizer[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, uint64](sizeSummarizer{}),
		)
	}

	// Create B-trees containing a varying number of nodes.
	finalize := func(nodesCount int) []btree.Node[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, uint64] {
		builder := newBuilder()
		defer builder.Discard()
		for i := range nodesCount {
			sizeBytes := uint64(i*7919%1000 + 1)
			require.NoError(t, builder.PushLeaf(
				model_core.NewSimplePatchedMessage[model_core.CreatedObjectTree](
					(&model_filesystem_pb.FilePartBuilder{}).
						SetHole((&wellknown.EmptyBuilder{}).Build()).
						SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).
							SetTotalSizeBytes(sizeBytes).Build()).
						Build(),
				),
				sizeBytes,
			))
		}
		root, err := builder.FinalizeList()
		require.NoError(t, err)
		// Assign the indices of the references contained in
		// the root, so that it can be marshaled.
		root.Patcher.SortAndSetReferences()
		return root.Message
	}
	rootSizeBytes := func(root []btree.Node[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, uint64]) int {
		data := util.Must(protorecord.Marshal((&list_pb.ListBuilder[model_core_btree_pb.NodeView[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView]]{}).
			SetElements(btree.BuildAll(root)).
			Build()))
		return len(data)
	}

	sawParents := false
	for nodesCount := 0; nodesCount < 2000; nodesCount += 37 {
		root := finalize(nodesCount)

		// The root must either be smaller than the minimum
		// object size, or consist of a single node.
		require.True(
			t,
			len(root) <= 1 || rootSizeBytes(root) < minimumSizeBytes,
			"Root for %d nodes is %d bytes in size", nodesCount, rootSizeBytes(root),
		)

		// The total size stored in the tree must be preserved.
		expectedTotalSizeBytes, totalSizeBytes := uint64(0), uint64(0)
		for i := range nodesCount {
			expectedTotalSizeBytes += uint64(i*7919%1000 + 1)
		}
		for _, node := range root {
			totalSizeBytes += node.Summary
			if node.IsParent() {
				sawParents = true
			}
		}
		require.Equal(t, expectedTotalSizeBytes, totalSizeBytes)

		// Finalizing the same B-tree twice must yield the same
		// root.
		require.Equal(t, rootSizeBytes(root), rootSizeBytes(finalize(nodesCount)))
	}

	// Ensure that the test actually covers the case where nodes
	// need to be moved into separate objects.
	require.True(t, sawParents)
}
