package filesystem_test

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/utf8stat"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/go-cdc"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestCreateFileMerkleTree(t *testing.T) {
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

	t.Run("EmptyFile", func(t *testing.T) {
		// Empty files should be represented by leaving the
		// resulting FileContents set to nil. There shouldn't
		// be any objects that need to be written to storage.
		capturer := NewMockFileMerkleTreeCapturerForTesting(ctrl)

		rootFileContents, err := model_filesystem.CreateFileMerkleTree(
			ctx,
			fileCreationParameters,
			fileCreationParameters.NewChunkingReader(bytes.NewBuffer(nil)),
			capturer,
		)
		require.NoError(t, err)
		require.True(t, rootFileContents.IsSet())
		require.False(t, rootFileContents.Message.IsSet())
	})

	t.Run("Hello", func(t *testing.T) {
		// Small files should be represented as single objects.
		// There should be no FileContents list, as those are
		// only used to join multiple objects together.
		capturer := NewMockFileMerkleTreeCapturerForTesting(ctrl)
		metadata1 := NewMockReferenceMetadata(ctrl)
		capturer.EXPECT().CaptureChunk(gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, contents *object.Contents) (model_core.ReferenceMetadata, error) {
				require.Equal(t, object.MustNewSHA256V1LocalReference("185f8db32271fe25f561a6fc938b2e264306ec304eda518007d1764826381969", 5, 0, 0, 0), contents.GetLocalReference())
				return metadata1, nil
			})

		rootFileContents, err := model_filesystem.CreateFileMerkleTree(
			ctx,
			fileCreationParameters,
			fileCreationParameters.NewChunkingReader(bytes.NewBufferString("Hello")),
			capturer,
		)
		require.NoError(t, err)

		references, metadata := rootFileContents.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqualBuilders(t, (&model_filesystem_pb.FileContentsBuilder{}).SetLeaf((&model_filesystem_pb.FilePartBuilder{}).SetChunkReference((&model_core_pb.DecodableReferenceBuilder{}).
			SetReference(new(model_core_pb.Reference(0))).Build()).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(5).SetUtf8Stat(1).Build()).Build()), rootFileContents.Message)
		require.Equal(t, object.OutgoingReferencesList[object.LocalReference]{
			object.MustNewSHA256V1LocalReference("185f8db32271fe25f561a6fc938b2e264306ec304eda518007d1764826381969", 5, 0, 0, 0),
		}, references)
		require.Equal(t, []model_core.ReferenceMetadata{metadata1}, metadata)
	})

	t.Run("ReusedReader", func(t *testing.T) {
		// Callers may reuse a single buffered reader for
		// multiple files by calling Reset(). This should yield
		// the same results as using a new reader for every
		// file, regardless of the sizes of the files. The same
		// holds for files that are already stored in memory,
		// which can be provided through a BytesPeeker.
		rng := rand.NewChaCha8([32]byte{})
		var files [][]byte
		for _, sizeBytes := range []int{3 << 20, 5, 0, 1 << 20, 100} {
			data := make([]byte, sizeBytes)
			rng.Read(data)
			files = append(files, data)
		}

		createFileMerkleTree := func(f cdc.Peeker) (protorecord.Built[model_filesystem_pb.FileContentsView], object.OutgoingReferencesList[object.LocalReference]) {
			fileContents, err := model_filesystem.CreateFileMerkleTree(
				ctx,
				fileCreationParameters,
				f,
				model_filesystem.NewSimpleFileMerkleTreeCapturer(model_core.DiscardingCreatedObjectCapturer),
			)
			require.NoError(t, err)
			references, _ := fileContents.Patcher.SortAndSetReferences()
			return fileContents.Message, references
		}

		reusedReader := fileCreationParameters.NewChunkingReader(nil)
		for _, data := range files {
			expectedMessage, expectedReferences := createFileMerkleTree(fileCreationParameters.NewChunkingReader(bytes.NewReader(data)))
			reusedReader.Reset(bytes.NewReader(data))
			actualMessage, actualReferences := createFileMerkleTree(reusedReader)
			protorecordtest.RequireEqualBuilders(t, expectedMessage, actualMessage)
			require.Equal(t, expectedReferences, actualReferences)

			actualMessage, actualReferences = createFileMerkleTree(cdc.NewBytesPeeker(data))
			protorecordtest.RequireEqualBuilders(t, expectedMessage, actualMessage)
			require.Equal(t, expectedReferences, actualReferences)
		}
	})

	t.Run("ChaCha8_1GB", func(t *testing.T) {
		// Create a Merkle tree for a 1 GB file consisting of
		// the first 1 GB of data returned by a ChaCha8 random
		// number generator with the seed set to zero. The
		// resulting tree should have a height of two.
		rng := rand.NewChaCha8([32]byte{})
		rootFileContents, err := model_filesystem.CreateFileMerkleTree(
			ctx,
			fileCreationParameters,
			fileCreationParameters.NewChunkingReader(io.LimitReader(rng, 1<<30)),
			model_filesystem.NewSimpleFileMerkleTreeCapturer(model_core.DiscardingCreatedObjectCapturer),
		)
		require.NoError(t, err)

		references, _ := rootFileContents.Patcher.SortAndSetReferences()
		protorecordtest.RequireEqualBuilders(t, (&model_filesystem_pb.FileContentsBuilder{}).SetParent((&model_filesystem_pb.FileContents_ParentBuilder{}).SetReference((&model_core_pb.DecodableReferenceBuilder{}).
			SetReference(new(model_core_pb.Reference(0))).Build()).SetSummary((&model_filesystem_pb.FileSummaryBuilder{}).SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).SetTotalSizeBytes(1<<30).Build()).SetSparse(false).Build()).Build()), rootFileContents.Message)
		require.Equal(t, object.OutgoingReferencesList[object.LocalReference]{
			object.MustNewSHA256V1LocalReference("00ddf1baf0310a35f82eaf2e69cbbda1137396e0102e13cd0a64301f78c4a884", 6822, 2, 123, 8100),
		}, references)
	})

	t.Run("UTF8Text", func(t *testing.T) {
		// Create a Merkle tree for a large text file containing
		// multi-byte runes, so that chunk boundaries are likely
		// to split runes. The UTF-8 stat of the root should be
		// identical to that of the file as a whole.
		rng := rand.New(rand.NewPCG(1, 2))
		pieces := []string{"a", "b", " ", "\n", "é", "€", "𝄞"}
		var text bytes.Buffer
		for text.Len() < 64<<20 {
			text.WriteString(pieces[rng.IntN(len(pieces))])
		}
		text.WriteString("\n")
		expectedStat := utf8stat.Compute(text.Bytes())
		require.True(t, expectedStat.IsValidFile())
		require.True(t, expectedStat.HasTrailingNewline())

		rootFileContents, err := model_filesystem.CreateFileMerkleTree(
			ctx,
			fileCreationParameters,
			fileCreationParameters.NewChunkingReader(&text),
			model_filesystem.NewSimpleFileMerkleTreeCapturer(model_core.DiscardingCreatedObjectCapturer),
		)
		require.NoError(t, err)

		references, _ := rootFileContents.Patcher.SortAndSetReferences()
		require.Len(t, references, 1)
		require.Greater(t, references[0].GetHeight(), 1)
		require.Equal(t, uint64(expectedStat), model_filesystem.GetFileContentsStats(protorecord.ToView(rootFileContents.Message)).GetUtf8Stat())
	})
}

// bytesFileReader is a filesystem.FileReader that reads from a byte
// slice, without any holes.
type bytesFileReader struct {
	*bytes.Reader
	closed bool
}

func newBytesFileReader(data []byte) *bytesFileReader {
	return &bytesFileReader{Reader: bytes.NewReader(data)}
}

func (r *bytesFileReader) Close() error {
	r.closed = true
	return nil
}

func (r *bytesFileReader) GetNextRegionOffset(offset int64, regionType filesystem.RegionType) (int64, error) {
	if offset >= r.Size() {
		return 0, io.EOF
	}
	if regionType == filesystem.Data {
		return offset, nil
	}
	return r.Size(), nil
}

func (r *bytesFileReader) Len() (int64, error) {
	return r.Size(), nil
}

func TestCreateChunkDiscardingFileMerkleTree(t *testing.T) {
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

	rng := rand.NewChaCha8([32]byte{})
	for _, sizeBytes := range []int{5, 3 << 20} {
		// Both files consisting of a single chunk and files
		// having a contents list need to be inspected before
		// the indices of references are assigned by the caller.
		data := make([]byte, sizeBytes)
		rng.Read(data)
		f := newBytesFileReader(data)
		fileContents, err := model_filesystem.CreateChunkDiscardingFileMerkleTree(context.Background(), fileCreationParameters, f)
		require.NoError(t, err)
		require.False(t, f.closed)

		// Callers merge the patcher into that of an enclosing
		// message, causing the indices to be reassigned.
		patcher := model_core.NewReferenceMessagePatcher[dag.ObjectContentsWalker]()
		properties := (&model_filesystem_pb.FilePropertiesBuilder{}).
			SetContents(fileContents.Merge(patcher)).
			Build()
		references, walkers := patcher.SortAndSetReferences()
		require.Len(t, references, 1)
		require.Len(t, walkers, 1)
		require.Equal(t, uint64(sizeBytes), model_filesystem.GetFileContentsStats(
			protorecord.ToView(properties).GetContents(),
		).GetTotalSizeBytes())
	}
}
