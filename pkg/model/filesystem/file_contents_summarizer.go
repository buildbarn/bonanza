package filesystem

import (
	"math"
	"math/bits"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/utf8stat"
	"bonanza.build/pkg/model/core/btree"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fileContentsSummary is the summary of a part of the B-tree containing
// the contents of a file.
type fileContentsSummary struct {
	totalSizeBytes uint64
	utf8Stat       utf8stat.Stat
	sparse         bool
}

func newFileContentsStats(totalSizeBytes uint64, utf8Stat utf8stat.Stat) protorecord.Built[model_filesystem_pb.FileContentsStatsView] {
	return (&model_filesystem_pb.FileContentsStatsBuilder{}).
		SetTotalSizeBytes(totalSizeBytes).
		SetUtf8Stat(uint64(utf8Stat)).
		Build()
}

// fileContentsSummarizer is the summarizer of B-trees of type
// FileContents.
type fileContentsSummarizer struct{}

var _ btree.Summarizer[model_filesystem_pb.FilePartView, model_filesystem_pb.FileSummaryView, fileContentsSummary] = fileContentsSummarizer{}

// Combine the summaries of the children of a parent node, by adding up
// their sizes and combining their UTF-8 stats.
func (fileContentsSummarizer) Combine(children []fileContentsSummary) (fileContentsSummary, error) {
	summary := fileContentsSummary{utf8Stat: children[0].utf8Stat}
	for i, child := range children {
		var carryOut uint64
		summary.totalSizeBytes, carryOut = bits.Add64(summary.totalSizeBytes, child.totalSizeBytes, 0)
		if carryOut > 0 {
			return fileContentsSummary{}, status.Errorf(codes.InvalidArgument, "Combined size of all parts exceeds maximum file size of %d bytes", uint64(math.MaxUint64))
		}
		if i > 0 {
			summary.utf8Stat = utf8stat.Combine(summary.utf8Stat, child.utf8Stat)
		}
		summary.sparse = summary.sparse || child.sparse
	}
	return summary, nil
}

// Build the summary of a parent node.
func (fileContentsSummarizer) Build(summary fileContentsSummary) protorecord.Built[model_filesystem_pb.FileSummaryView] {
	return (&model_filesystem_pb.FileSummaryBuilder{}).
		SetStats(newFileContentsStats(summary.totalSizeBytes, summary.utf8Stat)).
		SetSparse(summary.sparse).
		Build()
}

// LeafFromView returns the summary of a chunk or hole.
func (fileContentsSummarizer) LeafFromView(part model_filesystem_pb.FilePartView) (fileContentsSummary, error) {
	stats := part.GetStats()
	return fileContentsSummary{
		totalSizeBytes: stats.GetTotalSizeBytes(),
		utf8Stat:       utf8stat.Stat(stats.GetUtf8Stat()),
		sparse:         part.WhichKind() == model_filesystem_pb.FilePart_Hole_case,
	}, nil
}

// ParentFromView returns the summary of a parent node.
func (fileContentsSummarizer) ParentFromView(summary model_filesystem_pb.FileSummaryView) (fileContentsSummary, error) {
	stats := summary.GetStats()
	return fileContentsSummary{
		totalSizeBytes: stats.GetTotalSizeBytes(),
		utf8Stat:       utf8stat.Stat(stats.GetUtf8Stat()),
		sparse:         summary.GetSparse(),
	}, nil
}

// GetFileContentsStats returns the size and the summary of the data of
// a node of the B-tree containing the contents of a file.
func GetFileContentsStats(contents model_filesystem_pb.FileContentsView) model_filesystem_pb.FileContentsStatsView {
	if contents.WhichLevel() == model_core_btree_pb.Node_Parent_case {
		return contents.GetParent().GetSummary().GetStats()
	}
	return contents.GetLeaf().GetStats()
}

// GetFileContentsReference returns the reference stored in a node of
// the B-tree containing the contents of a file. For chunks, this is
// the reference of the object containing the chunk's data. For parent
// nodes, this is the reference of the object containing the children.
// For holes, the reference is not set.
func GetFileContentsReference(contents model_filesystem_pb.FileContentsView) model_core_pb.DecodableReferenceView {
	if contents.WhichLevel() == model_core_btree_pb.Node_Parent_case {
		return contents.GetParent().GetReference()
	}
	return contents.GetLeaf().GetChunkReference()
}
