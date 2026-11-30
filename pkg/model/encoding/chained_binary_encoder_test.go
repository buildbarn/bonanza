package encoding_test

import (
	"strings"
	"testing"
	"unique"

	model_encoding "bonanza.build/pkg/model/encoding"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestChainedDeterministicBinaryEncoder(t *testing.T) {
	ctrl := gomock.NewController(t)

	t.Run("Zero", func(t *testing.T) {
		// If no encoders are provided, the resulting chained
		// encoder should act as the identity function.
		binaryEncoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)

		t.Run("Encode", func(t *testing.T) {
			encodedData, decodingParameters, err := binaryEncoder.EncodeBinary([]byte("PrefixHello"), 6)
			require.NoError(t, err)
			require.Equal(t, []byte("PrefixHello"), encodedData)
			require.Empty(t, decodingParameters)
		})

		t.Run("GetEncodingCapacityBytes", func(t *testing.T) {
			require.Equal(t, 5, binaryEncoder.GetEncodingCapacityBytes(5))
		})

		t.Run("Decode", func(t *testing.T) {
			decodedData, err := binaryEncoder.DecodeBinary([]byte("Hello"), nil)
			require.NoError(t, err)
			require.Equal(t, []byte("Hello"), decodedData)
		})

		t.Run("AppendUniqueDecodingKeys", func(t *testing.T) {
			require.Empty(t, binaryEncoder.AppendUniqueDecodingKeys(nil))
		})

		t.Run("GetDecodingParametersSizeBytes", func(t *testing.T) {
			require.Equal(t, 0, binaryEncoder.GetDecodingParametersSizeBytes())
		})

		t.Run("IsAutoDetecting", func(t *testing.T) {
			// The identity function never fails.
			require.False(t, binaryEncoder.IsAutoDetecting())
		})
	})

	t.Run("One", func(t *testing.T) {
		binaryEncoder1 := NewMockDeterministicBinaryEncoder(ctrl)
		binaryEncoder := model_encoding.NewChainedDeterministicBinaryEncoder([]model_encoding.DeterministicBinaryEncoder{
			binaryEncoder1,
		})

		t.Run("Encode", func(t *testing.T) {
			binaryEncoder1.EXPECT().EncodeBinary([]byte("PrefixHello"), 6).
				Return([]byte("PrefixWorld"), []byte("Parameters"), nil)

			encodedData, decodingParameters, err := binaryEncoder.EncodeBinary([]byte("PrefixHello"), 6)
			require.NoError(t, err)
			require.Equal(t, []byte("PrefixWorld"), encodedData)
			require.Equal(t, []byte("Parameters"), decodingParameters)
		})

		t.Run("Decode", func(t *testing.T) {
			binaryEncoder1.EXPECT().DecodeBinary([]byte("World"), []byte("Parameters")).
				Return([]byte("Hello"), nil)

			decodedData, err := binaryEncoder.DecodeBinary([]byte("World"), []byte("Parameters"))
			require.NoError(t, err)
			require.Equal(t, []byte("Hello"), decodedData)
		})

		t.Run("AppendUniqueDecodingKeys", func(t *testing.T) {
			binaryEncoder1.EXPECT().AppendUniqueDecodingKeys(gomock.Any()).
				DoAndReturn(func(keys []unique.Handle[any]) []unique.Handle[any] {
					return append(keys, unique.Make[any](1))
				})

			require.Equal(
				t,
				[]unique.Handle[any]{
					unique.Make[any](1),
				},
				binaryEncoder.AppendUniqueDecodingKeys(nil),
			)
		})
	})

	t.Run("Two", func(t *testing.T) {
		binaryEncoder1 := NewMockDeterministicBinaryEncoder(ctrl)
		binaryEncoder2 := NewMockDeterministicBinaryEncoder(ctrl)
		binaryEncoder := model_encoding.NewChainedDeterministicBinaryEncoder([]model_encoding.DeterministicBinaryEncoder{
			binaryEncoder1,
			binaryEncoder2,
		})

		t.Run("Encode", func(t *testing.T) {
			// When encoding, the encoders should be applied
			// from first to last (e.g., compress and
			// encrypt).
			gomock.InOrder(
				binaryEncoder1.EXPECT().EncodeBinary([]byte("PrefixFoo"), 6).
					Return([]byte("PrefixBar"), nil, nil),
				binaryEncoder2.EXPECT().EncodeBinary([]byte("PrefixBar"), 6).
					Return([]byte("PrefixBaz"), []byte("Parameters"), nil),
			)

			encodedData, decodingParameters, err := binaryEncoder.EncodeBinary([]byte("PrefixFoo"), 6)
			require.NoError(t, err)
			require.Equal(t, []byte("PrefixBaz"), encodedData)
			require.Equal(t, []byte("Parameters"), decodingParameters)
		})

		t.Run("GetEncodingCapacityBytes", func(t *testing.T) {
			// Only the first encoder operates on the buffer
			// provided by the caller.
			binaryEncoder1.EXPECT().GetEncodingCapacityBytes(100).Return(120)

			require.Equal(t, 120, binaryEncoder.GetEncodingCapacityBytes(100))
		})

		t.Run("Decode", func(t *testing.T) {
			// When decoding, the encoders should be applied
			// the other way around (e.g., decrypt and
			// decompress).
			gomock.InOrder(
				binaryEncoder2.EXPECT().DecodeBinary([]byte("Baz"), []byte("Parameters")).
					Return([]byte("Bar"), nil),
				binaryEncoder1.EXPECT().DecodeBinary([]byte("Bar"), nil).
					Return([]byte("Foo"), nil),
			)

			decodedData, err := binaryEncoder.DecodeBinary([]byte("Baz"), []byte("Parameters"))
			require.NoError(t, err)
			require.Equal(t, []byte("Foo"), decodedData)
		})

		t.Run("AppendUniqueDecodingKeys", func(t *testing.T) {
			binaryEncoder1.EXPECT().AppendUniqueDecodingKeys(gomock.Any()).
				DoAndReturn(func(keys []unique.Handle[any]) []unique.Handle[any] {
					return append(keys, unique.Make[any](1))
				})
			binaryEncoder2.EXPECT().AppendUniqueDecodingKeys(gomock.Any()).
				DoAndReturn(func(keys []unique.Handle[any]) []unique.Handle[any] {
					return append(keys, unique.Make[any](2))
				})

			require.Equal(
				t,
				[]unique.Handle[any]{
					unique.Make[any](2),
					unique.Make[any](1),
				},
				binaryEncoder.AppendUniqueDecodingKeys(nil),
			)
		})

		t.Run("GetDecodingParametersSizeBytes", func(t *testing.T) {
			// Only the last encoder may yield decoding
			// parameters (e.g., the tag yielded by
			// encryption). Its size should be reported,
			// even if earlier encoders yield none.
			binaryEncoder2.EXPECT().GetDecodingParametersSizeBytes().Return(16)

			require.Equal(t, 16, binaryEncoder.GetDecodingParametersSizeBytes())
		})

		t.Run("IsAutoDetecting", func(t *testing.T) {
			// Decoding fails if any of the steps fails. It
			// is therefore sufficient if any of the steps
			// is auto-detecting, regardless of its position
			// (e.g., encrypting prior to compressing).
			binaryEncoder1.EXPECT().IsAutoDetecting().Return(true).AnyTimes()
			binaryEncoder2.EXPECT().IsAutoDetecting().Return(false).AnyTimes()

			require.True(t, binaryEncoder.IsAutoDetecting())
		})
	})
}

func TestChainedDeterministicBinaryEncoderCompressingAndEncrypting(t *testing.T) {
	// Compression stores its output in a newly allocated buffer,
	// after which it is encrypted. The prefix of the buffer
	// provided by the caller should be preserved.
	compressingEncoder := model_encoding.NewZstdCompressingDeterministicBinaryEncoder(1 << 20)
	encryptingEncoder, err := model_encoding.NewEncryptingDeterministicBinaryEncoder(
		[]byte{
			0x2d, 0x5c, 0x8c, 0x27, 0x96, 0x23, 0x24, 0x34,
			0x8c, 0x24, 0x1b, 0x5e, 0x30, 0x58, 0x1e, 0x2b,
		},
		[]byte("Additional data"),
	)
	require.NoError(t, err)
	binaryEncoder := model_encoding.NewChainedDeterministicBinaryEncoder([]model_encoding.DeterministicBinaryEncoder{
		compressingEncoder,
		encryptingEncoder,
	})

	data := []byte(strings.Repeat("Hello world. ", 1000))
	buf := append([]byte("Prefix"), data...)
	encodedData, decodingParameters, err := binaryEncoder.EncodeBinary(buf, 6)
	require.NoError(t, err)
	require.Equal(t, []byte("Prefix"), encodedData[:6])
	require.Less(t, len(encodedData), len(data))

	decodedData, err := binaryEncoder.DecodeBinary(encodedData[6:], decodingParameters)
	require.NoError(t, err)
	require.Equal(t, data, decodedData)
}
