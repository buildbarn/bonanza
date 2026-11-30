package filesystem_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestNewFileContentsEntryFromView(t *testing.T) {
	outgoingReferences := object.OutgoingReferencesList[object.LocalReference]{
		object.MustNewSHA256V1LocalReference("1111111111111111111111111111111111111111111111111111111111111111", 100, 0, 0, 0),
		object.MustNewSHA256V1LocalReference("2222222222222222222222222222222222222222222222222222222222222222", 200, 1, 1, 0),
	}
	decodableReference := func(index uint32) *model_core_pb.DecodableReferenceBuilder {
		return (&model_core_pb.DecodableReferenceBuilder{}).
			SetReference((&model_core_pb.ReferenceBuilder{}).SetIndex(index).Build()).
			SetDecodingParameters([]byte("params"))
	}
	newEntry := func(fileContents *model_filesystem_pb.FileContentsBuilder) (model_filesystem.FileContentsEntry[object.LocalReference], error) {
		var view model_filesystem_pb.FileContentsView
		if fileContents != nil {
			view = model_core.MustBuildView[model_filesystem_pb.FileContentsView](fileContents)
		}
		return model_filesystem.NewFileContentsEntry(model_core.NewMessage(view, outgoingReferences))
	}

	t.Run("Empty", func(t *testing.T) {
		// Files that are empty are not backed by any object.
		entry, err := newEntry(nil)
		require.NoError(t, err)
		require.Equal(t, uint64(0), entry.GetEndBytes())
		require.Nil(t, entry.GetReference())
	})

	t.Run("Chunk", func(t *testing.T) {
		entry, err := newEntry((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(decodableReference(0).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(100).SetUtf8Stat(3).Build()).Build()))
		require.NoError(t, err)
		require.Equal(t, uint64(100), entry.GetEndBytes())
		require.Equal(t, uint64(3), uint64(entry.GetUTF8Stat()))
		require.Equal(t, util.Must(model_core.NewDecodable(outgoingReferences[0], []byte("params"))), *entry.GetReference())
	})

	t.Run("List", func(t *testing.T) {
		entry, err := newEntry((&model_filesystem_pb.FileContentsBuilder{}).SetParent((&model_filesystem_pb.FileContents_ParentBuilder{}).SetReference(decodableReference(1).Build()).SetSummary((&model_filesystem_pb.FileSummaryBuilder{}).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(300).Build()).Build()).Build()))
		require.NoError(t, err)
		require.Equal(t, uint64(300), entry.GetEndBytes())
		require.Equal(t, util.Must(model_core.NewDecodable(outgoingReferences[1], []byte("params"))), *entry.GetReference())
	})

	t.Run("Hole", func(t *testing.T) {
		entry, err := newEntry((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetHole((&wellknown.EmptyBuilder{}).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(1000).Build()).Build()))
		require.NoError(t, err)
		require.Equal(t, uint64(1000), entry.GetEndBytes())
		require.Nil(t, entry.GetReference())
	})

	t.Run("Invalid", func(t *testing.T) {
		for name, fileContents := range map[string]*model_filesystem_pb.FileContentsBuilder{
			"NoData":            {},
			"NoLevel":           (&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(100).Build()).Build()),
			"ChunkWithHeight":   (&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference(decodableReference(1).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(100).Build()).Build()),
			"ListWithoutHeight": (&model_filesystem_pb.FileContentsBuilder{}).SetParent((&model_filesystem_pb.FileContents_ParentBuilder{}).SetReference(decodableReference(0).Build()).SetSummary((&model_filesystem_pb.FileSummaryBuilder{}).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(300).Build()).Build()).Build()),
		} {
			t.Run(name, func(t *testing.T) {
				_, err := newEntry(fileContents)
				require.Equal(t, codes.InvalidArgument, status.Code(err), err)
			})
		}
	})
}
