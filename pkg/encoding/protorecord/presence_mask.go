package protorecord

import (
	"errors"
	"math/bits"
)

// The presence mask of a record is a stream of bits. Bits 0 and 1 hold
// the field layout of the first field that is present, while bit k + 1 is
// set if field k is present. The stream is stored as a sequence of
// tokens. Each token starts with a byte whose top bit indicates that
// more tokens follow, and whose lowest 7 bits hold the next 7 bits of
// the stream. The token is one of the following:
//
//   - A group, if any of these 7 bits indicate that a field is present.
//   - A skip, if none of them do. It is followed by an unsigned LEB128
//     integer n, as encoded by binary.AppendUvarint(). The next 7 + n
//     bits of the stream are all zero, apart from the field layout if the
//     skip is the first token. The bit after that is set.
//
// A group is used if and only if the next field that is present lies
// within the next 7 bits of the stream. This means that every token
// introduces at least one field, and that every set of fields has a
// single encoding, provided that integers are encoded using the fewest
// bytes possible.
//
// The format does not impose any limit on field numbers, as integers
// stored in skips may have any size. As generated code only accesses
// fields up to MaximumRecordFieldNumber, this implementation only
// determines the numbers of those fields. Beyond the lowest 64 bits of
// the stream, tokens are merely counted, and the fields they introduce
// are reported as having number 0. As a skip whose integer consists of
// multiple bytes covers at least 128 bits, such integers never need to
// be decoded.

// minimumSkipBits is the number of bits that a skip covers at least,
// not counting the bit that is set after it.
const minimumSkipBits = 7

// fieldBits returns the bits of a token's first byte that indicate that
// fields are present. In the first token, the lowest two bits hold the
// field layout of the first field.
func fieldBits(first bool, c byte) byte {
	if first {
		return c & 0x7f &^ byte(recordLayoutMask)
	}
	return c & 0x7f
}

// skipIntegerSizeBytes returns the size of the integer of a skip in a
// validated presence mask.
func skipIntegerSizeBytes(b []byte) int {
	sizeBytes := 1
	for b[sizeBytes-1] >= 0x80 {
		sizeBytes++
	}
	return sizeBytes
}

// readSkip reads the integer of a skip at a given position in the
// stream of a validated presence mask. It returns the position of the
// bit that is set by the skip if it lies within the lowest 64 bits of
// the stream, or 64 otherwise, and the size of the integer.
func readSkip(pos int, b []byte) (int, int) {
	if n := b[0]; n < 0x80 {
		return min(pos+minimumSkipBits+int(n), 64), 1
	}
	return 64, skipIntegerSizeBytes(b)
}

// appendPresenceMask appends the presence mask of a record containing
// the fields whose bits are set in mask, which must be non-zero. The
// first field that is present has a given field layout.
func appendPresenceMask(dst []byte, mask uint64, layout FieldLayout) []byte {
	// The lowest two bits of the first token hold the field layout.
	c := byte(layout)
	for {
		if zeros := bits.TrailingZeros64(mask); zeros >= minimumSkipBits {
			// Skip over the zero bits and the bit that is
			// set after them. As the mask only contains the
			// lowest 64 bits of the stream, the integer
			// always fits in a single byte.
			mask >>= zeros + 1
			if mask != 0 {
				c |= 0x80
			}
			dst = append(dst, c, byte(zeros-minimumSkipBits))
		} else {
			c |= byte(mask) & 0x7f
			mask >>= 7
			if mask != 0 {
				c |= 0x80
			}
			dst = append(dst, c)
		}
		if mask == 0 {
			return dst
		}
		c = 0
	}
}

// presenceMaskSizeBytes returns the size of the presence mask that
// appendPresenceMask() appends. Its size does not depend on the link
// layout of the first field.
func presenceMaskSizeBytes(mask uint64) int {
	sizeBytes := 0
	for mask != 0 {
		if zeros := bits.TrailingZeros64(mask); zeros >= minimumSkipBits {
			mask >>= zeros + 1
			sizeBytes += 2
		} else {
			mask >>= 7
			sizeBytes++
		}
	}
	return sizeBytes
}

// readPresenceMask decodes the presence mask of a validated record. It
// returns the lowest 64 bits of the bit stream, the size of the
// presence mask, and the number of fields whose numbers exceed
// MaximumRecordFieldNumber. As fields are stored in field number order,
// these fields are stored after all others.
func readPresenceMask(b []byte) (mask uint64, maskSizeBytes, highFieldsCount int) {
	// Fast path: records only containing fields 1 to 5.
	if c := b[0]; c < 0x80 && fieldBits(true, c) != 0 {
		return uint64(c), 1, 0
	}

	pos := 0
	for {
		c := b[maskSizeBytes]
		maskSizeBytes++
		if fields := fieldBits(maskSizeBytes == 1, c); fields != 0 {
			if pos < 64 {
				data := uint64(c & 0x7f)
				mask |= data << pos
				if pos > 57 {
					highFieldsCount += bits.OnesCount64(data >> (64 - pos))
				}
				pos += 7
			} else {
				highFieldsCount += bits.OnesCount8(fields)
			}
		} else {
			// Skip. If it is the first token, its lowest
			// bits hold the field layout.
			mask |= uint64(c & 0x7f)
			landing, nSizeBytes := readSkip(pos, b[maskSizeBytes:])
			maskSizeBytes += nSizeBytes
			if landing < 64 {
				mask |= 1 << landing
				pos = landing + 1
			} else {
				highFieldsCount++
				pos = 64
			}
		}
		if c < 0x80 {
			return mask, maskSizeBytes, highFieldsCount
		}
	}
}

var (
	errPresenceMaskTruncated  = errors.New("presence mask is truncated")
	errPresenceMaskNotMinimal = errors.New("presence mask is not encoded using the fewest bytes possible")
)

// validatePresenceMask checks that the presence mask at the start of a
// record is well formed and canonical, returning its size. As the
// encoding is canonical by construction, the only properties that need
// to be checked are that the presence mask is not truncated, and that
// the integers stored in skips are encoded using the fewest bytes
// possible. As the values of these integers don't need to be known,
// they may have any size.
func validatePresenceMask(b []byte) (int, error) {
	for i := 0; ; {
		if i >= len(b) {
			return 0, errPresenceMaskTruncated
		}
		c := b[i]
		i++
		if fieldBits(i == 1, c) == 0 {
			// Skip. Its integer is minimal if it consists
			// of a single byte, or if its last byte is not
			// zero.
			start := i
			for {
				if i >= len(b) {
					return 0, errPresenceMaskTruncated
				}
				d := b[i]
				i++
				if d < 0x80 {
					if d == 0 && i-start > 1 {
						return 0, errPresenceMaskNotMinimal
					}
					break
				}
			}
		}
		if c < 0x80 {
			return i, nil
		}
	}
}
