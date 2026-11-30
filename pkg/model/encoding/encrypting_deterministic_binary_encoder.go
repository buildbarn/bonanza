package encoding

import (
	"crypto/cipher"
	"math/bits"
	"slices"
	"unique"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/ericlagergren/siv"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type encryptingDeterministicBinaryEncoder struct {
	aead              cipher.AEAD
	additionalData    []byte
	tagSizeBytes      int
	nonce             []byte
	uniqueDecodingKey unique.Handle[any]
}

type encryptingDeterministicBinaryEncoderKey struct {
	key            string
	additionalData string
}

// NewEncryptingDeterministicBinaryEncoder creates a
// DeterministicBinaryEncoder that is capable of encrypting and
// decrypting data. The encryption process is deterministic, in that
// encrypting the same data twice results in the same encoded version of
// the data. It uses Authenticating Encryption with Associated Data
// (AEAD), meaning that any objects encrypted with a different key will
// fail validation.
func NewEncryptingDeterministicBinaryEncoder(key, additionalData []byte) (DeterministicBinaryEncoder, error) {
	aead, err := siv.NewGCM(key)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Invalid encryption key")
	}
	return &encryptingDeterministicBinaryEncoder{
		aead:           aead,
		additionalData: additionalData,
		tagSizeBytes:   aead.Overhead(),
		nonce:          make([]byte, aead.NonceSize()),
		uniqueDecodingKey: unique.Make[any](
			encryptingDeterministicBinaryEncoderKey{
				key:            string(key),
				additionalData: string(additionalData),
			},
		),
	}, nil
}

// getPaddedSizeBytes computes the size of the encrypted output, with
// padding in place. Because we use AES-GCM-SIV, we don't need any
// padding to encrypt the data itself. However, adding it reduces
// information leakage by obfuscating the original size.
//
// Use the same structure as Padded Uniform Random Blobs (PURBs), where
// the length is rounded up to a floating point number whose mantissa is
// no longer than its exponent.
//
// More details: Reducing Metadata Leakage from Encrypted Files and
// Communication with PURBs, Algorithm 1 "PADMÉ".
// https://petsymposium.org/popets/2019/popets-2019-0056.pdf
func getPaddedSizeBytes(dataSizeBytes int) int {
	e := bits.Len(uint(dataSizeBytes)) - 1
	bitsToClear := e - bits.Len(uint(e))
	return (dataSizeBytes>>bitsToClear + 1) << bitsToClear
}

// getEncryptionCapacityBytes returns the capacity that is needed to
// pad and encrypt plaintext of a given size in place.
func getEncryptionCapacityBytes(plaintextSizeBytes, overheadSizeBytes int) int {
	if plaintextSizeBytes == 0 {
		return 0
	}
	return getPaddedSizeBytes(plaintextSizeBytes) + overheadSizeBytes
}

// pad the plaintext data stored in buf[offset:] in place, according to
// the PADMÉ algorithm. Also ensure that enough capacity is present after
// the padded plaintext to store any overhead induced by the AEAD. The
// buffer is only reallocated if its capacity is insufficient.
func pad(buf []byte, offset, overheadSizeBytes int) []byte {
	plaintextSizeBytes := len(buf) - offset
	paddedPlaintextSizeBytes := getPaddedSizeBytes(plaintextSizeBytes)
	buf = slices.Grow(buf, paddedPlaintextSizeBytes-plaintextSizeBytes+overheadSizeBytes)
	buf = buf[:offset+paddedPlaintextSizeBytes]
	buf[offset+plaintextSizeBytes] = 0x80
	clear(buf[offset+plaintextSizeBytes+1:])
	return buf
}

// Unpad removes padding that was previously added by the pad() function.
func unpad(paddedPlaintext []byte) ([]byte, error) {
	plaintext := paddedPlaintext
	for l := len(plaintext) - 1; l > 0; l-- {
		switch plaintext[l] {
		case 0x00:
		case 0x80:
			plaintext = plaintext[:l]
			if paddedSizeBytes := getPaddedSizeBytes(len(plaintext)); len(paddedPlaintext) != paddedSizeBytes {
				return nil, status.Errorf(
					codes.InvalidArgument,
					"Encoded data is %d bytes in size, while %d bytes were expected for a payload of %d bytes",
					len(paddedPlaintext),
					paddedSizeBytes,
					len(plaintext),
				)
			}
			return plaintext, nil
		default:
			return nil, status.Errorf(codes.InvalidArgument, "Padding contains invalid byte with value %d", int(plaintext[l]))
		}
	}
	return nil, status.Error(codes.InvalidArgument, "No data remains after removing padding")
}

func (be *encryptingDeterministicBinaryEncoder) EncodeBinary(buf []byte, offset int) ([]byte, []byte, error) {
	if len(buf) == offset {
		return buf, make([]byte, be.tagSizeBytes), nil
	}

	buf = pad(buf, offset, be.tagSizeBytes)
	paddedPlaintext := buf[offset:]
	ciphertext := be.aead.Seal(paddedPlaintext[:0], be.nonce, paddedPlaintext, be.additionalData)

	// As AEAD.Seal() concatenates the ciphertext and the tag, split
	// it up again. We want to store the tag separately, so that
	// divulging the key does not permit immediate decryption of all
	// objects. The tag is stored in the spare capacity of the
	// buffer, which is clipped to prevent it from being
	// overwritten.
	return buf[:len(buf):len(buf)], ciphertext[len(paddedPlaintext):], nil
}

func (be *encryptingDeterministicBinaryEncoder) GetEncodingCapacityBytes(sizeBytes int) int {
	return getEncryptionCapacityBytes(sizeBytes, be.tagSizeBytes)
}

func (be *encryptingDeterministicBinaryEncoder) DecodeBinary(in, tag []byte) ([]byte, error) {
	if len(tag) != be.tagSizeBytes {
		return nil, status.Errorf(
			codes.InvalidArgument,
			"Decoding parameters are %d bytes in size, while the tag was expected to be %d bytes in size",
			len(tag),
			be.tagSizeBytes,
		)
	}

	if len(in) == 0 {
		return []byte{}, nil
	}

	// Re-attach the tag to the ciphertext and decrypt it.
	ciphertext := append(append([]byte(nil), in...), tag...)
	plaintext, err := be.aead.Open(ciphertext[:0], be.nonce, ciphertext, be.additionalData)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Decryption failed")
	}
	return unpad(plaintext)
}

func (be *encryptingDeterministicBinaryEncoder) AppendUniqueDecodingKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	return append(keys, be.uniqueDecodingKey)
}

// IsAutoDetecting returns true, as AES-GCM-SIV authenticates the
// ciphertext. As the additional data covers the configurations of all
// other encoders, decoding also fails if any of those differ.
func (encryptingDeterministicBinaryEncoder) IsAutoDetecting() bool {
	return true
}

func (be *encryptingDeterministicBinaryEncoder) GetDecodingParametersSizeBytes() int {
	return be.tagSizeBytes
}
