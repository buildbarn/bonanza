package filesystem

import (
	"math"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// directoryEntrySummary is the summary of a part of the B-tree of a
// directory. It contains the properties of the entries that are needed
// to traverse the B-tree, and the maximum number of levels by which
// symbolic links contained in the entries escape the directory.
type directoryEntrySummary struct {
	info             directoryEntryInfo
	escapementLevels maximumSymlinkEscapementLevels
}

// directoryEntrySummarizer is the summarizer of B-trees of type
// DirectoryEntry.
type directoryEntrySummarizer struct{}

var _ btree.Summarizer[model_filesystem_pb.DirectoryLeafView, model_filesystem_pb.DirectorySummaryView, directoryEntrySummary] = directoryEntrySummarizer{}

// Combine the summaries of the children of a parent node, by adding
// up the number of entries, and taking the name of the first node.
func (directoryEntrySummarizer) Combine(children []directoryEntrySummary) (directoryEntrySummary, error) {
	summary := directoryEntrySummary{
		info: directoryEntryInfo{
			kind: directoryEntryKindParent,
			key:  children[0].info.key,
		},
	}
	for i := range children {
		child := &children[i]
		summary.info.counts.add(child.info.counts)
		summary.escapementLevels.raiseOther(&child.escapementLevels)
	}
	if summary.info.counts.nodes > math.MaxUint32 || summary.info.counts.directoryContents > math.MaxUint32 {
		return directoryEntrySummary{}, status.Error(codes.InvalidArgument, "Directory B-tree contains too many entries")
	}
	return summary, nil
}

// Build the summary of a parent node.
func (directoryEntrySummarizer) Build(summary directoryEntrySummary) protorecord.Built[model_filesystem_pb.DirectorySummaryView] {
	counts := &summary.info.counts
	return setMaximumSymlinkEscapementLevels(
		(&model_filesystem_pb.DirectorySummaryBuilder{}).
			SetFirstName(summary.info.key).
			SetLeafNodesCount(uint32(counts.nodes-counts.directoryNodes)).
			SetDirectoryNodesCount(uint32(counts.directoryNodes)).
			SetDirectoryContentsCount(uint32(counts.directoryContents)),
		(*model_filesystem_pb.DirectorySummaryBuilder).SetMaximumSymlinkEscapementLevels,
		summary.escapementLevels.toProto(),
	).Build()
}

// LeafFromView returns the summary of a node or directory_contents
// element that is backed by storage.
func (directoryEntrySummarizer) LeafFromView(entry model_filesystem_pb.DirectoryLeafView) (directoryEntrySummary, error) {
	var summary directoryEntrySummary
	switch entry.WhichKind() {
	case model_filesystem_pb.DirectoryLeaf_Node_case:
		node := entry.GetNode()
		summary.info = directoryEntryInfo{
			kind:   directoryEntryKindNode,
			key:    node.GetName(),
			counts: directoryEntryCounts{nodes: 1},
		}
		switch node.WhichKind() {
		case model_filesystem_pb.DirectoryLeaf_Node_Directory_case:
			summary.info.counts.directoryNodes = 1
		case model_filesystem_pb.DirectoryLeaf_Node_Symlink_case:
			if err := summary.escapementLevels.raiseSymlinkTarget(node.GetSymlink().GetTarget()); err != nil {
				return directoryEntrySummary{}, util.StatusWrapf(err, "Failed to resolve target of symbolic link %#v", node.GetName())
			}
		}
	case model_filesystem_pb.DirectoryLeaf_DirectoryContents_case:
		summary.info = directoryEntryInfo{
			kind:   directoryEntryKindDirectoryContents,
			counts: directoryEntryCounts{directoryContents: 1},
		}
		var child maximumSymlinkEscapementLevels
		if err := child.raiseEntryViews(entry.GetDirectoryContents().GetElements()); err != nil {
			return directoryEntrySummary{}, err
		}
		summary.escapementLevels.raiseChild(&child)
	default:
		return directoryEntrySummary{}, status.Error(codes.InvalidArgument, "Invalid directory entry kind")
	}
	return summary, nil
}

// ParentFromView returns the summary of a parent node that is backed
// by storage.
func (directoryEntrySummarizer) ParentFromView(summary model_filesystem_pb.DirectorySummaryView) (directoryEntrySummary, error) {
	directoryNodesCount := uint64(summary.GetDirectoryNodesCount())
	s := directoryEntrySummary{
		info: directoryEntryInfo{
			kind: directoryEntryKindParent,
			key:  summary.GetFirstName(),
			counts: directoryEntryCounts{
				nodes:             uint64(summary.GetLeafNodesCount()) + directoryNodesCount,
				directoryNodes:    directoryNodesCount,
				directoryContents: uint64(summary.GetDirectoryContentsCount()),
			},
		},
	}
	s.escapementLevels.raise(getMaximumSymlinkEscapementLevels(summary))
	return s, nil
}
