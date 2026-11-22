package analysis

import (
	"context"
	"testing"

	model_core "bonanza.build/pkg/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/stretchr/testify/require"
)

func TestChangeTrackingDirectoryOverlayArchive(t *testing.T) {
	type (
		testDirectory = changeTrackingDirectory[object.LocalReference, model_core.ReferenceMetadata]
		testFile      = changeTrackingFile[object.LocalReference, model_core.ReferenceMetadata]
	)
	// Files are compared by identity, so their contents don't matter.
	contents := model_core.NewSimpleMessage[object.LocalReference](
		model_core.MustBuildView[model_filesystem_pb.FileContentsView](&model_filesystem_pb.FileContentsBuilder{}),
	)
	component := path.MustNewComponent

	// Contents of the archive, as returned by extractArchive().
	archive := &archiveDirectory[object.LocalReference]{
		directories: map[path.Component]*archiveDirectory[object.LocalReference]{
			component("lib"): {
				files: map[path.Component]archiveFile[object.LocalReference]{
					component("new.txt"): {contents: contents},
				},
			},
		},
		files: map[path.Component]archiveFile[object.LocalReference]{
			component("tool.sh"):  {contents: contents, isExecutable: true},
			component("conflict"): {contents: contents},
		},
		symlinks: map[path.Component]path.Parser{
			component("link"): path.UNIXFormat.NewParser("tool.sh"),
		},
	}

	// Existing contents of the output directory, which contains a
	// BUILD file written before extraction, and entries that
	// collide with ones in the archive.
	existingBuildFile := &testFile{contents: unmodifiedFileContents[object.LocalReference, model_core.ReferenceMetadata]{contents: contents}}
	existingLibFile := &testFile{contents: unmodifiedFileContents[object.LocalReference, model_core.ReferenceMetadata]{contents: contents}}
	output := &testDirectory{}
	output.setFileSimple(component("BUILD.bazel"), existingBuildFile)
	output.setDirectorySimple(component("conflict"), &testDirectory{})
	existingLib := &testDirectory{}
	existingLib.setFileSimple(component("old.txt"), existingLibFile)
	output.setDirectorySimple(component("lib"), existingLib)

	require.NoError(t, output.overlayDirectory(
		newChangeTrackingDirectoryFromArchive[object.LocalReference, model_core.ReferenceMetadata](archive),
		nil,
	))

	// Files not contained in the archive are preserved, while
	// directories present on both sides are merged.
	require.Same(t, existingBuildFile, output.files[component("BUILD.bazel")])
	require.Same(t, existingLibFile, output.directories[component("lib")].files[component("old.txt")])
	require.Contains(t, output.directories[component("lib")].files, component("new.txt"))

	// Entries from the archive replace existing ones of a different
	// type.
	require.NotContains(t, output.directories, component("conflict"))
	require.Contains(t, output.files, component("conflict"))
	require.True(t, output.files[component("tool.sh")].isExecutable)
	target, err := getSymlinkTargetString(output.symlinks[component("link")])
	require.NoError(t, err)
	require.Equal(t, "tool.sh", target)
}

func TestChangeTrackingDirectoryOverlayUnloaded(t *testing.T) {
	// Overlaying onto a directory whose contents have not been
	// loaded yet should preserve its existing contents, even if
	// the archive only contains subdirectories at that level.
	loadOptions := &changeTrackingDirectoryLoadOptions[model_core.CreatedObjectTree]{
		context: context.Background(),
	}
	m := newTestMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) []*model_filesystem_pb.DirectoryEntryBuilder {
		return []*model_filesystem_pb.DirectoryEntryBuilder{
			testDirectoryContentsEntry(
				(&model_filesystem_pb.DirectoryEntryBuilder{}).
					SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
						SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
							SetName("a.h").
							SetFile(newTestFileProperties(patcher, "Hello", false).Build()).Build()).Build()).Build(),
			),
			testDirectoryNodeEntry("include", 0),
		}
	})
	output := testChangeTrackingDirectory{
		unmodifiedDirectory: newUnmodifiedDirectoryFromContents(
			model_core.Nested(m, model_core.MustBuildRepeatedMessage[model_filesystem_pb.DirectoryEntryView](m.Message...)),
		),
	}

	archive := &archiveDirectory[model_core.CreatedObjectTree]{
		directories: map[path.Component]*archiveDirectory[model_core.CreatedObjectTree]{
			newTestComponent("include"): {
				files: map[path.Component]archiveFile[model_core.CreatedObjectTree]{
					newTestComponent("b.h"): {},
				},
			},
		},
	}
	require.NoError(t, output.overlayDirectory(
		newChangeTrackingDirectoryFromArchive[model_core.CreatedObjectTree, model_core.CreatedObjectTree](archive),
		loadOptions,
	))

	include := output.directories[newTestComponent("include")]
	require.NoError(t, include.maybeLoadContents(loadOptions))
	require.Contains(t, include.files, newTestComponent("a.h"))
	require.Contains(t, include.files, newTestComponent("b.h"))
}
