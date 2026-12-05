package protorecord

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The packed layout is used to store repeated scalar fields, other than
// strings and bytes, and repeated fields holding two or more links.
// Unlike the list layout, it contains no sizes, as all values have the
// same width. This permits constant time access to any value.
//
// Packed lists always hold n > 1 values, as fields holding fewer values
// are either absent or stored as if they were singular. A packed list
// is stored as a single byte holding the stride s, followed by the n
// values, each s bytes in size. The number of values is not stored. It
// is derived from the size of the list: n = (L - 1) / s, L being the
// total size of the list. As every value takes at least one byte, the
// number of values is bounded by the size of the list.
//
// A stride of zero indicates that the values are indices of links to
// other objects, each 4 bytes in size. This permits locating links
// without knowing the schema.
//
// Integers are stored as s byte two's complement integers, where s is
// the fewest bytes that hold every value, but at least one. Floating
// point values are stored using the fewest bytes that hold every value,
// padded with trailing zero bytes, but at least one. Indices of links
// are always stored using 4 bytes, so that they can be patched in
// place.
//
// Fields of records only use the packed layout for two or more values.
// A single value is stored as if the field were singular.

// packedHeaderSizeBytes is the size of the header of a non-empty packed
// list, holding its stride.
const packedHeaderSizeBytes = 1

// maximumPackedStride is the largest width of the values of a packed
// list that can be stored in its header.
const maximumPackedStride = 255

// ComputePackedSizeBytes returns the total size of a packed list
// containing a given number of values, each of a given width. The size
// saturates at math.MaxUint32 (see PayloadBuilder).
func ComputePackedSizeBytes(valuesCount, valueSizeBytes int) uint32 {
	if valuesCount == 0 {
		return 0
	}
	return saturateSizeBytes(packedHeaderSizeBytes + uint64(valuesCount)*uint64(valueSizeBytes))
}

// AppendPackedHeader appends the header of a packed list to a byte
// slice. The values need to be appended separately, each padded to the
// provided width, which must be at least one byte. If hasLinks is set,
// the values are indices of links, which must be 4 bytes in size. It is
// used by generated code.
func AppendPackedHeader(dst []byte, valuesCount, valueSizeBytes int, hasLinks bool) []byte {
	if valuesCount == 0 {
		return dst
	}
	if hasLinks {
		if valueSizeBytes != LinkSizeBytes {
			panic("indices of links must be 4 bytes in size")
		}
		return append(dst, 0)
	}
	if valueSizeBytes < 1 || valueSizeBytes > maximumPackedStride {
		panic(fmt.Sprintf("values of packed lists cannot be %d bytes in size", valueSizeBytes))
	}
	return append(dst, byte(valueSizeBytes))
}

// packedLinkSpan returns the span of the link at a given index of a
// packed list of links, relative to the start of the list.
func packedLinkSpan(index int) span {
	return span{
		offset: uint32(packedHeaderSizeBytes + index*LinkSizeBytes),
		length: LinkSizeBytes,
	}
}

// PackedLinks provides access to the links contained in a packed list
// that has already been validated, as regions.
type PackedLinks struct {
	region Region
	count  int
}

// NewValidatedPackedLinks provides access to the links contained in a
// packed list that has already been validated.
func NewValidatedPackedLinks(r Region) PackedLinks {
	return PackedLinks{region: r, count: readPackedHeader(r.Raw()).count}
}

// Len returns the number of links in the packed list.
func (l PackedLinks) Len() int {
	return l.count
}

// At returns the region of the link at a given index.
func (l PackedLinks) At(index int) Region {
	if index < 0 || index >= l.count {
		panic(fmt.Sprintf("index %d out of range with length %d", index, l.count))
	}
	return l.region.nested(packedLinkSpan(index))
}

func appendPackedHeader(dst []byte, valuesCount, valueSizeBytes int) []byte {
	return AppendPackedHeader(dst, valuesCount, valueSizeBytes, false)
}

// PackedIntsValueSizeBytes returns the width of the values of a packed
// list of signed integers. Values are at least one byte in size.
func PackedIntsValueSizeBytes(values []int64) int {
	valueSizeBytes := 1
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
// list of unsigned integers. Values are at least one byte in size.
func PackedUintsValueSizeBytes(values []uint64) int {
	valueSizeBytes := 1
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

// packedHeader describes the values of a packed list, as stored in its
// header. It is used to access the values of packed lists that are
// being validated, for which no Region is available.
type packedHeader struct {
	count          int
	valueSizeBytes int
	hasLinks       bool
}

// readPackedHeader reads the header of a packed list that has already
// been validated.
func readPackedHeader(b []byte) packedHeader {
	if len(b) == 0 {
		return packedHeader{}
	}
	h := packedHeader{valueSizeBytes: int(b[0])}
	if h.valueSizeBytes == 0 {
		h.valueSizeBytes = LinkSizeBytes
		h.hasLinks = true
	}
	h.count = (len(b) - packedHeaderSizeBytes) / h.valueSizeBytes
	return h
}

// valueAt returns the raw bytes of the value at a given index, given
// the data of the packed list.
func (h packedHeader) valueAt(b []byte, index int) []byte {
	if index < 0 || index >= h.count {
		panic(fmt.Sprintf("index %d out of range with length %d", index, h.count))
	}
	start := packedHeaderSizeBytes + index*h.valueSizeBytes
	end := start + h.valueSizeBytes
	return b[start:end:end]
}

// parsePackedStructure validates the header of a packed list, without
// making any assumptions about the type of its values.
func parsePackedStructure(b []byte) (packedHeader, error) {
	if len(b) == 0 {
		return packedHeader{}, nil
	}
	if len(b) == packedHeaderSizeBytes {
		return packedHeader{}, errors.New("packed list has a header, but does not contain any values")
	}
	h := readPackedHeader(b)
	if (len(b)-packedHeaderSizeBytes)%h.valueSizeBytes != 0 {
		return packedHeader{}, fmt.Errorf("packed list of %d bytes cannot hold values of %d bytes", len(b), h.valueSizeBytes)
	}
	return h, nil
}

// PackedList provides access to the values of a packed list.
type PackedList struct {
	region Region
	packedHeader
}

// readPacked reads the header of a packed list that has already been
// validated.
func readPacked(r Region) PackedList {
	return PackedList{
		region:       r,
		packedHeader: readPackedHeader(r.Raw()),
	}
}

// NewValidatedPackedList provides access to the values of a packed list
// that has already been validated.
func NewValidatedPackedList(r Region) PackedList {
	return readPacked(r)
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
func ParsePacked(r Region, width PackedWidth) (PackedList, error) {
	h, err := parsePacked(r.Raw(), width)
	if err != nil {
		return PackedList{}, err
	}
	return PackedList{region: r, packedHeader: h}, nil
}

// parsePacked is identical to ParsePacked, except that it operates on
// the data of the packed list.
func parsePacked(b []byte, width PackedWidth) (packedHeader, error) {
	h, err := parsePackedStructure(b)
	if err != nil || h.count == 0 {
		return h, err
	}
	if h.hasLinks {
		return packedHeader{}, errors.New("packed list of scalar values has stride zero, meaning it contains links")
	}
	var isMinimal func([]byte) bool
	switch width {
	case PackedWidthInteger:
		if h.valueSizeBytes > maximumIntegerSizeBytes {
			return packedHeader{}, errIntegerOutOfRange
		}
		isMinimal = func(b []byte) bool { return checkIntegerMinimal(b) == nil }
	case PackedWidthFloat:
		if h.valueSizeBytes > 8 {
			return packedHeader{}, errors.New("floating point values of packed list are more than 8 bytes in size")
		}
		isMinimal = isMinimalPackedFloat
	default:
		if h.valueSizeBytes != int(width) {
			return packedHeader{}, fmt.Errorf("values of packed list are %d bytes in size, while %d bytes were expected", h.valueSizeBytes, width)
		}
		return h, nil
	}
	// The width is minimal if at least one value cannot be stored
	// using one byte less. Values always take at least one byte.
	minimal := h.valueSizeBytes == 1
	for i := 0; i < h.count && !minimal; i++ {
		minimal = isMinimal(h.valueAt(b, i))
	}
	if !minimal {
		return packedHeader{}, errPackedValueNotMinimal
	}
	return h, nil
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
	return p.valueAt(p.region.Raw(), index)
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

// ValidatePacked validates the header of a packed list, and calls a
// function to validate each of its values. It is used by generated
// code.
func ValidatePacked(b []byte, width PackedWidth, validateValue func([]byte) error) error {
	h, err := parsePacked(b, width)
	if err != nil {
		return err
	}
	for i := range h.count {
		if err := validateValue(h.valueAt(b, i)); err != nil {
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
	h := readPackedHeader(b)
	for i := range h.count {
		f(h.valueAt(b, i), offset+packedHeaderSizeBytes+i*h.valueSizeBytes)
	}
}
