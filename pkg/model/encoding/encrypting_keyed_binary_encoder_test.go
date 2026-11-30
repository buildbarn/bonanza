package encoding_test

import (
	"bytes"
	"crypto/rand"
	"slices"
	"testing"

	model_encoding "bonanza.build/pkg/model/encoding"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestEncryptingKeyedBinaryEncoder(t *testing.T) {
	binaryEncoder, err := model_encoding.NewEncryptingKeyedBinaryEncoder(
		/* key = */ []byte{
			0x3a, 0x6d, 0x95, 0x1c, 0x0e, 0x8b, 0x27, 0xf4,
			0x51, 0xc9, 0x06, 0x7e, 0xb2, 0x48, 0xd3, 0x1f,
			0x99, 0x24, 0x6b, 0xe0, 0x5a, 0x13, 0xcd, 0x87,
			0x42, 0xfe, 0x30, 0x9d, 0x6c, 0x05, 0xb8, 0x71,
		},
		/* additionalData = */ []byte("Additional data"),
	)
	require.NoError(t, err)
	nonce := []byte{
		0x8e, 0x2f, 0x41, 0xd7, 0x6a, 0x03, 0xbc, 0x95,
		0x1e, 0x74, 0xc0, 0x58,
	}
	require.Equal(t, len(nonce), binaryEncoder.GetDecodingParametersSizeBytes())

	t.Run("InvalidNonce", func(t *testing.T) {
		_, err := binaryEncoder.EncodeBinary([]byte("Hello"), 0, []byte("Short"))
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Decoding parameters are 5 bytes in size, while the nonce was expected to be 12 bytes in size"), err)

		_, err = binaryEncoder.DecodeBinary([]byte("Hello"), []byte("Short"))
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Decoding parameters are 5 bytes in size, while the nonce was expected to be 12 bytes in size"), err)
	})

	t.Run("Empty", func(t *testing.T) {
		// Empty data should remain empty, while leaving the
		// prefix intact.
		encodedData, err := binaryEncoder.EncodeBinary([]byte("Prefix"), 6, nonce)
		require.NoError(t, err)
		require.Equal(t, []byte("Prefix"), encodedData)

		decodedData, err := binaryEncoder.DecodeBinary(encodedData[6:], nonce)
		require.NoError(t, err)
		require.Empty(t, decodedData)
	})

	t.Run("InPlace", func(t *testing.T) {
		// If the buffer has sufficient capacity, data should be
		// encrypted in place, while leaving the prefix intact.
		// Any garbage stored in the spare capacity of the buffer
		// should not end up in the padding. Use data whose size
		// requires multiple bytes of padding (1000 → 1024).
		data := bytes.Repeat([]byte("Hello world"), 91)[:1000]
		capacityBytes := binaryEncoder.GetEncodingCapacityBytes(len(data))
		newBuffer := func(garbage byte) []byte {
			buf := bytes.Repeat([]byte{garbage}, 6+capacityBytes)
			return append(append(buf[:0], "Prefix"...), data...)
		}

		buffers := [][]byte{newBuffer(0xff), newBuffer(0xff)}
		allocations := testing.AllocsPerRun(1, func() {
			_, err := binaryEncoder.EncodeBinary(buffers[0], 6, nonce)
			require.NoError(t, err)
			buffers = buffers[1:]
		})
		require.Equal(t, 0.0, allocations)

		buf := newBuffer(0xff)
		encodedData, err := binaryEncoder.EncodeBinary(buf, 6, nonce)
		require.NoError(t, err)
		require.Equal(t, &buf[0], &encodedData[0])
		require.Equal(t, []byte("Prefix"), encodedData[:6])

		expectedData, err := binaryEncoder.EncodeBinary(newBuffer(0x00), 6, nonce)
		require.NoError(t, err)
		require.Equal(t, expectedData, encodedData)

		decodedData, err := binaryEncoder.DecodeBinary(encodedData[6:], nonce)
		require.NoError(t, err)
		require.Equal(t, data, decodedData)
	})

	t.Run("Nonce", func(t *testing.T) {
		// Data encrypted with a different nonce should differ,
		// and fail to decrypt with the original nonce.
		otherNonce := slices.Clone(nonce)
		otherNonce[0] ^= 1
		encodedData1, err := binaryEncoder.EncodeBinary([]byte("Hello world"), 0, nonce)
		require.NoError(t, err)
		encodedData2, err := binaryEncoder.EncodeBinary([]byte("Hello world"), 0, otherNonce)
		require.NoError(t, err)
		require.NotEqual(t, encodedData1, encodedData2)

		_, err = binaryEncoder.DecodeBinary(encodedData2, nonce)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})

	t.Run("RandomEncodeDecode", func(t *testing.T) {
		original := make([]byte, 10000)
		for length := 0; length < len(original); length++ {
			n, err := rand.Read(original[:length])
			require.NoError(t, err)
			require.Equal(t, length, n)

			buf := append([]byte("Prefix"), original[:length]...)
			encoded, err := binaryEncoder.EncodeBinary(buf, 6, nonce)
			require.NoError(t, err)
			require.Equal(t, []byte("Prefix"), encoded[:6])

			decoded, err := binaryEncoder.DecodeBinary(encoded[6:], nonce)
			require.NoError(t, err)
			require.Equal(t, original[:length], decoded)
		}
	})
}
