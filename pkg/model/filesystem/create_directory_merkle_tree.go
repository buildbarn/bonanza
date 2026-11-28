package filesystem

import (
	"context"
	"encoding"
	"math"
	"sort"
	"sync/atomic"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_format "bonanza.build/pkg/model/format"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// CapturableDirectory is an interface for a directory that can be
// traversed by CreateFileMerkleTree().
type CapturableDirectory[TDirectory, TFile model_core.ReferenceMetadata] interface {
	// Identical to filesystem.Directory.
	Close() error
	ReadDir() ([]filesystem.FileInfo, error)
	Readlink(name path.Component) (path.Parser, error)

	// Enter a directory, so that it may be traversed. The
	// implementation has the possibility to return an existing
	// directory instead. This can be of use when computing a Merkle
	// tree that is based on an existing directory structure that is
	// altered slightly.
	EnterCapturableDirectory(name path.Component) (*CreatedDirectory[TDirectory], CapturableDirectory[TDirectory, TFile], error)

	// Open a file, so that a Merkle tree of its contents can be
	// computed. The actual Merkle tree computation is performed by
	// calling CapturableFile.CreateFileMerkleTree(). That way file
	// Merkle tree computation can happen in parallel.
	OpenForFileMerkleTreeCreation(name path.Component) (CapturableFile[TFile], error)
}

// CapturableFile is called into by CreateFileMerkleTree() to obtain a
// Merkle tree for a given file. Either one of these methods will be
// called exactly once.
type CapturableFile[TFile model_core.ReferenceMetadata] interface {
	CreateFileMerkleTree(ctx context.Context) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TFile], error)
	Discard()
}

type simpleCapturableFile[TFile model_core.ReferenceMetadata] struct {
	fileContents model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TFile]
}

// NewSimpleCapturableFile creates a CapturableFile that returns a
// FileContents message that was computed previously. This can be used
// to place already existing files in directory Merkle trees.
func NewSimpleCapturableFile[TFile model_core.ReferenceMetadata](fileContents model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TFile]) CapturableFile[TFile] {
	return &simpleCapturableFile[TFile]{
		fileContents: fileContents,
	}
}

func (cf *simpleCapturableFile[TFile]) CreateFileMerkleTree(ctx context.Context) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TFile], error) {
	return cf.fileContents, nil
}

func (cf *simpleCapturableFile[TFile]) Discard() {
	cf.fileContents.Discard()
}

type unfinalizedDirectory[TDirectory, TFile model_core.ReferenceMetadata] struct {
	// Nodes of all children, in alphabetical order. The contents
	// of files are filled in asynchronously.
	nodes       []unfinalizedNode[TFile]
	directories []CreatedDirectory[TDirectory]

	unfinalizedCount atomic.Uint32
	parent           *unfinalizedDirectory[TDirectory, TFile]
	out              *CreatedDirectory[TDirectory]
}

type unfinalizedNode[TFile model_core.ReferenceMetadata] struct {
	name          string
	fileType      filesystem.FileType
	isExecutable  bool
	symlinkTarget string
	fileContents  model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TFile]
	// For directories, the index in unfinalizedDirectory.directories.
	directoryIndex int
}

type directoryMerkleTreeBuilder[TDirectory, TFile model_core.ReferenceMetadata] struct {
	context     context.Context
	concurrency *semaphore.Weighted
	group       *errgroup.Group
	parameters  *DirectoryCreationParameters
	capturer    DirectoryMerkleTreeCapturer[TDirectory, TFile]
}

func (b *directoryMerkleTreeBuilder[TDirectory, TFile]) walkDirectory(
	directory CapturableDirectory[TDirectory, TFile],
	directoryPath *path.Trace,
	parent *unfinalizedDirectory[TDirectory, TFile],
	out *CreatedDirectory[TDirectory],
) error {
	if b.context.Err() != nil {
		return util.StatusFromContext(b.context)
	}

	// Obtain the list of children and count them. That way we can
	// simplify the reference counting scheme. It also allows us to
	// create lists that don't need further resizing, meaning any
	// references to elements remain stable.
	entries, err := directory.ReadDir()
	if err != nil {
		return util.StatusWrapf(err, "Failed to read contents of directory %#v", directoryPath.GetUNIXString())
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name().String() < entries[j].Name().String()
	})
	directoriesCount, filesCount, nodesCount := 0, 0, 0
	for _, entry := range entries {
		switch entry.Type() {
		case filesystem.FileTypeDirectory:
			directoriesCount++
			nodesCount++
		case filesystem.FileTypeRegularFile:
			filesCount++
			nodesCount++
		case filesystem.FileTypeSymlink:
			nodesCount++
		}
	}
	if uint64(nodesCount) >= math.MaxUint32 {
		return status.Errorf(codes.InvalidArgument, "Directory %#v contains too many entries", directoryPath.GetUNIXString())
	}

	ud := unfinalizedDirectory[TDirectory, TFile]{
		nodes:       make([]unfinalizedNode[TFile], 0, nodesCount),
		directories: make([]CreatedDirectory[TDirectory], directoriesCount),
		parent:      parent,
		out:         out,
	}
	ud.unfinalizedCount.Store(uint32(directoriesCount + filesCount + 1))

	finalized := uint32(1)
	nextDirectoryIndex := 0
	for _, entry := range entries {
		name := entry.Name()
		switch entry.Type() {
		case filesystem.FileTypeDirectory:
			childPath := directoryPath.Append(name)
			childExisting, childDirectory, err := directory.EnterCapturableDirectory(name)
			if err != nil {
				return util.StatusWrapf(err, "Failed to open directory %#v", childPath.GetUNIXString())
			}
			directoryIndex := nextDirectoryIndex
			nextDirectoryIndex++
			ud.nodes = append(ud.nodes, unfinalizedNode[TFile]{
				name:           name.String(),
				directoryIndex: directoryIndex,
			})
			if childOut := &ud.directories[directoryIndex]; childExisting == nil {
				err = b.walkDirectory(
					childDirectory,
					childPath,
					&ud,
					childOut,
				)
				childDirectory.Close()
				if err != nil {
					return err
				}
			} else {
				// There is no need to recursively
				// traverse this directory, as the
				// directory's contents were computed
				// previously.
				*childOut = *childExisting
				finalized++
			}
		case filesystem.FileTypeRegularFile:
			f, err := directory.OpenForFileMerkleTreeCreation(name)
			if err != nil {
				return util.StatusWrapf(err, "Failed to open file %#v", directoryPath.Append(name).GetUNIXString())
			}
			ud.nodes = append(ud.nodes, unfinalizedNode[TFile]{
				name:           name.String(),
				fileType:       filesystem.FileTypeRegularFile,
				isExecutable:   entry.IsExecutable(),
				directoryIndex: -1,
			})
			fileNode := &ud.nodes[len(ud.nodes)-1]

			if err := util.AcquireSemaphore(b.context, b.concurrency, 1); err != nil {
				f.Discard()
				return err
			}
			b.group.Go(func() error {
				defer b.concurrency.Release(1)

				fileContents, err := f.CreateFileMerkleTree(b.context)
				if err != nil {
					return util.StatusWrapf(err, "Failed to create Merkle tree for file %#v", directoryPath.Append(name).GetUNIXString())
				}
				fileNode.fileContents = fileContents
				return b.maybeFinalizeDirectory(&ud, 1)
			})
		case filesystem.FileTypeSymlink:
			targetParser, err := directory.Readlink(name)
			if err != nil {
				return util.StatusWrapf(err, "Failed to read target of symbolic link %#v", directoryPath.Append(name).GetUNIXString())
			}

			// Convert the symlink target to a string.
			targetBuilder, scopeWalker := path.EmptyBuilder.Join(path.VoidScopeWalker)
			if err := path.Resolve(targetParser, scopeWalker); err != nil {
				return util.StatusWrapf(err, "Failed to resolve target of symbolic link %#v", directoryPath.Append(name).GetUNIXString())
			}
			ud.nodes = append(ud.nodes, unfinalizedNode[TFile]{
				name:           name.String(),
				fileType:       filesystem.FileTypeSymlink,
				symlinkTarget:  targetBuilder.GetUNIXString(),
				directoryIndex: -1,
			})
		}
	}

	return b.maybeFinalizeDirectory(&ud, finalized)
}

func (b *directoryMerkleTreeBuilder[TDirectory, TFile]) maybeFinalizeDirectory(ud *unfinalizedDirectory[TDirectory, TFile], count uint32) error {
	for ; ud.unfinalizedCount.Add(-count) == 0; ud = ud.parent {
		count = 1
		createdDirectory, err := b.finalizeDirectory(ud)
		if err != nil {
			return err
		}
		*ud.out = createdDirectory
	}
	return nil
}

func (b *directoryMerkleTreeBuilder[TDirectory, TFile]) finalizeDirectory(ud *unfinalizedDirectory[TDirectory, TFile]) (CreatedDirectory[TDirectory], error) {
	nodes := make([]DirectoryNode[TDirectory], 0, len(ud.nodes))
	for _, unfinalizedNode := range ud.nodes {
		if unfinalizedNode.directoryIndex >= 0 {
			nodes = append(nodes, NewSubdirectoryDirectoryNode(unfinalizedNode.name, &ud.directories[unfinalizedNode.directoryIndex]))
			continue
		}
		switch unfinalizedNode.fileType {
		case filesystem.FileTypeRegularFile:
			var fileContents model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TDirectory]
			if unfinalizedNode.fileContents.IsSet() {
				fileContents = model_core.NewPatchedMessage(
					unfinalizedNode.fileContents.Message,
					model_core.MapReferenceMessagePatcherMetadata(
						unfinalizedNode.fileContents.Patcher,
						func(capturedObject model_core.MetadataEntry[TFile]) TDirectory {
							return b.capturer.CaptureFileNode(capturedObject.Metadata)
						},
					),
				)
			}
			nodes = append(nodes, NewFileDirectoryNode(unfinalizedNode.name, unfinalizedNode.isExecutable, fileContents))
		case filesystem.FileTypeSymlink:
			nodes = append(nodes, NewSymlinkDirectoryNode[TDirectory](unfinalizedNode.name, unfinalizedNode.symlinkTarget))
		default:
			panic("unexpected node kind")
		}
	}
	return CreateDirectory(
		b.context,
		b.parameters,
		model_core.CreatedObjectCapturerFunc[TDirectory](b.capturer.CaptureDirectory),
		nodes,
	)
}

// DirectoryNode is a file, symbolic link or subdirectory that is
// provided to CreateDirectory(). Instances can be created using
// NewFileDirectoryNode(), NewSymlinkDirectoryNode(),
// NewSubdirectoryDirectoryNode() and NewDirectoryNodeFromView().
type DirectoryNode[TDirectory model_core.ReferenceMetadata] struct {
	name string

	// If the node is a file or a symbolic link, a builder of the
	// DirectoryEntry.Node message. For symbolic links, the target
	// is also provided separately, so that the maximum symlink
	// escapement levels can be computed.
	leaf          model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryEntry_NodeView], TDirectory]
	isSymlink     bool
	symlinkTarget string

	// If the node is a subdirectory, the subdirectory that was
	// created previously.
	directory *CreatedDirectory[TDirectory]
}

// NewFileDirectoryNode creates a DirectoryNode for a regular file. If
// the file is empty, the file contents should not be set.
func NewFileDirectoryNode[TDirectory model_core.ReferenceMetadata](
	name string,
	isExecutable bool,
	fileContents model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], TDirectory],
) DirectoryNode[TDirectory] {
	patcher := model_core.NewReferenceMessagePatcher[TDirectory]()
	fileProperties := (&model_filesystem_pb.FilePropertiesBuilder{}).SetIsExecutable(isExecutable)
	if fileContents.IsSet() {
		if fileContents.Message.IsSet() {
			fileProperties.SetContents(fileContents.Merge(patcher))
		} else {
			fileContents.Discard()
		}
	}
	return DirectoryNode[TDirectory]{
		name: name,
		leaf: model_core.NewPatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryEntry_NodeView]](
			(&model_filesystem_pb.DirectoryEntry_NodeBuilder{}).
				SetName(name).
				SetFile(fileProperties.Build()).Build(),
			patcher,
		),
	}
}

// NewSymlinkDirectoryNode creates a DirectoryNode for a symbolic link.
func NewSymlinkDirectoryNode[TDirectory model_core.ReferenceMetadata](name, target string) DirectoryNode[TDirectory] {
	return DirectoryNode[TDirectory]{
		name: name,
		leaf: model_core.NewSimplePatchedMessage[TDirectory, protorecord.Built[model_filesystem_pb.DirectoryEntry_NodeView]](
			(&model_filesystem_pb.DirectoryEntry_NodeBuilder{}).
				SetName(name).
				SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).SetTarget(target).Build()).Build(),
		),
		isSymlink:     true,
		symlinkTarget: target,
	}
}

// NewSubdirectoryDirectoryNode creates a DirectoryNode for a
// subdirectory that was created previously.
func NewSubdirectoryDirectoryNode[TDirectory model_core.ReferenceMetadata](name string, directory *CreatedDirectory[TDirectory]) DirectoryNode[TDirectory] {
	return DirectoryNode[TDirectory]{
		name:      name,
		directory: directory,
	}
}

// NewDirectoryNodeFromView creates a DirectoryNode for a file or
// symbolic link that is contained in an existing directory. The node is
// copied as is, without unmarshaling it.
func NewDirectoryNodeFromView[TReference object.BasicReference, TDirectory model_core.ReferenceMetadata](
	node model_core.Message[model_filesystem_pb.DirectoryEntry_NodeView, TReference],
	capturer model_core.ExistingObjectCapturer[TReference, TDirectory],
) (DirectoryNode[TDirectory], error) {
	name := node.Message.GetName()
	directoryNode := DirectoryNode[TDirectory]{name: name}
	switch node.Message.WhichKind() {
	case model_filesystem_pb.DirectoryEntry_Node_File_case:
	case model_filesystem_pb.DirectoryEntry_Node_Symlink_case:
		directoryNode.isSymlink = true
		directoryNode.symlinkTarget = node.Message.GetSymlink().GetTarget()
	default:
		return DirectoryNode[TDirectory]{}, status.Errorf(codes.InvalidArgument, "Node %#v is not a file or symbolic link", name)
	}
	patcher := model_core.NewReferenceMessagePatcher[TDirectory]()
	directoryNode.leaf = model_core.NewPatchedMessage[protorecord.Built[model_filesystem_pb.DirectoryEntry_NodeView]](
		model_core.EmbedView(patcher, node, model_core.NewExistingObjectMetadataCreator(node.OutgoingReferences, capturer)),
		patcher,
	)
	return directoryNode, nil
}

// directoryEntry is an entry in a page of the B-tree of a directory
// that is under construction. In addition to a builder of the
// DirectoryEntry message, it holds the properties of the entry that are
// needed to compute the parent nodes of the B-tree. These cannot be
// obtained from the builder.
type directoryEntry struct {
	protorecord.Built[model_filesystem_pb.DirectoryEntryView]

	info directoryEntryInfo
	// The maximum number of levels by which symbolic links
	// contained in the entry escape the directory.
	escapementLevels maximumSymlinkEscapementLevels
}

func newDirectoryEntryWithNode(node protorecord.Built[model_filesystem_pb.DirectoryEntry_NodeView]) *model_filesystem_pb.DirectoryEntryBuilder {
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).SetNode(node)
}

func newDirectoryContents(entries []directoryEntry) *model_filesystem_pb.DirectoryEntry_DirectoryContentsBuilder {
	contents := &model_filesystem_pb.DirectoryEntry_DirectoryContentsBuilder{}
	for _, entry := range entries {
		contents.AddEntries(entry.Built)
	}
	return contents
}

// CreateDirectory creates the B-tree of a single directory, given its
// files, symbolic links and subdirectories. The nodes must be provided
// in alphabetical order. Subdirectories must have been created
// previously.
//
// This function can be used to construct directory hierarchies from
// existing files and directories, as opposed to obtaining them from a
// file system, as done by CreateDirectoryMerkleTree().
func CreateDirectory[TDirectory model_core.ReferenceMetadata](
	ctx context.Context,
	parameters *DirectoryCreationParameters,
	capturer model_core.CreatedObjectCapturer[TDirectory],
	nodes []DirectoryNode[TDirectory],
) (CreatedDirectory[TDirectory], error) {
	treeBuilder := newDirectoryEntriesBTreeBuilder(
		parameters,
		newDirectoryEntryBuilderParentNodeComputer(ctx, capturer),
	)
	defer treeBuilder.Discard()

	// First section: the contents of all subdirectories, in the
	// same order as the subdirectory nodes.
	var escapementLevels maximumSymlinkEscapementLevels
	directoriesCount := uint32(0)
	for i := range nodes {
		node := &nodes[i]
		if node.directory == nil {
			if node.isSymlink {
				if err := escapementLevels.raiseSymlinkTarget(node.symlinkTarget); err != nil {
					return CreatedDirectory[TDirectory]{}, util.StatusWrapf(err, "Failed to resolve target of symbolic link %#v", node.name)
				}
			}
			continue
		}

		createdDirectory := node.directory
		var child maximumSymlinkEscapementLevels
		child.raise(createdDirectory.MaximumSymlinkEscapementLevels)
		var childContribution maximumSymlinkEscapementLevels
		childContribution.raiseChild(&child)
		escapementLevels.raiseOther(&childContribution)
		directoriesCount++

		// The top level of the subdirectory's B-tree is bounded
		// in size, meaning it can be embedded as is.
		directoryContents := createdDirectory.entries.Move()
		if err := treeBuilder.PushChild(
			model_core.NewPatchedMessage(
				directoryEntry{
					Built: (&model_filesystem_pb.DirectoryEntryBuilder{}).
						SetDirectoryContents(newDirectoryContents(directoryContents.Message).Build()).Build(),
					info: directoryEntryInfo{
						kind:   directoryEntryKindDirectoryContents,
						counts: directoryEntryCounts{directoryContents: 1},
					},
					escapementLevels: childContribution,
				},
				directoryContents.Patcher,
			),
		); err != nil {
			return CreatedDirectory[TDirectory]{}, err
		}
	}

	// Second section: nodes for all files, symbolic links and
	// subdirectories, in alphabetical order.
	for i := range nodes {
		node := &nodes[i]
		var entry directoryEntry
		var patcher *model_core.ReferenceMessagePatcher[TDirectory]
		if node.directory != nil {
			entry = directoryEntry{
				Built: (&model_filesystem_pb.DirectoryEntryBuilder{}).
					SetNode(
						(&model_filesystem_pb.DirectoryEntry_NodeBuilder{}).
							SetName(node.name).
							SetDirectory((&model_filesystem_pb.DirectoryPropertiesBuilder{}).
								SetDirectoriesCount(node.directory.DirectoriesCount).Build()).Build(),
					).Build(),
				info: directoryEntryInfo{
					kind:   directoryEntryKindNode,
					key:    node.name,
					counts: directoryEntryCounts{nodes: 1, directoryNodes: 1},
				},
			}
			patcher = model_core.NewReferenceMessagePatcher[TDirectory]()
		} else {
			leaf := node.leaf.Move()
			entry = directoryEntry{
				Built: newDirectoryEntryWithNode(leaf.Message).Build(),
				info: directoryEntryInfo{
					kind:   directoryEntryKindNode,
					key:    node.name,
					counts: directoryEntryCounts{nodes: 1},
				},
			}
			if node.isSymlink {
				// Errors were already reported above.
				_ = entry.escapementLevels.raiseSymlinkTarget(node.symlinkTarget)
			}
			patcher = leaf.Patcher
		}
		if err := treeBuilder.PushChild(model_core.NewPatchedMessage(entry, patcher)); err != nil {
			return CreatedDirectory[TDirectory]{}, err
		}
	}

	// FinalizeList() ensures that the top level of the B-tree is
	// bounded in size, so that it can be embedded into the B-tree
	// of the parent directory. As this is also done for root
	// directories, the top level of a directory's B-tree is
	// identical, regardless of whether it's a root directory or a
	// subdirectory.
	entries, err := treeBuilder.FinalizeList()
	if err != nil {
		return CreatedDirectory[TDirectory]{}, util.StatusWrap(err, "Failed to finalize directory B-tree")
	}
	return CreatedDirectory[TDirectory]{
		entries:                        entries,
		DirectoriesCount:               directoriesCount,
		MaximumSymlinkEscapementLevels: escapementLevels.toProto(),
	}, nil
}

// newDirectoryEntryBuilderParentNodeComputer creates a
// ParentNodeComputer for the B-trees of directories under construction.
// Parent nodes contain the number of nodes and subdirectories contained
// in the part of the B-tree, the name of its first node, and the
// maximum symlink escapement levels.
func newDirectoryEntryBuilderParentNodeComputer[TMetadata model_core.ReferenceMetadata](
	ctx context.Context,
	capturer model_core.CreatedObjectCapturer[TMetadata],
) btree.ParentNodeComputer[directoryEntry, TMetadata] {
	return func(
		createdObject model_core.Decodable[model_core.CreatedObject[TMetadata]],
		childNodes []directoryEntry,
	) (model_core.PatchedMessage[directoryEntry, TMetadata], error) {
		var counts directoryEntryCounts
		var escapementLevels maximumSymlinkEscapementLevels
		for i := range childNodes {
			childNode := &childNodes[i]
			counts.add(childNode.info.counts)
			escapementLevels.raiseOther(&childNode.escapementLevels)
		}
		if counts.nodes > math.MaxUint32 || counts.directoryContents > math.MaxUint32 {
			return model_core.PatchedMessage[directoryEntry, TMetadata]{}, status.Error(codes.InvalidArgument, "Directory B-tree contains too many entries")
		}
		var firstName string
		if len(childNodes) > 0 {
			firstName = childNodes[0].info.key
		}

		metadataEntry, err := createdObject.Value.Capture(ctx, capturer)
		if err != nil {
			return model_core.PatchedMessage[directoryEntry, TMetadata]{}, err
		}
		capturedObject := model_core.CopyDecodable(createdObject, metadataEntry)
		patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
		return model_core.NewPatchedMessage(
			directoryEntry{
				Built: (&model_filesystem_pb.DirectoryEntryBuilder{}).
					SetParent(
						setMaximumSymlinkEscapementLevels(
							(&model_filesystem_pb.DirectoryEntry_ParentBuilder{}).
								SetReference(patcher.AddDecodableReference(capturedObject).Build()).
								SetFirstName(firstName).
								SetLeafNodesCount(uint32(counts.nodes-counts.directoryNodes)).
								SetDirectoryNodesCount(uint32(counts.directoryNodes)).
								SetDirectoryContentsCount(uint32(counts.directoryContents)),
							(*model_filesystem_pb.DirectoryEntry_ParentBuilder).SetMaximumSymlinkEscapementLevels,
							escapementLevels.toProto(),
						).Build(),
					).Build(),
				info: directoryEntryInfo{
					kind:   directoryEntryKindParent,
					key:    firstName,
					counts: counts,
				},
				escapementLevels: escapementLevels,
			},
			patcher,
		), nil
	}
}

// newDirectoryEntriesBTreeBuilder creates a B-tree builder that is
// capable of constructing the B-trees of directories.
func newDirectoryEntriesBTreeBuilder[TMetadata model_core.ReferenceMetadata](
	parameters *DirectoryCreationParameters,
	parentNodeComputer btree.ParentNodeComputer[directoryEntry, TMetadata],
) btree.Builder[directoryEntry, TMetadata] {
	return btree.NewHeightAwareBuilder(
		btree.NewProllyChunkerFactory[TMetadata](
			parameters.directoriesParameters,
			/* isParent = */ func(entry directoryEntry) bool {
				return entry.info.kind == directoryEntryKindParent
			},
		),
		btree.NewObjectCreatingNodeMerger(
			parameters.encoder,
			parameters.referenceFormat,
			parentNodeComputer,
		),
	)
}

// CreatedDirectory contains the message of the root directory of the
// directory hierarchy for which a Merkle tree was created. It also
// contains all of the metadata that needs to be available when creating
// a DirectoryReference message for referring to the root directory.
type CreatedDirectory[TDirectory model_core.ReferenceMetadata] struct {
	// The top level of the directory's B-tree.
	entries model_core.PatchedMessage[[]directoryEntry, TDirectory]
	// The number of subdirectories contained in the directory.
	DirectoriesCount               uint32
	MaximumSymlinkEscapementLevels *uint32
}

// NewCreatedDirectoryFromView creates a CreatedDirectory for an
// existing directory, recomputing DirectoriesCount and
// MaximumSymlinkEscapementLevels from the top level of the directory's
// B-tree. The entries of the directory are copied as is, without
// unmarshaling them.
//
// This function can be used to embed an existing directory in a Merkle
// tree for which no DirectoryReference exists (e.g., because it was not
// the root directory of a directory cluster). In cases where a
// DirectoryReference is available, NewCreatedDirectoryFromReferencedView()
// should be used instead.
func NewCreatedDirectoryFromView[TReference object.BasicReference, TDirectory model_core.ReferenceMetadata](
	contents model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference],
	capturer model_core.ExistingObjectCapturer[TReference, TDirectory],
) (*CreatedDirectory[TDirectory], error) {
	directoriesCount, err := GetDirectoryDirectoriesCount(contents.Message)
	if err != nil {
		return nil, err
	}
	maximumSymlinkEscapementLevels, err := GetDirectoryMaximumSymlinkEscapementLevels(contents.Message)
	if err != nil {
		return nil, err
	}
	entries, err := embedDirectoryEntries(contents, capturer)
	if err != nil {
		return nil, err
	}
	return &CreatedDirectory[TDirectory]{
		entries:                        entries,
		DirectoriesCount:               directoriesCount,
		MaximumSymlinkEscapementLevels: maximumSymlinkEscapementLevels,
	}, nil
}

// NewCreatedDirectoryFromReferencedView creates a CreatedDirectory for
// an existing directory that is referenced by a DirectoryReference.
// DirectoriesCount and MaximumSymlinkEscapementLevels are obtained
// from the DirectoryReference.
func NewCreatedDirectoryFromReferencedView[TReference object.BasicReference, TDirectory model_core.ReferenceMetadata](
	directoryReference model_filesystem_pb.DirectoryReferenceView,
	contents model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference],
	capturer model_core.ExistingObjectCapturer[TReference, TDirectory],
) (CreatedDirectory[TDirectory], error) {
	entries, err := embedDirectoryEntries(contents, capturer)
	if err != nil {
		return CreatedDirectory[TDirectory]{}, err
	}
	return CreatedDirectory[TDirectory]{
		entries:                        entries,
		DirectoriesCount:               directoryReference.GetDirectoriesCount(),
		MaximumSymlinkEscapementLevels: getMaximumSymlinkEscapementLevels(directoryReference),
	}, nil
}

func embedDirectoryEntries[TReference object.BasicReference, TDirectory model_core.ReferenceMetadata](
	contents model_core.Message[protorecord.Repeated[model_filesystem_pb.DirectoryEntryView], TReference],
	capturer model_core.ExistingObjectCapturer[TReference, TDirectory],
) (model_core.PatchedMessage[[]directoryEntry, TDirectory], error) {
	patcher := model_core.NewReferenceMessagePatcher[TDirectory]()
	createMetadata := model_core.NewExistingObjectMetadataCreator(contents.OutgoingReferences, capturer)
	entries := make([]directoryEntry, 0, contents.Message.Len())
	for entry := range contents.Message.Values() {
		info, err := getDirectoryEntryViewInfo(entry)
		if err != nil {
			patcher.Discard()
			return model_core.PatchedMessage[[]directoryEntry, TDirectory]{}, err
		}
		newEntry := directoryEntry{
			Built: model_core.EmbedView(patcher, model_core.Nested(contents, entry), createMetadata),
			info:  info,
		}
		if err := newEntry.escapementLevels.raiseEntryView(entry); err != nil {
			patcher.Discard()
			return model_core.PatchedMessage[[]directoryEntry, TDirectory]{}, err
		}
		entries = append(entries, newEntry)
	}
	return model_core.NewPatchedMessage(entries, patcher), nil
}

// IsEmpty returns true if the directory does not contain any entries.
// Such directories are referenced by a DirectoryReference whose
// reference is not set.
func (cd *CreatedDirectory[TDirectory]) IsEmpty() bool {
	return len(cd.entries.Message) == 0
}

// Discard any resources owned by the directory.
func (cd *CreatedDirectory[TDirectory]) Discard() {
	cd.entries.Discard()
}

// ToMarshaler returns a BinaryMarshaler of the top level of the
// directory's B-tree, which can be used to store it in a separate
// object. Ownership of the references is transferred to the returned
// message.
func (cd *CreatedDirectory[TDirectory]) ToMarshaler() model_core.PatchedMessage[encoding.BinaryMarshaler, TDirectory] {
	return cd.entries.Move().ToMarshaler(model_format.MessageListMarshaler[directoryEntry]{})
}

// NewInlineCandidateMarshaler returns a BinaryMarshaler of the top level
// of the directory's B-tree, which shares its references with the
// directory. It can be used in combination with
// AppendCreatedDirectoryToParent() to construct an
// inlinedtree.Candidate.
func (cd *CreatedDirectory[TDirectory]) NewInlineCandidateMarshaler() model_core.PatchedMessage[encoding.BinaryMarshaler, TDirectory] {
	return cd.entries.ToMarshaler(model_format.MessageListMarshaler[directoryEntry]{})
}

// AddCreatedDirectoryEntries moves the top level of a directory's
// B-tree into a message under construction. The entries are added by
// calling the methods of the builder that add elements to a field of
// type repeated DirectoryEntry. Ownership of the references is
// transferred to the provided ReferenceMessagePatcher.
func AddCreatedDirectoryEntries[TDirectory model_core.ReferenceMetadata, TBuilder any](
	cd *CreatedDirectory[TDirectory],
	patcher *model_core.ReferenceMessagePatcher[TDirectory],
	addEntry func(protorecord.Built[model_filesystem_pb.DirectoryEntryView]) TBuilder,
) {
	entries := cd.entries.Move()
	addDirectoryEntries(entries.Message, addEntry)
	patcher.Merge(entries.Patcher)
}

func addDirectoryEntries[TBuilder any](
	entries []directoryEntry,
	addEntry func(protorecord.Built[model_filesystem_pb.DirectoryEntryView]) TBuilder,
) {
	for _, entry := range entries {
		addEntry(entry.Built)
	}
}

// AppendCreatedDirectoryToParent can be used as the body of an
// inlinedtree.ParentAppender to either inline the top level of a
// directory's B-tree into a message under construction, or to emit a
// single parent entry that refers to an object containing it. The
// object is expected to contain the data returned by
// NewInlineCandidateMarshaler().
//
// If the entries are inlined, their references are managed by the
// patcher of the message returned by NewInlineCandidateMarshaler().
// Otherwise, references of the parent entry are added to the provided
// ReferenceMessagePatcher.
func AppendCreatedDirectoryToParent[TDirectory model_core.ReferenceMetadata, TBuilder any](
	ctx context.Context,
	capturer model_core.CreatedObjectCapturer[TDirectory],
	cd *CreatedDirectory[TDirectory],
	externalObject *model_core.Decodable[model_core.CreatedObject[TDirectory]],
	patcher *model_core.ReferenceMessagePatcher[TDirectory],
	addEntry func(protorecord.Built[model_filesystem_pb.DirectoryEntryView]) TBuilder,
) error {
	if externalObject == nil || len(cd.entries.Message) == 0 {
		addDirectoryEntries(cd.entries.Message, addEntry)
		return nil
	}
	parent, err := newDirectoryEntryBuilderParentNodeComputer(ctx, capturer)(*externalObject, cd.entries.Message)
	if err != nil {
		return err
	}
	patcher.Merge(parent.Patcher)
	addDirectoryEntries([]directoryEntry{parent.Message}, addEntry)
	return nil
}

// ToDirectoryReference constructs the reference to a created directory.
func (cd *CreatedDirectory[TDirectory]) ToDirectoryReference(reference *model_core_pb.DecodableReferenceBuilder) *model_filesystem_pb.DirectoryReferenceBuilder {
	return setMaximumSymlinkEscapementLevels(
		(&model_filesystem_pb.DirectoryReferenceBuilder{}).
			SetReference(reference.Build()).
			SetDirectoriesCount(cd.DirectoriesCount),
		(*model_filesystem_pb.DirectoryReferenceBuilder).SetMaximumSymlinkEscapementLevels,
		cd.MaximumSymlinkEscapementLevels,
	)
}

// CaptureDirectoryReference stores the directory and builds a reference to it.
func (cd *CreatedDirectory[TDirectory]) CaptureDirectoryReference(
	ctx context.Context,
	parameters *DirectoryCreationParameters,
	capturer model_core.CreatedObjectCapturer[TDirectory],
) (model_core.PatchedMessage[*model_filesystem_pb.DirectoryReferenceBuilder, TDirectory], error) {
	if cd.IsEmpty() {
		cd.Discard()
		return model_core.NewSimplePatchedMessage[TDirectory](cd.ToDirectoryReference(nil)), nil
	}
	createdObject, err := model_core.MarshalAndEncodeDeterministic(
		cd.ToMarshaler(),
		parameters.referenceFormat,
		parameters.GetEncoder(),
	)
	if err != nil {
		return model_core.PatchedMessage[*model_filesystem_pb.DirectoryReferenceBuilder, TDirectory]{}, err
	}
	return model_core.BuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TDirectory]) (*model_filesystem_pb.DirectoryReferenceBuilder, error) {
		capturedObject, err := createdObject.Value.Capture(ctx, capturer)
		if err != nil {
			return nil, err
		}
		return cd.ToDirectoryReference(patcher.AddDecodableReference(model_core.CopyDecodable(createdObject, capturedObject))), nil
	})
}

// CreateDirectoryMerkleTree creates a Merkle tree that corresponds to
// the contents of a given directory. Upon success, the top level of the
// B-tree of the root directory is returned.
//
// Computation of the Merkle trees of the individual files can be done
// in parallel. These processes may terminate asynchronously, meaning
// that group.Wait() needs to be called to ensure that the capturer is
// invoked for all objects, and the output message is set.
func CreateDirectoryMerkleTree[TDirectory, TFile model_core.ReferenceMetadata](
	ctx context.Context,
	concurrency *semaphore.Weighted,
	group *errgroup.Group,
	directoryParameters *DirectoryCreationParameters,
	directory CapturableDirectory[TDirectory, TFile],
	capturer DirectoryMerkleTreeCapturer[TDirectory, TFile],
	out *CreatedDirectory[TDirectory],
) error {
	b := directoryMerkleTreeBuilder[TDirectory, TFile]{
		context:     ctx,
		concurrency: concurrency,
		group:       group,
		parameters:  directoryParameters,
		capturer:    capturer,
	}

	var parent unfinalizedDirectory[TDirectory, TFile]
	parent.unfinalizedCount.Store(2)
	return b.walkDirectory(directory, nil, &parent, out)
}
