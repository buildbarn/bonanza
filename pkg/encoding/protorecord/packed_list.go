package protorecord

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The packed layout is used to store repeated scalar fields, other than
// strings and bytes. Unlike the list layout, it contains no sizes, as
// all values have the same width. This permits constant time access to
// any value.
//
// An empty list is stored as zero bytes. A list containing n > 0 values
// is stored as k = n - 1, followed by the n values, each v bytes in
// size. k is stored as a little endian unsigned integer of width w,
// where w is the smallest number of bytes for which L < 2^(8w-1), L
// being the total size of the list. The lowest bit of this integer
// indicates whether the values are indices of links to other objects,
// while k itself is shifted left by one bit. The width of the values is
// then v = (L - w) / n.
//
// Integers are stored as v byte two's complement integers, where v is
// the fewest bytes that hold every value. A list containing only zeros
// thus has v = 0, and consists of its header only. Floating point
// values are stored using the fewest bytes that hold every value, padded
// with trailing zero bytes. Indices of links always have v = 4, so that
// they can be patched in place.
//
// Fields of records only use the packed layout for two or more values.
// A single value is stored as if the field were singular.

// ComputePackedSizeBytes returns the total size of a packed list
// containing a given number of values, each of a given width.
func ComputePackedSizeBytes(valuesCount, valueSizeBytes int) int {
	if valuesCount == 0 {
		return 0
	}
	return computeContainerSizeBytes(0, 1, valuesCount*valueSizeBytes, 1)
}

// AppendPackedHeader appends the header of a packed list to a byte
// slice. The values need to be appended separately, each padded to the
// provided width. If hasLinks is set, the values are indices of links,
// which must be 4 bytes in size. It is used by generated code.
func AppendPackedHeader(dst []byte, valuesCount, valueSizeBytes int, hasLinks bool) []byte {
	if valuesCount == 0 {
		return dst
	}
	if hasLinks && valueSizeBytes != LinkSizeBytes {
		panic("indices of links must be 4 bytes in size")
	}
	w := widthBytes(ComputePackedSizeBytes(valuesCount, valueSizeBytes), 1)
	return appendListInteger(dst, (valuesCount-1)<<1|flagBit(hasLinks), w)
}

func appendPackedHeader(dst []byte, valuesCount, valueSizeBytes int) []byte {
	return AppendPackedHeader(dst, valuesCount, valueSizeBytes, false)
}

// PackedIntsValueSizeBytes returns the width of the values of a packed
// list of signed integers.
func PackedIntsValueSizeBytes(values []int64) int {
	valueSizeBytes := 0
	for _, v := range values {
		valueSizeBytes = max(valueSizeBytes, SizeInt(v))
	}
	return valueSizeBytes
}

// AppendPackedInts appends a packed list of signed integers to a byte
// slice.
func AppendPackedInts(dst []byte, values []int64) []byte {
	if len(values) == 0 {
		return dst
	}
	valueSizeBytes := PackedIntsValueSizeBytes(values)
	dst = appendPackedHeader(dst, len(values), valueSizeBytes)
	for _, v := range values {
		for i := range valueSizeBytes {
			dst = append(dst, byte(v>>(8*i)))
		}
	}
	return dst
}

// PackedUintsValueSizeBytes returns the width of the values of a packed
// list of unsigned integers.
func PackedUintsValueSizeBytes(values []uint64) int {
	valueSizeBytes := 0
	for _, v := range values {
		valueSizeBytes = max(valueSizeBytes, SizeUint(v))
	}
	return valueSizeBytes
}

// AppendPackedUints appends a packed list of unsigned integers to a
// byte slice.
func AppendPackedUints(dst []byte, values []uint64) []byte {
	if len(values) == 0 {
		return dst
	}
	valueSizeBytes := PackedUintsValueSizeBytes(values)
	dst = appendPackedHeader(dst, len(values), valueSizeBytes)
	for _, v := range values {
		for i := range valueSizeBytes {
			if i < 8 {
				dst = append(dst, byte(v>>(8*i)))
			} else {
				dst = append(dst, 0)
			}
		}
	}
	return dst
}

// AppendPackedFixed appends a packed list of fixed width integers, such
// as indices of links, to a byte slice.
func AppendPackedFixed(dst []byte, values []uint64, valueSizeBytes int) []byte {
	if len(values) == 0 {
		return dst
	}
	dst = appendPackedHeader(dst, len(values), valueSizeBytes)
	for _, v := range values {
		for i := range valueSizeBytes {
			dst = append(dst, byte(v>>(8*i)))
		}
	}
	return dst
}

// AppendPackedLinks appends a packed list of indices of links to a byte
// slice.
func AppendPackedLinks(dst []byte, indices []uint32) []byte {
	dst = AppendPackedHeader(dst, len(indices), LinkSizeBytes, true)
	for _, index := range indices {
		dst = binary.LittleEndian.AppendUint32(dst, index)
	}
	return dst
}

// PackedList provides access to the values of a packed list.
type PackedList struct {
	data           []byte
	width          int
	count          int
	valueSizeBytes int
	hasLinks       bool
}

// readPacked reads the header of a packed list that has already been
// validated.
func readPacked(b []byte) PackedList {
	if len(b) == 0 {
		return PackedList{}
	}
	w := widthBytes(len(b), 1)
	header := readListInteger(b[:w])
	count := header>>1 + 1
	return PackedList{
		data:           b,
		width:          w,
		count:          count,
		valueSizeBytes: (len(b) - w) / count,
		hasLinks:       header&1 != 0,
	}
}

// parsePackedStructure validates the header of a packed list, without
// making any assumptions about the type of its values.
func parsePackedStructure(b []byte) (PackedList, error) {
	if len(b) == 0 {
		return PackedList{}, nil
	}
	w := widthBytes(len(b), 1)
	if len(b) < w {
		return PackedList{}, errListTooSmall
	}
	// The number of values is bounded, even if the values have
	// zero width. Such lists consist of a header only, meaning
	// L = w = 1, and they thus contain at most 128 values.
	count := readListInteger(b[:w])>>1 + 1
	if (len(b)-w)%count != 0 {
		return PackedList{}, fmt.Errorf("packed list of %d bytes cannot hold %d values of equal width", len(b), count)
	}
	p := readPacked(b)
	if p.hasLinks && p.valueSizeBytes != LinkSizeBytes {
		return PackedList{}, fmt.Errorf("packed list holds links of %d bytes in size, while %d bytes were expected", p.valueSizeBytes, LinkSizeBytes)
	}
	return p, nil
}

// NewValidatedPackedList provides access to the values of a packed list
// that has already been validated. It is used by generated code.
func NewValidatedPackedList(b []byte) PackedList {
	return readPacked(b)
}

var errPackedValueNotMinimal = errors.New("values of packed list are wider than necessary")

// PackedWidth describes which widths of the values of a packed list are
// permitted. Positive values indicate that the values have a fixed
// width of that number of bytes.
type PackedWidth int

const (
	// PackedWidthInteger indicates that the values are integers,
	// whose width must be the fewest bytes that hold every value.
	PackedWidthInteger PackedWidth = 0
	// PackedWidthFloat indicates that the values are floating point
	// values, whose width must be the fewest bytes that hold every
	// value, when omitting trailing zero bytes.
	PackedWidthFloat PackedWidth = -1
)

// ParsePacked validates the header of a packed list of scalar values,
// and checks that the width of the values is permitted. The values
// themselves are not validated.
func ParsePacked(b []byte, width PackedWidth) (PackedList, error) {
	p, err := parsePackedStructure(b)
	if err != nil || p.count == 0 {
		return p, err
	}
	if p.hasLinks {
		return PackedList{}, errors.New("packed list of scalar values is flagged as containing links")
	}
	var isMinimal func([]byte) bool
	switch width {
	case PackedWidthInteger:
		if p.valueSizeBytes > maximumIntegerSizeBytes {
			return PackedList{}, errIntegerOutOfRange
		}
		isMinimal = func(b []byte) bool { return checkIntegerMinimal(b) == nil }
	case PackedWidthFloat:
		if p.valueSizeBytes > 8 {
			return PackedList{}, errors.New("floating point values of packed list are more than 8 bytes in size")
		}
		isMinimal = isMinimalPackedFloat
	default:
		if p.valueSizeBytes != int(width) {
			return PackedList{}, fmt.Errorf("values of packed list are %d bytes in size, while %d bytes were expected", p.valueSizeBytes, width)
		}
		return p, nil
	}
	// The width is minimal if at least one value cannot be stored
	// using one byte less.
	minimal := p.valueSizeBytes == 0
	for i := 0; i < p.count && !minimal; i++ {
		minimal = isMinimal(p.At(i))
	}
	if !minimal {
		return PackedList{}, errPackedValueNotMinimal
	}
	return p, nil
}

// HasLinks returns whether the values of the packed list are indices of
// links.
func (p PackedList) HasLinks() bool {
	return p.hasLinks
}

// Len returns the number of values in the packed list.
func (p PackedList) Len() int {
	return p.count
}

// At returns the raw bytes of the value at a given index.
func (p PackedList) At(index int) []byte {
	if index < 0 || index >= p.count {
		panic(fmt.Sprintf("index %d out of range with length %d", index, p.count))
	}
	start := p.width + index*p.valueSizeBytes
	end := start + p.valueSizeBytes
	return p.data[start:end:end]
}

// AppendPaddedInt appends a signed integer to a byte slice, using
// exactly the provided number of bytes. It is used to append values to
// packed lists.
func AppendPaddedInt(dst []byte, v int64, sizeBytes int) []byte {
	for i := range sizeBytes {
		if i < 8 {
			dst = append(dst, byte(v>>(8*i)))
		} else {
			dst = append(dst, byte(v>>63))
		}
	}
	return dst
}

// AppendPaddedUint appends an unsigned integer to a byte slice, using
// exactly the provided number of bytes. It is used to append values to
// packed lists.
func AppendPaddedUint(dst []byte, v uint64, sizeBytes int) []byte {
	for i := range sizeBytes {
		if i < 8 {
			dst = append(dst, byte(v>>(8*i)))
		} else {
			dst = append(dst, 0)
		}
	}
	return dst
}

// DecodePacked decodes all values of a packed list that has already
// been validated. It is used to obtain the indices of sets of links.
func DecodePacked[T any](b []byte, decode func([]byte) T) []T {
	p := readPacked(b)
	if p.count == 0 {
		return nil
	}
	values := make([]T, 0, p.count)
	for i := range p.count {
		values = append(values, decode(p.At(i)))
	}
	return values
}

// ValidatePacked validates the header of a packed list, and calls a
// function to validate each of its values. It is used by generated
// code.
func ValidatePacked(b []byte, width PackedWidth, validateValue func([]byte) error) error {
	p, err := ParsePacked(b, width)
	if err != nil {
		return err
	}
	for i := range p.count {
		if err := validateValue(p.At(i)); err != nil {
			return fmt.Errorf("value %d: %w", i, err)
		}
	}
	return nil
}

// ForEachPackedValue calls a function for every value of a packed list
// that has already been validated, providing the offset of the value
// relative to the start of the enclosing object. It is used by
// generated code to locate indices of links.
func ForEachPackedValue(b []byte, offset int, f func(value []byte, valueOffset int)) {
	p := readPacked(b)
	for i := range p.count {
		f(p.At(i), offset+p.width+i*p.valueSizeBytes)
	}
}
