package filesystem_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
)

// symlinkEntry creates a DirectoryEntry for a symbolic link.
func symlinkEntry(name, target string) *model_filesystem_pb.DirectoryEntryBuilder {
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).
		SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
			SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
				SetName(name).
				SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).
					SetTarget(target).Build()).Build()).Build())
}

// directoryNodeEntry creates a DirectoryEntry for a subdirectory node.
func directoryNodeEntry(name string, directoriesCount uint32) *model_filesystem_pb.DirectoryEntryBuilder {
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).
		SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
			SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
				SetName(name).
				SetDirectory((&model_filesystem_pb.DirectoryPropertiesBuilder{}).
					SetDirectoriesCount(directoriesCount).Build()).Build()).Build())
}

// directoryContentsEntry creates a DirectoryEntry containing the
// contents of a subdirectory.
func directoryContentsEntry(entries ...*model_filesystem_pb.DirectoryEntryBuilder) *model_filesystem_pb.DirectoryEntryBuilder {
	contents := &list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}
	contents.SetElements(protorecord.BuildAll(entries))
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).
		SetLeaf((&model_filesystem_pb.DirectoryLeafBuilder{}).
			SetDirectoryContents(contents.Build()).Build())
}

// newCreatedDirectory creates a CreatedDirectory from the top level of
// a directory's B-tree.
func newCreatedDirectory(t *testing.T, entries []*model_filesystem_pb.DirectoryEntryBuilder) (*model_filesystem.CreatedDirectory[dag.ObjectContentsWalker], error) {
	// Provide placeholder outgoing references for all references
	// contained in the entries, so that they can be resolved.
	view := model_core.MustBuildRepeatedMessage[model_filesystem_pb.DirectoryEntryView](entries...)
	var outgoingReferences object.OutgoingReferencesList[object.LocalReference]
	for _, slot := range view.AppendLinkSlots(nil, 0) {
		for uint32(len(outgoingReferences)) <= slot.Index {
			outgoingReferences = append(outgoingReferences, object.MustNewSHA256V1LocalReference("31233528b0ccc08d56724b2f132154967a89c4fb79de65fc65e3eeb42d9f89e4", 100, 0, 0, 0))
		}
	}
	return model_filesystem.NewCreatedDirectoryFromView(
		model_core.NewMessage(view, object.OutgoingReferences[object.LocalReference](outgoingReferences)),
		model_core.ExistingObjectCapturerFunc[object.LocalReference, dag.ObjectContentsWalker](
			func(object.LocalReference) dag.ObjectContentsWalker {
				return dag.ExistingObjectContentsWalker
			},
		),
	)
}

func TestNewCreatedDirectory(t *testing.T) {
	t.Run("Empty", func(t *testing.T) {
		cd, err := newCreatedDirectory(
			t,
			nil,
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(0),
			cd.MaximumSymlinkEscapementLevels,
		)
	})

	t.Run("RootSymlinkNotEscaping", func(t *testing.T) {
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{
				symlinkEntry("hello", "target"),
			},
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(0),
			cd.MaximumSymlinkEscapementLevels,
		)
	})

	t.Run("RootSymlinkEscapingSingleLevel", func(t *testing.T) {
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{
				symlinkEntry("hello", "../target"),
			},
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(1),
			cd.MaximumSymlinkEscapementLevels,
		)
	})

	t.Run("RootSymlinkAbsolute", func(t *testing.T) {
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{
				symlinkEntry("hello", "/target"),
			},
		)
		require.NoError(t, err)
		require.Nil(t, cd.MaximumSymlinkEscapementLevels)
	})

	t.Run("ParentEscapingMultipleLevels", func(t *testing.T) {
		// Parent nodes in the directory's own B-tree are
		// relative to the directory itself.
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{(&model_filesystem_pb.DirectoryEntryBuilder{}).
				SetParent((&model_filesystem_pb.DirectoryEntry_ParentBuilder{}).
					SetReference((&model_core_pb.DecodableReferenceBuilder{}).
						SetReference((&model_core_pb.ReferenceBuilder{}).
							SetIndex(0).Build()).Build()).
					SetSummary((&model_filesystem_pb.DirectorySummaryBuilder{}).
						SetFirstName("hello").
						SetDirectoryNodesCount(1).
						SetDirectoryContentsCount(1).
						SetMaximumSymlinkEscapementLevels(3).Build()).Build())},
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(3),
			cd.MaximumSymlinkEscapementLevels,
		)
	})

	t.Run("CollapsedChildEscapingMultipleLevels", func(t *testing.T) {
		// Parent nodes of a collapsed subdirectory are relative
		// to the subdirectory, meaning they need to be
		// decremented by one.
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{
				directoryContentsEntry((&model_filesystem_pb.DirectoryEntryBuilder{}).
					SetParent((&model_filesystem_pb.DirectoryEntry_ParentBuilder{}).
						SetReference((&model_core_pb.DecodableReferenceBuilder{}).
							SetReference((&model_core_pb.ReferenceBuilder{}).
								SetIndex(0).Build()).Build()).
						SetSummary((&model_filesystem_pb.DirectorySummaryBuilder{}).
							SetFirstName("a").
							SetLeafNodesCount(100).
							SetMaximumSymlinkEscapementLevels(3).Build()).Build())),
				directoryNodeEntry("hello", 0),
			},
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(2),
			cd.MaximumSymlinkEscapementLevels,
		)
	})

	t.Run("InlineChildEscapingMultipleLevels", func(t *testing.T) {
		cd, err := newCreatedDirectory(
			t,
			[]*model_filesystem_pb.DirectoryEntryBuilder{
				directoryContentsEntry(
					symlinkEntry("hello", "../../../target"),
				),
				directoryNodeEntry("hello", 0),
			},
		)
		require.NoError(t, err)
		require.Equal(
			t,
			proto.Uint32(2),
			cd.MaximumSymlinkEscapementLevels,
		)
	})
}
