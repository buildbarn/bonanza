package filesystem_test

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
	"google.golang.org/protobuf/proto"
)

// inMemoryCapturableDirectory is a simple implementation of
// CapturableDirectory that is backed by maps. It only supports
// directories and symbolic links.
type inMemoryCapturableDirectory struct {
	directories map[string]*inMemoryCapturableDirectory
	symlinks    map[string]string
}

func (inMemoryCapturableDirectory) Close() error {
	return nil
}

func (d *inMemoryCapturableDirectory) ReadDir() ([]filesystem.FileInfo, error) {
	var infos filesystem.FileInfoList
	for name := range d.directories {
		infos = append(infos, filesystem.NewFileInfo(path.MustNewComponent(name), filesystem.FileTypeDirectory, false))
	}
	for name := range d.symlinks {
		infos = append(infos, filesystem.NewFileInfo(path.MustNewComponent(name), filesystem.FileTypeSymlink, false))
	}
	sort.Sort(infos)
	return infos, nil
}

func (d *inMemoryCapturableDirectory) Readlink(name path.Component) (path.Parser, error) {
	return path.UNIXFormat.NewParser(d.symlinks[name.String()]), nil
}

func (d *inMemoryCapturableDirectory) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[model_core.CreatedObjectTree], model_filesystem.CapturableDirectory[model_core.CreatedObjectTree, model_core.NoopReferenceMetadata], error) {
	return nil, d.directories[name.String()], nil
}

func (inMemoryCapturableDirectory) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[model_core.NoopReferenceMetadata], error) {
	panic("directory does not contain any files")
}

// noFilesCapturedDirectory is an implementation of CapturedDirectory
// for directory hierarchies that don't contain any files. It is used to
// test NewCapturedDirectoryWalker().
type noFilesCapturedDirectory struct{}

func (noFilesCapturedDirectory) Close() error {
	return nil
}

func (noFilesCapturedDirectory) EnterCapturedDirectory(name path.Component) (model_filesystem.CapturedDirectory, error) {
	panic("directory does not contain any files")
}

func (noFilesCapturedDirectory) OpenRead(name path.Component) (filesystem.FileReader, error) {
	panic("directory does not contain any files")
}

// createdObjectReader is an ObjectReader that reads objects directly
// from a CreatedObjectTree.
type createdObjectReader struct{}

func (createdObjectReader) ReadObject(ctx context.Context, reference model_core.CreatedObjectTree) (model_core.Message[[]byte, model_core.CreatedObjectTree], error) {
	return model_core.NewMessage(reference.GetPayload(), object.OutgoingReferencesList[model_core.CreatedObjectTree](reference.Metadata)), nil
}

// localObjectReader is an ObjectReader that reads objects from a map,
// keyed by local reference.
type localObjectReader map[object.LocalReference]*object.Contents

func (r localObjectReader) add(tree model_core.CreatedObjectTree) {
	r[tree.GetLocalReference()] = tree.Contents
	for _, child := range tree.Metadata {
		r.add(child)
	}
}

func (r localObjectReader) ReadObject(ctx context.Context, reference object.LocalReference) (model_core.Message[[]byte, object.LocalReference], error) {
	contents, ok := r[reference]
	if !ok {
		return model_core.Message[[]byte, object.LocalReference]{}, fmt.Errorf("object %s not found", reference)
	}
	return model_core.NewMessage(contents.GetPayload(), object.OutgoingReferences[object.LocalReference](contents)), nil
}

func TestCreateDirectoryMerkleTreeLargeDirectory(t *testing.T) {
	ctx := context.Background()

	// Create a directory containing many subdirectories, so that
	// its B-tree needs to be split across multiple objects. Some of
	// the subdirectories are interleaved with symbolic links. One
	// of the subdirectories contains a nested directory and a
	// symbolic link that escapes the root directory.
	const childrenCount = 1000
	const specialIndex = 567
	root := &inMemoryCapturableDirectory{
		directories: map[string]*inMemoryCapturableDirectory{},
		symlinks:    map[string]string{},
	}
	var expectedNodeNames []string
	for i := 0; i < childrenCount; i++ {
		name := fmt.Sprintf("dir%04d", i)
		root.directories[name] = &inMemoryCapturableDirectory{}
		expectedNodeNames = append(expectedNodeNames, name)
		if i%50 == 0 {
			linkName := fmt.Sprintf("dir%04d.lnk", i)
			root.symlinks[linkName] = name
			expectedNodeNames = append(expectedNodeNames, linkName)
		}
	}
	specialName := fmt.Sprintf("dir%04d", specialIndex)
	root.directories[specialName] = &inMemoryCapturableDirectory{
		directories: map[string]*inMemoryCapturableDirectory{
			"nested": {},
		},
		symlinks: map[string]string{
			"link": "../../../target",
		},
	}

	directoryParameters, err := model_filesystem.NewDirectoryCreationParameters(
		protorecord.ToView(
			(&model_filesystem_pb.DirectoryCreationParametersBuilder{}).
				SetAccess((&model_filesystem_pb.DirectoryAccessParametersBuilder{}).Build()).
				SetDirectoriesParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1024).
					SetHorizonSizeBytes(8*1024).Build()).
				Build(),
		),
		object.SHA256V1ReferenceFormat,
		model_encoding.NewBinaryEncoderFactory(true),
	)
	require.NoError(t, err)

	group, groupCtx := errgroup.WithContext(ctx)
	var createdRootDirectory model_filesystem.CreatedDirectory[model_core.CreatedObjectTree]
	group.Go(func() error {
		return model_filesystem.CreateDirectoryMerkleTree(
			groupCtx,
			semaphore.NewWeighted(1),
			group,
			directoryParameters,
			model_filesystem.CapturableDirectory[model_core.CreatedObjectTree, model_core.NoopReferenceMetadata](root),
			model_filesystem.FileDiscardingDirectoryMerkleTreeCapturer,
			&createdRootDirectory,
		)
	})
	require.NoError(t, group.Wait())

	// The symbolic link escapes its parent directory by three
	// levels, meaning it escapes the root directory by two.
	require.Equal(t, proto.Uint32(2), createdRootDirectory.MaximumSymlinkEscapementLevels)

	// Store the top level of the B-tree in an object, so that the
	// directory can be accessed through a DirectoryReference.
	rootObject, err := model_core.MarshalAndEncodeDeterministic(
		createdRootDirectory.NewInlineCandidateMarshaler(),
		object.SHA256V1ReferenceFormat,
		directoryParameters.GetEncoder(),
	)
	require.NoError(t, err)
	rootTree := model_core.CreatedObjectTree(rootObject.Value)

	// Access the directory through views, which is how directories
	// that are read from storage are accessed.
	rootData, err := directoryParameters.GetEncoder().DecodeBinary(rootObject.Value.Contents.GetPayload(), rootObject.GetDecodingParameters())
	require.NoError(t, err)
	rootDirectoryView := model_core.NewMessage(
		directoryEntriesFromData(t, rootData),
		object.OutgoingReferencesList[model_core.CreatedObjectTree](rootObject.Value.Metadata),
	)

	// The directory does not fit in a single object, so at least
	// part of it must be stored in separate objects. The counts
	// stored in the parent nodes must add up.
	sawParent := false
	for entry := range rootDirectoryView.Message.Values() {
		if entry.GetParent().IsSet() {
			sawParent = true
		}
	}
	require.True(t, sawParent)
	directoriesCount, err := model_filesystem.GetDirectoryDirectoriesCount(rootDirectoryView.Message)
	require.NoError(t, err)
	require.Equal(t, uint32(childrenCount), directoriesCount)

	// The maximum symlink escapement levels should be derivable
	// from the root directory, without loading any objects.
	maximumSymlinkEscapementLevels, err := model_filesystem.GetDirectoryMaximumSymlinkEscapementLevels(rootDirectoryView.Message)
	require.NoError(t, err)
	require.Equal(t, proto.Uint32(2), maximumSymlinkEscapementLevels)

	entriesReader := model_parser.LookupParsedObjectReader(
		model_parser.NewParsedObjectPoolIngester[model_core.CreatedObjectTree](
			/* pool = */ nil,
			createdObjectReader{},
		),
		model_parser.NewProtoObjectParser[model_core.CreatedObjectTree, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]](),
	)

	t.Run("AllNodes", func(t *testing.T) {
		var errIter error
		var names []string
		for node := range model_filesystem.DirectoryAllNodes(ctx, entriesReader, rootDirectoryView, &errIter) {
			names = append(names, node.Message.GetName())
		}
		require.NoError(t, errIter)
		require.Equal(t, expectedNodeNames, names)
	})

	t.Run("AllChildren", func(t *testing.T) {
		var errIter error
		i := 0
		for node, child := range model_filesystem.DirectoryAllChildren(ctx, entriesReader, rootDirectoryView, &errIter) {
			require.Equal(t, fmt.Sprintf("dir%04d", i), node.Message.GetName())
			childDirectoriesCount, err := model_filesystem.GetDirectoryDirectoriesCount(child.Message)
			require.NoError(t, err)
			require.Equal(t, node.Message.GetDirectory().GetDirectoriesCount(), childDirectoriesCount)
			i++
		}
		require.NoError(t, errIter)
		require.Equal(t, childrenCount, i)
	})

	t.Run("LookupChild", func(t *testing.T) {
		for _, index := range []int{0, 1, specialIndex, childrenCount - 1} {
			child, err := model_filesystem.DirectoryLookupChild(
				ctx,
				entriesReader,
				rootDirectoryView,
				path.MustNewComponent(fmt.Sprintf("dir%04d", index)),
			)
			require.NoError(t, err)
			require.True(t, child.IsSet())

			var errIter error
			var nodes []model_filesystem_pb.DirectoryLeaf_NodeView
			for node := range model_filesystem.DirectoryAllNodes(ctx, entriesReader, child, &errIter) {
				nodes = append(nodes, node.Message)
			}
			require.NoError(t, errIter)
			if index == specialIndex {
				require.Len(t, nodes, 2)
				protorecordtest.RequireEqualView(t, (&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
					SetName("link").
					SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).
						SetTarget("../../../target").Build()), nodes[0])
				require.Equal(t, "nested", nodes[1].GetName())
			} else {
				require.Empty(t, nodes)
			}
		}
	})

	t.Run("LookupNode", func(t *testing.T) {
		node, _, err := model_filesystem.DirectoryLookupNode(ctx, entriesReader, rootDirectoryView, path.MustNewComponent("dir0550.lnk"))
		require.NoError(t, err)
		protorecordtest.RequireEqualView(t, (&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetName("dir0550.lnk").
			SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).
				SetTarget("dir0550").Build()), node.Message)

		node, directoryIndex, err := model_filesystem.DirectoryLookupNode(ctx, entriesReader, rootDirectoryView, path.MustNewComponent("dir0789"))
		require.NoError(t, err)
		require.Equal(t, "dir0789", node.Message.GetName())
		require.Equal(t, uint64(789), directoryIndex)

		// Names that sort before, between and after the
		// existing entries.
		for _, name := range []string{"a", "dir0550.a", "dir0550.lnk2", "zzz"} {
			node, _, err := model_filesystem.DirectoryLookupNode(ctx, entriesReader, rootDirectoryView, path.MustNewComponent(name))
			require.NoError(t, err)
			require.False(t, node.IsSet(), name)
		}
	})

	t.Run("ParentNodes", func(t *testing.T) {
		// The properties stored in parent nodes must be
		// consistent with the entries stored in the objects
		// they reference.
		parentsSeen := 0
		var checkPage func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], model_core.CreatedObjectTree])
		checkPage = func(page model_core.Message[protorecord.RepeatedMessage[model_filesystem_pb.DirectoryEntryView], model_core.CreatedObjectTree]) {
			for entry := range page.Message.Values() {
				switch leaf := entry.GetLeaf(); {
				case entry.WhichLevel() == model_core_btree_pb.Node_Parent_case:
					parentsSeen++
					parent := entry.GetParent()
					child, err := model_parser.Dereference(ctx, entriesReader, model_core.Nested(page, parent.GetReference()))
					require.NoError(t, err)
					require.NotEmpty(t, child.Message)

					var leafNodes, directoryNodes, directoryContents uint32
					var firstName string
					for i, childEntry := range child.Message.GetElements().All() {
						switch childLeaf := childEntry.GetLeaf(); {
						case childEntry.WhichLevel() == model_core_btree_pb.Node_Parent_case:
							childParent := childEntry.GetParent()
							leafNodes += childParent.GetSummary().GetLeafNodesCount()
							directoryNodes += childParent.GetSummary().GetDirectoryNodesCount()
							directoryContents += childParent.GetSummary().GetDirectoryContentsCount()
							if i == 0 {
								firstName = childParent.GetSummary().GetFirstName()
							}
						case childLeaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_case:
							node := childLeaf.GetNode()
							if node.WhichKind() == model_filesystem_pb.DirectoryLeaf_Node_Directory_case {
								directoryNodes++
							} else {
								leafNodes++
							}
							if i == 0 {
								firstName = node.GetName()
							}
						case childLeaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_DirectoryContents_case:
							directoryContents++
						}
					}
					require.Equal(t, leafNodes, parent.GetSummary().GetLeafNodesCount())
					require.Equal(t, directoryNodes, parent.GetSummary().GetDirectoryNodesCount())
					require.Equal(t, directoryContents, parent.GetSummary().GetDirectoryContentsCount())
					require.Equal(t, firstName, parent.GetSummary().GetFirstName())

					escapementLevels, err := model_filesystem.GetDirectoryMaximumSymlinkEscapementLevels(child.Message.GetElements())
					require.NoError(t, err)
					if parent.GetSummary().HasMaximumSymlinkEscapementLevels() {
						require.NotNil(t, escapementLevels)
						require.Equal(t, *escapementLevels, parent.GetSummary().GetMaximumSymlinkEscapementLevels())
					} else {
						require.Nil(t, escapementLevels)
					}

					checkPage(model_core.Nested(child, child.Message.GetElements()))
				case leaf.WhichKind() == model_filesystem_pb.DirectoryLeaf_DirectoryContents_case:
					checkPage(model_core.Nested(page, leaf.GetDirectoryContents().GetElements()))
				}
			}
		}
		checkPage(rootDirectoryView)
		require.Greater(t, parentsSeen, 1)
	})

	t.Run("OutOfRange", func(t *testing.T) {
		_, err := model_filesystem.DirectoryGetChild(ctx, entriesReader, rootDirectoryView, childrenCount)
		require.Error(t, err)
	})

	t.Run("Cluster", func(t *testing.T) {
		// Access the directory in the same way as the virtual
		// file system, namely through DirectoryClusters.
		objects := localObjectReader{}
		objects.add(rootTree)
		clusterReader := model_parser.LookupParsedObjectReader(
			model_parser.NewParsedObjectPoolIngester[object.LocalReference](
				/* pool = */ nil,
				objects,
			),
			model_filesystem.NewDirectoryClusterObjectParser[object.LocalReference](),
		)
		rootReference := util.Must(model_core.NewDecodable(rootObject.Value.GetLocalReference(), rootObject.GetDecodingParameters()))
		rootCluster, err := clusterReader.ReadObject(ctx, rootReference)
		require.NoError(t, err)
		rootLocation := model_filesystem.DirectoryClusterLocation{
			Reference: rootReference,
			Cluster:   rootCluster,
		}

		// Iterate over all nodes, starting at an offset.
		const skip = 500
		var errIter error
		var names []string
		var firstDirectoryIndex uint64
		for node := range model_filesystem.AllDirectoryClusterNodes(ctx, clusterReader, &rootLocation, skip, &errIter) {
			if names == nil {
				require.Equal(t, uint64(skip), node.Ordinal)
				firstDirectoryIndex = node.DirectoryIndex
			}
			names = append(names, node.GetNode().Message.GetName())
		}
		require.NoError(t, errIter)
		require.Equal(t, expectedNodeNames[skip:], names)
		expectedFirstDirectoryIndex := uint64(0)
		for _, name := range expectedNodeNames[:skip] {
			if !strings.HasSuffix(name, ".lnk") {
				expectedFirstDirectoryIndex++
			}
		}
		require.Equal(t, expectedFirstDirectoryIndex, firstDirectoryIndex)

		// Iterate over the contents of the subdirectories,
		// starting at an offset.
		childrenSeen := 0
		for childLocation := range model_filesystem.AllDirectoryClusterChildren(ctx, clusterReader, &rootLocation, specialIndex, &errIter) {
			if childrenSeen == 0 {
				childDirectoriesCount, err := model_filesystem.GetDirectoryDirectoriesCount(childLocation.GetDirectory().Message)
				require.NoError(t, err)
				require.Equal(t, uint32(1), childDirectoriesCount)
			}
			childrenSeen++
		}
		require.NoError(t, errIter)
		require.Equal(t, childrenCount-specialIndex, childrenSeen)

		// Look up a subdirectory by name, and resolve its
		// contents.
		node, found, err := model_filesystem.LookupDirectoryClusterNode(ctx, clusterReader, &rootLocation, specialName)
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, uint64(specialIndex), node.DirectoryIndex)
		childLocation, err := model_filesystem.ResolveDirectoryClusterChild(ctx, clusterReader, &rootLocation, node.DirectoryIndex)
		require.NoError(t, err)
		linkNode, found, err := model_filesystem.LookupDirectoryClusterNode(ctx, clusterReader, &childLocation, "link")
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, "../../../target", linkNode.GetNode().Message.GetSymlink().GetTarget())
	})

	t.Run("CapturedDirectoryWalker", func(t *testing.T) {
		// Walk over all objects using the walker that is used
		// to upload directory hierarchies. This requires that
		// the names of all subdirectories can be reobtained.
		objects := localObjectReader{}
		objects.add(rootTree)
		seen := map[object.LocalReference]bool{}
		var walk func(dag.ObjectContentsWalker)
		walk = func(w dag.ObjectContentsWalker) {
			contents, children, err := w.GetContents(ctx)
			require.NoError(t, err)
			seen[contents.GetLocalReference()] = true
			for _, child := range children {
				if child != nil {
					walk(child)
				}
			}
		}
		walk(model_filesystem.NewCapturedDirectoryWalker(
			directoryParameters.DirectoryAccessParameters,
			/* fileParameters = */ nil,
			noFilesCapturedDirectory{},
			&rootTree,
			rootObject.GetDecodingParameters(),
		))
		require.Len(t, seen, len(objects))
	})
}
