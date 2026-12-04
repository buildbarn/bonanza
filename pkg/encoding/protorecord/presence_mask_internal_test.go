package protorecord

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"

	"github.com/stretchr/testify/require"
)

// appendReferencePresenceMask is a reference implementation of the
// presence mask encoding, operating on a sorted list of field numbers.
// Unlike appendPresenceMask(), it supports any field number.
func appendReferencePresenceMask(dst []byte, nums []FieldNumber, layout FieldLayout) []byte {
	positions := make([]int, 0, len(nums))
	for _, num := range nums {
		positions = append(positions, int(num)+1)
	}
	pos, i := 0, 0
	for i < len(positions) {
		next := positions[i]
		var c byte
		if pos == 0 {
			c = byte(layout)
		}
		if next-pos >= 7 {
			// Skip, storing the number of bits it covers
			// beyond the minimum of 7 bits.
			n := uint64(next - pos - 7)
			pos = next + 1
			i++
			if i < len(positions) {
				c |= 0x80
			}
			dst = binary.AppendUvarint(append(dst, c), n)
		} else {
			for i < len(positions) && positions[i] < pos+7 {
				c |= 1 << (positions[i] - pos)
				i++
			}
			pos += 7
			if i < len(positions) {
				c |= 0x80
			}
			dst = append(dst, c)
		}
	}
	return dst
}

// decodeReferencePresenceMask is a reference implementation for
// decoding presence masks. Unlike readPresenceMask(), it
// returns the exact numbers of all fields, even if they exceed
// MaximumRecordFieldNumber.
func decodeReferencePresenceMask(b []byte) ([]FieldNumber, FieldLayout) {
	var nums []FieldNumber
	layout := FieldLayout(b[0] & byte(recordLayoutMask))
	pos := 0
	for i := 0; ; {
		c := b[i]
		i++
		data := c & 0x7f
		if i == 1 {
			data &^= byte(recordLayoutMask)
		}
		if data != 0 {
			for bit := range 7 {
				if data&(1<<bit) != 0 {
					nums = append(nums, FieldNumber(pos+bit-1))
				}
			}
			pos += 7
		} else {
			n, nSizeBytes := binary.Uvarint(b[i:])
			i += nSizeBytes
			landing := pos + 7 + int(n)
			nums = append(nums, FieldNumber(landing-1))
			pos = landing + 1
		}
		if c < 0x80 {
			return nums, layout
		}
	}
}

// reportedFieldNumbers returns the field numbers that are reported for
// a set of fields when iterating over the fields of a record. Fields whose
// numbers exceed MaximumRecordFieldNumber are reported as having
// number 0.
func reportedFieldNumbers(nums []FieldNumber) []FieldNumber {
	reported := make([]FieldNumber, 0, len(nums))
	for _, num := range nums {
		if num > MaximumRecordFieldNumber {
			num = 0
		}
		reported = append(reported, num)
	}
	return reported
}

// decodedFieldNumbers decodes a presence mask, and returns the field
// numbers that are reported when iterating over the fields of a record
// having this presence mask.
func decodedFieldNumbers(b []byte) []FieldNumber {
	mask, _, highFieldsCount := readPresenceMask(b)
	h := recordHeader{mask: mask, highFieldsCount: highFieldsCount}
	var nums []FieldNumber
	for _, num := range h.fieldNumbers() {
		nums = append(nums, num)
	}
	return nums
}

// randomFieldNumbers returns a random, sorted set of field numbers,
// alternating between densely and sparsely numbered fields.
func randomFieldNumbers(r *rand.Rand, maximum int) []FieldNumber {
	var nums []FieldNumber
	num := 0
	for {
		if r.IntN(2) == 0 {
			num += 1 + r.IntN(3)
		} else {
			num += 1 + r.IntN(maximum/4+1)
		}
		if num > maximum {
			if len(nums) == 0 {
				return []FieldNumber{FieldNumber(1 + r.IntN(maximum))}
			}
			return nums
		}
		nums = append(nums, FieldNumber(num))
	}
}

func TestPresenceMaskExamples(t *testing.T) {
	for name, tc := range map[string]struct {
		nums     []FieldNumber
		layout   FieldLayout
		expected []byte
	}{
		// Fields 1 to 5 fit in a single group.
		"Fields1To5": {nums: []FieldNumber{1, 2, 3, 4, 5}, expected: []byte{0x7c}},
		"Field1Kind": {nums: []FieldNumber{1}, layout: FieldLayoutLinkOrMessageWithLinks, expected: []byte{0x05}},
		// Field 6 is stored in bit 7, which lies outside the
		// first group. A skip covering the minimum of 7 bits is
		// used, meaning its value is zero.
		"Field6": {nums: []FieldNumber{6}, expected: []byte{0x00, 0x00}},
		// After a skip, more tokens may follow.
		"Fields6To8": {nums: []FieldNumber{6, 7, 8}, expected: []byte{0x80, 0x00, 0x03}},
		// A skip at the start holds the field layout in its lowest
		// bits, just like a group.
		"Field30": {nums: []FieldNumber{30}, layout: FieldLayoutListOfFlaggedElements, expected: []byte{0x02, 31 - 7}},
		// Fields up to 133 can be reached using a skip whose value
		// fits in a single byte.
		"Field133": {nums: []FieldNumber{133}, expected: []byte{0x00, 0x7f}},
		"Field134": {nums: []FieldNumber{134}, expected: []byte{0x00, 0x80, 0x01}},
		// Field 1000 is reached using a skip that is followed
		// by another group.
		"Fields1And1000And1001": {
			nums: []FieldNumber{1, 1000, 1001},
			// The skip starts at bit 7 and sets bit 1001,
			// meaning its value is 1001 - 7 - 7 = 987.
			expected: []byte{0x84, 0x80, 0xdb, 0x07, 0x01},
		},
	} {
		t.Run(name, func(t *testing.T) {
			actual := appendReferencePresenceMask(nil, tc.nums, tc.layout)
			require.Equal(t, tc.expected, actual)

			sizeBytes, err := validatePresenceMask(actual)
			require.NoError(t, err)
			require.Equal(t, len(actual), sizeBytes)
			require.Equal(t, reportedFieldNumbers(tc.nums), decodedFieldNumbers(actual))
			mask, _, _ := readPresenceMask(actual)
			require.Equal(t, tc.layout, FieldLayout(mask&recordLayoutMask))
		})
	}
}

func TestPresenceMaskLowFields(t *testing.T) {
	// For all sets of fields that can be written, the presence mask
	// must match the reference implementation, and decode
	// correctly.
	r := rand.New(rand.NewPCG(1, 2))
	for range 100000 {
		nums := randomFieldNumbers(r, MaximumRecordFieldNumber)
		layout := FieldLayout(r.IntN(4))
		mask := RecordFieldMask(nums...)

		encoded := appendPresenceMask(nil, mask, layout)
		require.Equal(t, appendReferencePresenceMask(nil, nums, layout), encoded, "fields %v", nums)
		require.Equal(t, len(encoded), presenceMaskSizeBytes(mask), "fields %v", nums)

		sizeBytes, err := validatePresenceMask(append(encoded, 0xff))
		require.NoError(t, err, "fields %v", nums)
		require.Equal(t, len(encoded), sizeBytes)

		decodedMask, decodedSizeBytes, highFieldsCount := readPresenceMask(encoded)
		require.Equal(t, mask|uint64(layout), decodedMask, "fields %v", nums)
		require.Equal(t, len(encoded), decodedSizeBytes)
		require.Equal(t, 0, highFieldsCount)
		require.Equal(t, nums, decodedFieldNumbers(encoded))
	}
}

func TestPresenceMaskHighFields(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 100000 {
		nums := randomFieldNumbers(r, 5000)
		layout := FieldLayout(r.IntN(4))
		encoded := appendReferencePresenceMask(nil, nums, layout)

		sizeBytes, err := validatePresenceMask(encoded)
		require.NoError(t, err, "fields %v", nums)
		require.Equal(t, len(encoded), sizeBytes)

		var lowNums []FieldNumber
		for _, num := range nums {
			if num <= MaximumRecordFieldNumber {
				lowNums = append(lowNums, num)
			}
		}
		mask, decodedSizeBytes, highFieldsCount := readPresenceMask(encoded)
		require.Equal(t, RecordFieldMask(lowNums...)|uint64(layout), mask, "fields %v", nums)
		require.Equal(t, len(encoded), decodedSizeBytes)
		require.Equal(t, len(nums)-len(lowNums), highFieldsCount)
		require.Equal(t, reportedFieldNumbers(nums), decodedFieldNumbers(encoded))
	}
}

func TestPresenceMaskCanonical(t *testing.T) {
	// Any presence mask that is accepted must be identical to the
	// one that the reference implementation produces for the same
	// set of fields. Generate random sequences of tokens, so that a
	// reasonable fraction of them is valid.
	r := rand.New(rand.NewPCG(5, 6))
	accepted := 0
	for range 1000000 {
		var b []byte
		tokens := 1 + r.IntN(4)
		for j := range tokens {
			more := j < tokens-1
			var c byte
			if r.IntN(2) == 0 {
				// Arbitrary first byte, which may be
				// either a group or a skip.
				c = byte(r.IntN(0x80))
			} else if j == 0 {
				// Skip at the start, which may
				// contain a field layout.
				c = byte(r.IntN(4))
			}
			if more {
				c |= 0x80
			}
			b = append(b, c)
			if fieldBits(j == 0, c) == 0 || r.IntN(4) == 0 {
				b = binary.AppendUvarint(b, uint64(r.IntN(300)))
			}
		}

		sizeBytes, err := validatePresenceMask(b)
		if err != nil {
			continue
		}
		// Random tokens may be followed by trailing data,
		// which is not part of the presence mask.
		b = b[:sizeBytes]
		nums, layout := decodeReferencePresenceMask(b)
		require.NotEmpty(t, nums)
		accepted++
		require.Equal(t, appendReferencePresenceMask(nil, nums, layout), b, "fields %v", nums)

		mask, decodedSizeBytes, _ := readPresenceMask(b)
		require.Equal(t, sizeBytes, decodedSizeBytes)
		require.Equal(t, layout, FieldLayout(mask&recordLayoutMask))
		require.Equal(t, reportedFieldNumbers(nums), decodedFieldNumbers(b))
	}
	require.Greater(t, accepted, 10000)
}

func TestPresenceMaskInvalid(t *testing.T) {
	for name, tc := range map[string]struct {
		data     []byte
		expected error
	}{
		"Empty":              {data: nil, expected: errPresenceMaskTruncated},
		"Truncated":          {data: []byte{0x84}, expected: errPresenceMaskTruncated},
		"TrailingZeroes":     {data: []byte{0x84, 0x00}, expected: errPresenceMaskTruncated},
		"TruncatedInteger":   {data: []byte{0x00, 0x80}, expected: errPresenceMaskTruncated},
		"TruncatedAfterSkip": {data: []byte{0x80, 0x05}, expected: errPresenceMaskTruncated},
		// A skip whose value is not encoded using the fewest
		// bytes possible.
		"SkipNotMinimal": {data: []byte{0x00, 0x80 | 40, 0x00}, expected: errPresenceMaskNotMinimal},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := validatePresenceMask(tc.data)
			require.Equal(t, tc.expected, err)
		})
	}
}

func TestPresenceMaskHugeSkip(t *testing.T) {
	// The integers stored in skips may have any size, as their
	// values never need to be decoded. Such fields are reported as
	// having number 0.
	b := append(append([]byte{0x81}, bytes.Repeat([]byte{0xff}, 30)...), 0x01, 0x04)
	sizeBytes, err := validatePresenceMask(b)
	require.NoError(t, err)
	require.Equal(t, len(b), sizeBytes)

	mask, decodedSizeBytes, highFieldsCount := readPresenceMask(b)
	require.Equal(t, uint64(FieldLayoutLinkOrMessageWithLinks), mask)
	require.Equal(t, len(b), decodedSizeBytes)
	require.Equal(t, 2, highFieldsCount)
	require.Equal(t, []FieldNumber{0, 0}, decodedFieldNumbers(b))
}
