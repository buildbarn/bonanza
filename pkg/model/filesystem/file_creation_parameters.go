package filesystem

import (
	"bufio"
	"io"

	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/go-cdc"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// FileCreationParameters contains parameters such as encoders, and
// minimum object sizes that need to be considered when creating
// Merkle trees of files.
type FileCreationParameters struct {
	*FileAccessParameters
	referenceFormat            object.ReferenceFormat
	contentDefinedChunker      cdc.ContentDefinedChunker
	fileContentsListParameters chunking.Parameters
}

// NewFileCreationParameters validates the file creation parameters
// and converts them to their native representation.
func NewFileCreationParameters(m model_filesystem_pb.FileCreationParametersView, referenceFormat object.ReferenceFormat, binaryEncoderFactory model_encoding.BinaryEncoderFactory) (*FileCreationParameters, error) {
	if !m.IsSet() {
		return nil, status.Error(codes.InvalidArgument, "No file creation parameters provided")
	}

	accessParameters, err := NewFileAccessParameters(m.GetAccess(), referenceFormat, binaryEncoderFactory)
	if err != nil {
		return nil, err
	}

	chunkParameters, err := chunking.NewParametersFromView(m.GetChunkParameters(), referenceFormat)
	if err != nil {
		return nil, util.StatusWrap(err, "Invalid chunk parameters")
	}
	fileContentsListParameters, err := chunking.NewParametersFromView(m.GetFileContentsListParameters(), referenceFormat)
	if err != nil {
		return nil, util.StatusWrap(err, "Invalid file contents list parameters")
	}

	return &FileCreationParameters{
		FileAccessParameters: accessParameters,
		referenceFormat:      referenceFormat,
		contentDefinedChunker: cdc.NewRepMaxContentDefinedChunker(
			cdc.NewSeededGearTable(m.GetChunkGearTableSeed()),
			chunkParameters.GetMinimumSizeBytes(),
			chunkParameters.GetHorizonSizeBytes(),
		),
		fileContentsListParameters: fileContentsListParameters,
	}, nil
}

// NewChunkingReader creates a buffered reader that can be provided to
// CreateFileMerkleTree(). Its buffer is large enough to perform
// chunking. As this buffer may be large, callers that create Merkle
// trees of many files sequentially should reuse the buffered reader by
// calling Reset() on it.
func (p *FileCreationParameters) NewChunkingReader(r io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(
		r,
		max(
			p.referenceFormat.GetMaximumObjectSizeBytes(),
			p.contentDefinedChunker.GetMaximumPeekSizeBytes(),
		),
	)
}

// EncodeChunk encodes the data of a small file, or a region of a large
// file into an object that can be written to storage. The object
// contains a google.protobuf.BytesValue holding the data.
func (p *FileCreationParameters) EncodeChunk(data []byte) (model_core.Decodable[*object.Contents], error) {
	// Callers like CreateFileMerkleTree() reuse the buffer
	// containing the data, while encoders take ownership of the
	// buffer provided to them, and the resulting object may outlive
	// this call. Copy the data into a buffer that has enough
	// capacity to encode it in place.
	chunk := (&wellknown.BytesValueBuilder{}).SetValue(data)
	chunkSizeBytes, _ := chunk.ComputeSize()
	buf := make([]byte, 0, max(int(chunkSizeBytes), p.chunkEncoder.GetEncodingCapacityBytes(int(chunkSizeBytes))))
	encodedChunk, decodingParameters, err := p.chunkEncoder.EncodeBinary(chunk.AppendTo(buf), 0)
	if err != nil {
		return model_core.Decodable[*object.Contents]{}, err
	}
	contents, err := p.referenceFormat.NewContents(nil, encodedChunk)
	if err != nil {
		return model_core.Decodable[*object.Contents]{}, err
	}
	return model_core.NewDecodable(contents, decodingParameters)
}
