package filesystem_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestDirectoryClusterObjectParser(t *testing.T) {
	objectParser := model_filesystem.NewDirectoryClusterObjectParser[object.LocalReference]()

	t.Run("InvalidMessage", func(t *testing.T) {
		_, err := objectParser.ParseObject(
			model_core.NewSimpleMessage[object.LocalReference](
				[]byte("Not a valid Protobuf message"),
			),
			nil,
		)
		require.Error(t, err)
	})

	t.Run("NestedDirectories", func(t *testing.T) {
		// Directory "a" is stored inline and contains directory
		// "b", while the entries of directory "c" are stored
		// in another object.
		entries := []*model_filesystem_pb.DirectoryEntryBuilder{
			directoryContentsEntry(
				directoryContentsEntry(),
				directoryNodeEntry("b", 0),
			),
			directoryContentsEntry((&model_filesystem_pb.DirectoryEntryBuilder{}).
				SetParent((&model_filesystem_pb.DirectoryEntry_ParentBuilder{}).
					SetReference((&model_core_pb.DecodableReferenceBuilder{}).
						SetReference(new(model_core_pb.Reference(0))).Build()).
					SetSummary((&model_filesystem_pb.DirectorySummaryBuilder{}).
						SetFirstName("x").
						SetLeafNodesCount(100).Build()).Build())),
			directoryNodeEntry("a", 1),
			directoryNodeEntry("c", 0),
		}
		data := util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message]((&list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}).SetElements(protorecord.BuildAll[model_filesystem_pb.DirectoryEntryView](entries)))))

		// Directory "c" refers to the object holding its
		// entries.
		cluster, err := objectParser.ParseObject(
			model_core.NewMessage(data, object.OutgoingReferences[object.LocalReference](object.OutgoingReferencesList[object.LocalReference]{
				object.MustNewSHA256V1LocalReference("31233528b0ccc08d56724b2f132154967a89c4fb79de65fc65e3eeb42d9f89e4", 100, 0, 0, 0),
			})),
			nil,
		)
		require.NoError(t, err)

		// Directories should be stored in topological order,
		// with the root directory corresponding to the object
		// in its entirety.
		directories := cluster.Message.Directories
		require.Len(t, directories, 4)
		require.Equal(t, []int{1, 3, -1, -1}, directories[0].ChildDirectoryIndices)
		require.Equal(t, []int{2, -1}, directories[1].ChildDirectoryIndices)
		require.Empty(t, directories[2].ChildDirectoryIndices)
		require.Equal(t, []int{-1}, directories[3].ChildDirectoryIndices)
	})
}
