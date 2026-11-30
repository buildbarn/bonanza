package encoding

import (
	"crypto/cipher"
	"unique"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/ericlagergren/siv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type encryptingKeyedBinaryEncoder struct {
	aead              cipher.AEAD
	additionalData    []byte
	nonceSizeBytes    int
	overheadSizeBytes int
	uniqueDecodingKey unique.Handle[any]
}

type encryptingKeyedBinaryEncoderKey struct {
	key            string
	additionalData string
}

// NewEncryptingKeyedBinaryEncoder creates a KeyedBinaryEncoder that is
// capable of encrypting and decrypting data.
//
// Whereas NewEncryptingDeterministicBinaryEncoder() creates an encoder
// that is fully deterministic (i.e., always yielding the same data if
// the same input is provided), this implementation allows the decoding
// parameters to act as AES-GCM-SIV's nonce.
//
// This implementation should only be used in case there is no way to
// explicitly store decoding parameters, such as the Tag Store.
func NewEncryptingKeyedBinaryEncoder(key, additionalData []byte) (KeyedBinaryEncoder, error) {
	aead, err := siv.NewGCM(key)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Invalid encryption key")
	}
	return &encryptingKeyedBinaryEncoder{
		aead:              aead,
		additionalData:    additionalData,
		nonceSizeBytes:    aead.NonceSize(),
		overheadSizeBytes: aead.Overhead(),
		uniqueDecodingKey: unique.Make[any](
			encryptingKeyedBinaryEncoderKey{
				key:            string(key),
				additionalData: string(additionalData),
			},
		),
	}, nil
}

func (be *encryptingKeyedBinaryEncoder) validateNonce(nonce []byte) error {
	if len(nonce) != be.nonceSizeBytes {
		return status.Errorf(
			codes.InvalidArgument,
			"Decoding parameters are %d bytes in size, while the nonce was expected to be %d bytes in size",
			len(nonce),
			be.nonceSizeBytes,
		)
	}
	return nil
}

func (be *encryptingKeyedBinaryEncoder) EncodeBinary(buf []byte, offset int, nonce []byte) ([]byte, error) {
	if err := be.validateNonce(nonce); err != nil {
		return nil, err
	}
	if len(buf) == offset {
		return buf, nil
	}

	buf = pad(buf, offset, be.overheadSizeBytes)
	paddedPlaintext := buf[offset:]
	ciphertext := be.aead.Seal(paddedPlaintext[:0], nonce, paddedPlaintext, be.additionalData)
	return buf[:offset+len(ciphertext)], nil
}

func (be *encryptingKeyedBinaryEncoder) GetEncodingCapacityBytes(sizeBytes int) int {
	return getEncryptionCapacityBytes(sizeBytes, be.overheadSizeBytes)
}

func (be *encryptingKeyedBinaryEncoder) DecodeBinary(in, nonce []byte) ([]byte, error) {
	if err := be.validateNonce(nonce); err != nil {
		return nil, err
	}
	if len(in) == 0 {
		return []byte{}, nil
	}

	plaintext, err := be.aead.Open(nil, nonce, in, be.additionalData)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Decryption failed")
	}
	return unpad(plaintext)
}

func (be *encryptingKeyedBinaryEncoder) AppendUniqueDecodingKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	return append(keys, be.uniqueDecodingKey)
}

// IsAutoDetecting returns true, as AES-GCM-SIV authenticates the
// ciphertext. As the additional data covers the configurations of all
// other encoders, decoding also fails if any of those differ.
func (encryptingKeyedBinaryEncoder) IsAutoDetecting() bool {
	return true
}

func (be *encryptingKeyedBinaryEncoder) GetDecodingParametersSizeBytes() int {
	return be.nonceSizeBytes
}
