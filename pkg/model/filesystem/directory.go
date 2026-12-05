package filesystem

import (
	"context"
	"iter"
	"math"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DirectoryDereference loads the contents of a directory referenced by
// a DirectoryReference. Empty directories are not backed by an object,
// meaning that no data is loaded for those.
func DirectoryDereference[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directoryReference model_core.Message[model_filesystem_pb.DirectoryReferenceView, TReference],
) (model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], error) {
	reference := directoryReference.Message.GetReference()
	if !reference.IsSet() {
		// Empty directory.
		return model_core.Nested(directoryReference, protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView]{}), nil
	}
	return model_parser.DereferenceList(
		ctx,
		reader,
		model_core.Nested(directoryReference, reference),
		/* requireNonEmpty = */ true,
	)
}

// directoryEntryCounts contains the number of nodes and
// directory_contents elements that are contained in a part of a
// directory's B-tree.
type directoryEntryCounts struct {
	nodes             uint64
	directoryNodes    uint64
	directoryContents uint64
}

func (c *directoryEntryCounts) add(other directoryEntryCounts) {
	c.nodes += other.nodes
	c.directoryNodes += other.directoryNodes
	c.directoryContents += other.directoryContents
}

func checkDirectoriesCount(counts directoryEntryCounts) (uint32, error) {
	if counts.directoryNodes != counts.directoryContents {
		return 0, status.Errorf(codes.InvalidArgument, "Directory contains %d subdirectory nodes, but %d subdirectory contents", counts.directoryNodes, counts.directoryContents)
	}
	if counts.directoryNodes > math.MaxUint32 {
		return 0, status.Error(codes.InvalidArgument, "Directory contains too many subdirectories")
	}
	return uint32(counts.directoryNodes), nil
}

func getDirectoryEntryViewCounts(entry model_filesystem_pb.DirectoryEntryView) (directoryEntryCounts, error) {
	info, err := getDirectoryEntryViewInfo(entry)
	return info.counts, err
}

// GetDirectoryDirectoriesCount returns the total number of
// subdirectories contained in a directory, without loading any objects.
func GetDirectoryDirectoriesCount(entries protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView]) (uint32, error) {
	var counts directoryEntryCounts
	for entry := range entries.Values() {
		entryCounts, err := getDirectoryEntryViewCounts(entry)
		if err != nil {
			return 0, err
		}
		counts.add(entryCounts)
	}
	return checkDirectoriesCount(counts)
}

// directoryEntryKind indicates which kind of entry is stored in a page
// of a directory's B-tree.
type directoryEntryKind int

const (
	directoryEntryKindParent directoryEntryKind = iota
	directoryEntryKindNode
	directoryEntryKindDirectoryContents
)

// directoryEntryInfo contains the properties of an entry in a page of a
// directory's B-tree that are needed to traverse it.
type directoryEntryInfo struct {
	kind directoryEntryKind
	// The name of the node, or the name of the first node contained
	// in the parent.
	key    string
	counts directoryEntryCounts
}

// directoryTree provides generic algorithms for traversing the B-tree
// of a directory. The B-tree consists of pages of entries, where pages
// are represented by TPage. This allows the same algorithms to be used
// on plain messages, views and DirectoryClusters.
type directoryTree[TPage any] struct {
	entriesCount func(page TPage) int
	entryInfo    func(page TPage, index int) (directoryEntryInfo, error)
	// descend loads the page referenced by the parent entry stored
	// at a given index.
	descend func(ctx context.Context, page TPage, index int) (TPage, error)
}

// lookupNode searches the second section of the B-tree for a node with
// a given name. Upon success, it returns the page and index at which
// the node is stored, and the number of subdirectory nodes preceding
// it. The latter can be used to locate the contents of the
// subdirectory in the first section of the B-tree.
func (t *directoryTree[TPage]) lookupNode(ctx context.Context, page TPage, name string) (TPage, int, uint64, bool, error) {
	var directoryRank uint64
	for {
		// Find the last entry containing nodes whose key
		// precedes or is equal to the name. Entries that don't
		// contain any nodes (i.e., ones that are part of the
		// first section) are skipped.
		candidateIndex, candidateRank := -1, directoryRank
		var candidate directoryEntryInfo
		rank := directoryRank
		for i := range t.entriesCount(page) {
			info, err := t.entryInfo(page, i)
			if err != nil {
				var badPage TPage
				return badPage, 0, 0, false, err
			}
			if info.kind == directoryEntryKindDirectoryContents || info.counts.nodes == 0 {
				continue
			}
			if info.key > name {
				break
			}
			candidateIndex, candidateRank, candidate = i, rank, info
			rank += info.counts.directoryNodes
		}
		if candidateIndex < 0 {
			var badPage TPage
			return badPage, 0, 0, false, nil
		}

		switch candidate.kind {
		case directoryEntryKindParent:
			var err error
			page, err = t.descend(ctx, page, candidateIndex)
			if err != nil {
				var badPage TPage
				return badPage, 0, 0, false, err
			}
			directoryRank = candidateRank
		case directoryEntryKindNode:
			if candidate.key != name {
				var badPage TPage
				return badPage, 0, 0, false, nil
			}
			return page, candidateIndex, candidateRank, true, nil
		default:
			panic("unreachable")
		}
	}
}

// getDirectoryContents returns the page and index at which the
// contents of the subdirectory with a given index are stored.
func (t *directoryTree[TPage]) getDirectoryContents(ctx context.Context, page TPage, directoryIndex uint64) (TPage, int, error) {
	remaining := directoryIndex
	for {
		parentIndex := -1
	FindEntry:
		for i := range t.entriesCount(page) {
			info, err := t.entryInfo(page, i)
			if err != nil {
				var badPage TPage
				return badPage, 0, err
			}
			if remaining < info.counts.directoryContents {
				switch info.kind {
				case directoryEntryKindParent:
					parentIndex = i
					break FindEntry
				case directoryEntryKindDirectoryContents:
					return page, i, nil
				}
			}
			remaining -= info.counts.directoryContents
		}
		if parentIndex < 0 {
			var badPage TPage
			return badPage, 0, status.Errorf(codes.InvalidArgument, "Subdirectory index %d is out of range", directoryIndex)
		}
		var err error
		page, err = t.descend(ctx, page, parentIndex)
		if err != nil {
			var badPage TPage
			return badPage, 0, err
		}
	}
}

// directoryTreeWalkState is used by directoryTree.walk() to keep track
// of its progress.
type directoryTreeWalkState struct {
	skip     uint64
	ordinal  uint64
	finished bool

	// The number of subdirectory nodes that precede the current
	// position. Only maintained when walking over nodes.
	directoryOrdinal uint64
}

// walk invokes a callback for all nodes (if contents is false) or all
// directory_contents elements (if contents is true) contained in the
// B-tree, skipping the first state.skip elements. Parts of the B-tree
// that don't contain any elements of interest are not loaded.
func (t *directoryTree[TPage]) walk(ctx context.Context, page TPage, contents bool, state *directoryTreeWalkState, yield func(page TPage, index int, state *directoryTreeWalkState) bool) (bool, error) {
	for i := range t.entriesCount(page) {
		info, err := t.entryInfo(page, i)
		if err != nil {
			return false, err
		}
		counts := info.counts
		n, remainder := counts.nodes, uint64(0)
		if contents {
			n, remainder = counts.directoryContents, counts.nodes
		}
		if info.kind == directoryEntryKindParent {
			if n <= state.skip {
				state.skip -= n
				state.ordinal += n
				state.directoryOrdinal += counts.directoryNodes
			} else {
				child, err := t.descend(ctx, page, i)
				if err != nil {
					return false, err
				}
				if cont, err := t.walk(ctx, child, contents, state, yield); !cont || err != nil {
					return cont, err
				}
			}
		} else if n > 0 {
			if state.skip > 0 {
				state.skip--
			} else if !yield(page, i, state) {
				return false, nil
			}
			state.ordinal++
			if !contents {
				state.directoryOrdinal += counts.directoryNodes
			}
		}
		if remainder > 0 {
			// We've reached the second section of the
			// B-tree. There are no more directory_contents
			// elements.
			state.finished = true
		}
		if state.finished {
			return true, nil
		}
	}
	return true, nil
}

// getDirectoryEntryViewInfo returns the properties of a DirectoryEntry
// that are needed to traverse a directory's B-tree.
func getDirectoryEntryViewInfo(entry model_filesystem_pb.DirectoryEntryView) (directoryEntryInfo, error) {
	switch leaf := entry.GetLeaf(); {
	case entry.WhichLevel() == model_core_btree_pb.Node_Parent_case:
		parent := entry.GetParent()
		directoryNodesCount := uint64(parent.GetSummary().GetDirectoryNodesCount())
		return directoryEntryInfo{
			kind: directoryEntryKindParent,
			key:  parent.GetSummary().GetFirstName(),
			counts: directoryEntryCounts{
				nodes:             uint64(parent.GetSummary().GetLeafNodesCount()) + directoryNodesCount,
				directoryNodes:    directoryNodesCount,
				directoryContents: uint64(parent.GetSummary().GetDirectoryContentsCount()),
			},
		}, nil
	case leaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_case:
		node := leaf.GetNode()
		info := directoryEntryInfo{
			kind:   directoryEntryKindNode,
			key:    node.GetName(),
			counts: directoryEntryCounts{nodes: 1},
		}
		if node.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_Directory_case {
			info.counts.directoryNodes = 1
		}
		return info, nil
	case leaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_DirectoryContents_case:
		return directoryEntryInfo{
			kind:   directoryEntryKindDirectoryContents,
			counts: directoryEntryCounts{directoryContents: 1},
		}, nil
	default:
		return directoryEntryInfo{}, status.Error(codes.InvalidArgument, "Invalid directory entry level type")
	}
}

// viewDirectoryTree is an instance of directoryTree that operates on
// views of lists of DirectoryEntry messages.
func viewDirectoryTree[TReference any](reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]]) directoryTree[model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]] {
	return directoryTree[model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]]{
		entriesCount: func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]) int {
			return page.Message.Len()
		},
		entryInfo: func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], index int) (directoryEntryInfo, error) {
			return getDirectoryEntryViewInfo(page.Message.At(index))
		},
		descend: func(ctx context.Context, page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], index int) (model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], error) {
			return model_parser.DereferenceList(
				ctx,
				reader,
				model_core.Nested(page, page.Message.At(index).GetParent().GetReference()),
				/* requireNonEmpty = */ true,
			)
		},
	}
}

// DirectoryLookupNode searches a directory for a file, symbolic link
// or subdirectory having a given name. If found, the node is returned,
// together with the index of the subdirectory among all subdirectories
// (only meaningful if the node is a directory). If not found, a message
// is returned that is not set.
func DirectoryLookupNode[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	name path.Component,
) (model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], uint64, error) {
	tree := viewDirectoryTree(reader)
	page, index, directoryIndex, found, err := tree.lookupNode(ctx, directory, name.String())
	if err != nil || !found {
		return model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference]{}, 0, err
	}
	return model_core.Nested(page, page.Message.At(index).GetLeaf().GetNode()), directoryIndex, nil
}

// DirectoryGetChild returns the contents of the subdirectory stored at
// a given index.
func DirectoryGetChild[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	directoryIndex uint64,
) (model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], error) {
	tree := viewDirectoryTree(reader)
	page, index, err := tree.getDirectoryContents(ctx, directory, directoryIndex)
	if err != nil {
		return model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]{}, err
	}
	return model_core.Nested(page, page.Message.At(index).GetLeaf().GetDirectoryContents().GetElements()), nil
}

// DirectoryLookupChild returns the contents of the subdirectory having
// a given name. If no subdirectory with the provided name exists, a
// message is returned that is not set.
func DirectoryLookupChild[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	name path.Component,
) (model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], error) {
	node, directoryIndex, err := DirectoryLookupNode(ctx, reader, directory, name)
	if err != nil || !node.IsSet() || node.Message.WhichKind() != model_filesystem_pb.DirectoryLeaf_Node_Directory_case {
		return model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]{}, err
	}
	return DirectoryGetChild(ctx, reader, directory, directoryIndex)
}

// DirectoryAllNodes returns an iterator over all files, symbolic links
// and subdirectories contained in a directory, in alphabetical order.
// The contents of subdirectories are not loaded.
func DirectoryAllNodes[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	errOut *error,
) iter.Seq[model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference]] {
	return func(yield func(model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference]) bool) {
		tree := viewDirectoryTree(reader)
		var state directoryTreeWalkState
		if _, err := tree.walk(
			ctx,
			directory,
			/* contents = */ false,
			&state,
			func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], index int, state *directoryTreeWalkState) bool {
				return yield(model_core.Nested(page, page.Message.At(index).GetLeaf().GetNode()))
			},
		); err != nil {
			*errOut = err
		}
	}
}

// DirectoryAllChildren returns an iterator over all subdirectories of
// a directory. For each subdirectory, both its node and its contents
// are returned.
func DirectoryAllChildren[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]],
	directory model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference],
	errOut *error,
) iter.Seq2[model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]] {
	return func(yield func(model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference]) bool) {
		// Iterate over the subdirectory nodes and their contents
		// in lockstep.
		var errNodes error
		nextNode, stopNodes := iter.Pull(DirectoryAllNodes(ctx, reader, directory, &errNodes))
		defer stopNodes()
		getNextDirectoryNode := func() (model_core.Message[model_filesystem_pb.DirectoryLeaf_NodeView, TReference], bool) {
			for {
				node, ok := nextNode()
				if !ok || node.Message.GetDirectory().IsSet() {
					return node, ok
				}
			}
		}

		tree := viewDirectoryTree(reader)
		var state directoryTreeWalkState
		var errYield error
		if _, err := tree.walk(
			ctx,
			directory,
			/* contents = */ true,
			&state,
			func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], TReference], index int, state *directoryTreeWalkState) bool {
				node, ok := getNextDirectoryNode()
				if !ok {
					errYield = status.Error(codes.InvalidArgument, "Directory contains more subdirectory contents than subdirectory nodes")
					return false
				}
				return yield(node, model_core.Nested(page, page.Message.At(index).GetLeaf().GetDirectoryContents().GetElements()))
			},
		); err != nil {
			*errOut = err
			return
		}
		if errYield != nil {
			*errOut = errYield
			return
		}
		if _, ok := getNextDirectoryNode(); ok {
			*errOut = status.Error(codes.InvalidArgument, "Directory contains fewer subdirectory contents than subdirectory nodes")
			return
		}
		if errNodes != nil {
			*errOut = errNodes
		}
	}
}

// maximumSymlinkEscapementLevels is a helper type for computing the
// maximum symlink escapement levels of directory hierarchies.
type maximumSymlinkEscapementLevels struct {
	levels    uint32
	unbounded bool
}

func (l *maximumSymlinkEscapementLevels) raise(levels *uint32) {
	if levels == nil {
		l.unbounded = true
	} else if l.levels < *levels {
		l.levels = *levels
	}
}

// raiseChild raises the maximum symlink escapement levels to that of a
// subdirectory. As the subdirectory is one level deeper, its value
// needs to be decremented by one.
func (l *maximumSymlinkEscapementLevels) raiseChild(child *maximumSymlinkEscapementLevels) {
	if child.unbounded {
		l.unbounded = true
	} else if child.levels > 0 && l.levels < child.levels-1 {
		l.levels = child.levels - 1
	}
}

// raiseOther raises the maximum symlink escapement levels to that of
// another part of the same directory.
func (l *maximumSymlinkEscapementLevels) raiseOther(other *maximumSymlinkEscapementLevels) {
	if other.unbounded {
		l.unbounded = true
	} else if l.levels < other.levels {
		l.levels = other.levels
	}
}

// raiseSymlinkTarget raises the maximum symlink escapement levels to
// the number of levels by which a symbolic link escapes the directory
// containing it.
func (l *maximumSymlinkEscapementLevels) raiseSymlinkTarget(target string) error {
	escapementCounter := NewEscapementCountingScopeWalker()
	if err := path.Resolve(path.UNIXFormat.NewParser(target), escapementCounter); err != nil {
		return err
	}
	l.raise(escapementCounter.GetLevels())
	return nil
}

func (l *maximumSymlinkEscapementLevels) toProto() *uint32 {
	if l.unbounded {
		return nil
	}
	return &l.levels
}

// maximumSymlinkEscapementLevelsMessage is implemented by all messages
// and views that have a maximum_symlink_escapement_levels field.
type maximumSymlinkEscapementLevelsMessage interface {
	HasMaximumSymlinkEscapementLevels() bool
	GetMaximumSymlinkEscapementLevels() uint32
}

// getMaximumSymlinkEscapementLevels returns the value of the
// maximum_symlink_escapement_levels field of a message, or nil if the
// field is not set (i.e., the escapement is not bounded).
func getMaximumSymlinkEscapementLevels(m maximumSymlinkEscapementLevelsMessage) *uint32 {
	if !m.HasMaximumSymlinkEscapementLevels() {
		return nil
	}
	levels := m.GetMaximumSymlinkEscapementLevels()
	return &levels
}

// setMaximumSymlinkEscapementLevels sets the
// maximum_symlink_escapement_levels field of a message under
// construction, if the escapement is bounded.
func setMaximumSymlinkEscapementLevels[TBuilder any](b TBuilder, set func(TBuilder, uint32) TBuilder, levels *uint32) TBuilder {
	if levels == nil {
		return b
	}
	return set(b, *levels)
}

func (l *maximumSymlinkEscapementLevels) raiseEntryViews(entries protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView]) error {
	for entry := range entries.Values() {
		if err := l.raiseEntryView(entry); err != nil {
			return err
		}
		if l.unbounded {
			return nil
		}
	}
	return nil
}

func (l *maximumSymlinkEscapementLevels) raiseEntryView(entry model_filesystem_pb.DirectoryEntryView) error {
	switch leaf := entry.GetLeaf(); {
	case entry.WhichLevel() == model_core_btree_pb.Node_Parent_case:
		l.raise(getMaximumSymlinkEscapementLevels(entry.GetParent().GetSummary()))
	case leaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_case:
		if node := leaf.GetNode(); node.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_Symlink_case {
			if err := l.raiseSymlinkTarget(node.GetSymlink().GetTarget()); err != nil {
				return util.StatusWrapf(err, "Failed to resolve target of symbolic link %#v", node.GetName())
			}
		}
	case leaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_DirectoryContents_case:
		var child maximumSymlinkEscapementLevels
		if err := child.raiseEntryViews(leaf.GetDirectoryContents().GetElements()); err != nil {
			return err
		}
		l.raiseChild(&child)
	default:
		return status.Error(codes.InvalidArgument, "Invalid directory entry level type")
	}
	return nil
}

// GetDirectoryMaximumSymlinkEscapementLevels returns the
// maximum number of levels by which symbolic links contained in a
// directory escape it, without loading any objects. Nil is returned if
// one or more symbolic links contain an absolute target.
func GetDirectoryMaximumSymlinkEscapementLevels(entries protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView]) (*uint32, error) {
	var l maximumSymlinkEscapementLevels
	if err := l.raiseEntryViews(entries); err != nil {
		return nil, err
	}
	return l.toProto(), nil
}
