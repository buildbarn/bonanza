package encoding

import (
	"unique"

	"bonanza.build/pkg/compress/canonicalzstd"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type zstdCompressingBinaryEncoder struct {
	maximumDecodedSizeBytes uint32
}

func (be *zstdCompressingBinaryEncoder) DecodeBinary(in, parameters []byte) ([]byte, error) {
	if len(parameters) > 0 {
		return nil, status.Error(codes.InvalidArgument, "Unexpected decoding parameters")
	}
	return canonicalzstd.Decompress(in, be.maximumDecodedSizeBytes)
}

type zstdCompressingBinaryEncoderKey struct {
	maximumDecodedSizeBytes uint32
}

func (be *zstdCompressingBinaryEncoder) AppendUniqueDecodingKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	return append(keys, unique.Make[any](zstdCompressingBinaryEncoderKey{
		maximumDecodedSizeBytes: be.maximumDecodedSizeBytes,
	}))
}

// IsAutoDetecting returns false. Even though decompressing data that
// was not compressed is likely to fail, canonical Zstandard frames
// contain no checksum. Data that happens to be a valid frame is
// decompressed successfully.
func (zstdCompressingBinaryEncoder) IsAutoDetecting() bool {
	return false
}

func (zstdCompressingBinaryEncoder) GetDecodingParametersSizeBytes() int {
	return 0
}

// GetEncodingCapacityBytes returns the size of the data, as compressed
// data is written into a newly allocated buffer.
func (zstdCompressingBinaryEncoder) GetEncodingCapacityBytes(sizeBytes int) int {
	return sizeBytes
}

// compressWithPrefix compresses the data stored in buf[offset:] into a
// newly allocated buffer, which starts with a copy of buf[:offset].
func compressWithPrefix(buf []byte, offset int) []byte {
	if len(buf) == offset {
		return buf
	}
	c := canonicalzstd.GetCompressor()
	defer c.Release()
	compressed := c.Compress(buf[offset:])
	newBuf := make([]byte, offset, offset+len(compressed))
	copy(newBuf, buf[:offset])
	return append(newBuf, compressed...)
}

type zstdCompressingDeterministicBinaryEncoder struct {
	zstdCompressingBinaryEncoder
}

// NewZstdCompressingDeterministicBinaryEncoder creates a
// DeterministicBinaryEncoder that encodes data by compressing it using
// canonical Zstandard.
func NewZstdCompressingDeterministicBinaryEncoder(maximumDecodedSizeBytes uint32) DeterministicBinaryEncoder {
	return &zstdCompressingDeterministicBinaryEncoder{
		zstdCompressingBinaryEncoder: zstdCompressingBinaryEncoder{
			maximumDecodedSizeBytes: maximumDecodedSizeBytes,
		},
	}
}

func (zstdCompressingDeterministicBinaryEncoder) EncodeBinary(buf []byte, offset int) ([]byte, []byte, error) {
	return compressWithPrefix(buf, offset), nil, nil
}

type zstdCompressingKeyedBinaryEncoder struct {
	zstdCompressingBinaryEncoder
}

// NewZstdCompressingKeyedBinaryEncoder creates a KeyedBinaryEncoder
// that encodes data by compressing it using canonical Zstandard.
func NewZstdCompressingKeyedBinaryEncoder(maximumDecodedSizeBytes uint32) KeyedBinaryEncoder {
	return &zstdCompressingKeyedBinaryEncoder{
		zstdCompressingBinaryEncoder: zstdCompressingBinaryEncoder{
			maximumDecodedSizeBytes: maximumDecodedSizeBytes,
		},
	}
}

func (zstdCompressingKeyedBinaryEncoder) EncodeBinary(buf []byte, offset int, parameters []byte) ([]byte, error) {
	if len(parameters) > 0 {
		return nil, status.Error(codes.InvalidArgument, "Unexpected decoding parameters")
	}
	return compressWithPrefix(buf, offset), nil
}
