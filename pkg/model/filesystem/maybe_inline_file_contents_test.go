package filesystem_test

import (
	"context"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"golang.org/x/sync/semaphore"

	"go.uber.org/mock/gomock"
)

func TestMaybeInlineFileContents(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	fileCreationParameters, err := model_filesystem.NewFileCreationParameters(
		protorecord.ToView(
			(&model_filesystem_pb.FileCreationParametersBuilder{}).
				SetAccess((&model_filesystem_pb.FileAccessParametersBuilder{}).Build()).
				SetChunkParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1<<16).
					SetHorizonSizeBytes(1<<19).Build()).
				SetFileContentsListParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1<<12).
					SetHorizonSizeBytes(8<<12).Build()).
				Build(),
		),
		util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
		model_encoding.NewBinaryEncoderFactory(true),
	)
	require.NoError(t, err)

	fileContentsListReader := NewMockFileContentsListReaderForTesting(ctrl)
	chunkReader := NewMockFileChunkReaderForTesting(ctrl)
	fileReader := model_filesystem.NewFileReader(
		fileContentsListReader,
		chunkReader,
		semaphore.NewWeighted(1),
	)

	t.Run("Empty", func(t *testing.T) {
		// Empty data should be represented by leaving the
		// oneof unset.
		capturer := NewMockFileMerkleTreeCapturerForTesting(ctrl)
		builder, err := model_filesystem.CreateMaybeInlineFileContents(ctx, fileCreationParameters, nil, 10, capturer)
		require.NoError(t, err)
		protorecordtest.RequireEqualBuilders(t, &model_filesystem_pb.MaybeInlineFileContentsBuilder{}, builder.Message)
		require.Equal(t, uint64(0), model_filesystem.GetMaybeInlineFileContentsSizeBytes(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message)))

		references, _ := builder.Patcher.SortAndSetReferences()
		m := model_core.NewMessage(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message), references)
		data, err := fileReader.MaybeInlineFileContentsReadAll(ctx, m, 100)
		require.NoError(t, err)
		require.Empty(t, data)
	})

	t.Run("Inline", func(t *testing.T) {
		// Data that does not exceed the limit should be stored
		// inline, without creating any objects.
		capturer := NewMockFileMerkleTreeCapturerForTesting(ctrl)
		builder, err := model_filesystem.CreateMaybeInlineFileContents(ctx, fileCreationParameters, []byte("Hello"), 5, capturer)
		require.NoError(t, err)
		protorecordtest.RequireEqualBuilders(t, (&model_filesystem_pb.MaybeInlineFileContentsBuilder{}).
			SetContentsInline([]byte("Hello")), builder.Message)
		require.Equal(t, uint64(5), model_filesystem.GetMaybeInlineFileContentsSizeBytes(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message)))

		references, _ := builder.Patcher.SortAndSetReferences()
		m := model_core.NewMessage(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message), references)
		data, err := fileReader.MaybeInlineFileContentsReadAll(ctx, m, 100)
		require.NoError(t, err)
		require.Equal(t, []byte("Hello"), data)

		_, err = fileReader.MaybeInlineFileContentsReadAll(ctx, m, 4)
		require.ErrorContains(t, err, "exceeds the permitted maximum")

		p := make([]byte, 3)
		n, err := fileReader.MaybeInlineFileContentsReadAt(ctx, m, p, 1)
		require.NoError(t, err)
		require.Equal(t, 3, n)
		require.Equal(t, []byte("ell"), p)

		_, err = fileReader.MaybeInlineFileContentsReadAt(ctx, m, p, 3)
		require.ErrorContains(t, err, "Read exceeds size of data")
	})

	t.Run("External", func(t *testing.T) {
		// Data that exceeds the limit should be stored in the
		// same way as file contents.
		capturer := NewMockFileMerkleTreeCapturerForTesting(ctrl)
		metadata1 := NewMockReferenceMetadata(ctrl)
		chunkReference := object.MustNewSHA256V1LocalReference("185f8db32271fe25f561a6fc938b2e264306ec304eda518007d1764826381969", 5, 0, 0, 0)
		capturer.EXPECT().CaptureChunk(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, contents *object.Contents) (model_core.ReferenceMetadata, error) {
				require.Equal(t, chunkReference, contents.GetLocalReference())
				return metadata1, nil
			})

		builder, err := model_filesystem.CreateMaybeInlineFileContents(ctx, fileCreationParameters, []byte("Hello"), 4, capturer)
		require.NoError(t, err)
		references, metadata := builder.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqualBuilders(t, (&model_filesystem_pb.MaybeInlineFileContentsBuilder{}).
			SetContentsExternal((&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference((&model_core_pb.ReferenceBuilder{}).
					SetIndex(0).Build()).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(5).SetUtf8Stat(1).Build()).Build()).Build()), builder.Message)
		require.Equal(t, object.OutgoingReferencesList[object.LocalReference]{chunkReference}, references)
		require.Equal(t, []model_core.ReferenceMetadata{metadata1}, metadata)
		require.Equal(t, uint64(5), model_filesystem.GetMaybeInlineFileContentsSizeBytes(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message)))

		m := model_core.NewMessage(model_core.MustBuildView[model_filesystem_pb.MaybeInlineFileContentsView](builder.Message), references)
		decodableChunkReference := util.Must(model_core.NewDecodable(chunkReference, []byte(nil)))
		chunkReader.EXPECT().ReadObject(gomock.Any(), decodableChunkReference).Return([]byte("Hello"), nil).Times(2)

		data, err := fileReader.MaybeInlineFileContentsReadAll(ctx, m, 100)
		require.NoError(t, err)
		require.Equal(t, []byte("Hello"), data)

		p := make([]byte, 3)
		n, err := fileReader.MaybeInlineFileContentsReadAt(ctx, m, p, 2)
		require.NoError(t, err)
		require.Equal(t, 3, n)
		require.Equal(t, []byte("llo"), p)

		_, err = fileReader.MaybeInlineFileContentsReadAt(ctx, m, p, 3)
		require.ErrorContains(t, err, "Read exceeds size of data")
	})
}
