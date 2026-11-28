package protorecord

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"unicode/utf8"
)

// In records, the size of a field's payload is known from the record's
// header. Scalar values are therefore stored without any length prefix
// or tag:
//
//   - Integers are stored as little endian two's complement integers,
//     using the fewest bytes that hold the value. The number of bytes is
//     based on the value, not on the type. Unsigned 255 is stored as
//     FF 00, the same as signed 255. This permits fields to switch
//     between signed and unsigned, and between 32 and 64 bits, without
//     affecting values that both types can represent. Zero is stored as
//     zero bytes.
//   - Booleans are stored as 01 if true, and as zero bytes if false.
//   - Floating point values are stored as big endian IEEE 754 double
//     precision values, with trailing zero bytes removed (see below).
//   - Strings and bytes are stored as is.

const maximumIntegerSizeBytes = 9

// SizeInt returns the number of bytes needed to store a signed integer.
func SizeInt(v int64) int {
	if v == 0 {
		return 0
	}
	if v < 0 {
		v = ^v
	}
	// A value fits in n bytes if it fits in 8n-1 bits plus a sign
	// bit.
	return (bits.Len64(uint64(v)) + 8) / 8
}

// SizeUint returns the number of bytes needed to store an unsigned
// integer.
func SizeUint(v uint64) int {
	if v == 0 {
		return 0
	}
	return (bits.Len64(v) + 8) / 8
}

// AppendInt appends a signed integer to a byte slice.
func AppendInt(dst []byte, v int64) []byte {
	if v == 0 {
		return dst
	}
	for i := range SizeInt(v) {
		dst = append(dst, byte(v>>(8*i)))
	}
	return dst
}

// AppendUint appends an unsigned integer to a byte slice.
func AppendUint(dst []byte, v uint64) []byte {
	if v == 0 {
		return dst
	}
	n := SizeUint(v)
	for i := range min(n, 8) {
		dst = append(dst, byte(v>>(8*i)))
	}
	if n == maximumIntegerSizeBytes {
		// Values of 2^63 and up need a ninth byte holding the
		// sign bit.
		dst = append(dst, 0)
	}
	return dst
}

// DecodeInt decodes a validated signed integer.
func DecodeInt(b []byte) int64 {
	if len(b) == 0 {
		return 0
	}
	var v uint64
	for i, c := range b {
		v |= uint64(c) << (8 * i)
	}
	// Sign extend.
	shift := 64 - 8*len(b)
	return int64(v<<shift) >> shift
}

// DecodeUint decodes a validated unsigned integer.
func DecodeUint(b []byte) uint64 {
	var v uint64
	for i, c := range b[:min(len(b), 8)] {
		v |= uint64(c) << (8 * i)
	}
	return v
}

var (
	errIntegerNotMinimal = errors.New("integer is not encoded using the fewest bytes possible")
	errIntegerOutOfRange = errors.New("integer is out of range")
	errNegativeUnsigned  = errors.New("unsigned integer is negative")
)

// checkIntegerMinimal returns an error if an integer is stored using
// more bytes than necessary.
func checkIntegerMinimal(b []byte) error {
	switch len(b) {
	case 0:
		return nil
	case 1:
		if b[0] == 0 {
			// Zero is stored as zero bytes.
			return errIntegerNotMinimal
		}
		return nil
	default:
		last, previous := b[len(b)-1], b[len(b)-2]
		if (last == 0x00 && previous < 0x80) || (last == 0xff && previous >= 0x80) {
			return errIntegerNotMinimal
		}
		return nil
	}
}

// ValidateInt validates the encoding of a signed integer of a given
// number of bits.
func ValidateInt(b []byte, bitSize int) error {
	if err := checkIntegerMinimal(b); err != nil {
		return err
	}
	return ValidatePackedInt(b, bitSize)
}

// ValidatePackedInt validates that a value contained in a packed list
// is a signed integer of a given number of bits. Unlike ValidateInt(),
// it permits the value to be wider than necessary, as all values in a
// packed list have the same width.
func ValidatePackedInt(b []byte, bitSize int) error {
	if len(b) > 8 {
		return errIntegerOutOfRange
	}
	if v := DecodeInt(b); bitSize < 64 && (v < -1<<(bitSize-1) || v >= 1<<(bitSize-1)) {
		return errIntegerOutOfRange
	}
	return nil
}

// ValidateUint validates the encoding of an unsigned integer of a
// given number of bits.
func ValidateUint(b []byte, bitSize int) error {
	if err := checkIntegerMinimal(b); err != nil {
		return err
	}
	return ValidatePackedUint(b, bitSize)
}

// ValidatePackedUint validates that a value contained in a packed list
// is an unsigned integer of a given number of bits.
func ValidatePackedUint(b []byte, bitSize int) error {
	if len(b) > maximumIntegerSizeBytes {
		return errIntegerOutOfRange
	}
	if len(b) > 0 && b[len(b)-1] >= 0x80 {
		return errNegativeUnsigned
	}
	if len(b) == maximumIntegerSizeBytes && (bitSize < 64 || b[len(b)-1] != 0) {
		return errIntegerOutOfRange
	}
	if v := DecodeUint(b); bitSize < 64 && v >= 1<<bitSize {
		return errIntegerOutOfRange
	}
	return nil
}

// AppendBool appends a boolean to a byte slice.
func AppendBool(dst []byte, v bool) []byte {
	if v {
		return append(dst, 1)
	}
	return dst
}

// SizeBool returns the number of bytes needed to store a boolean.
func SizeBool(v bool) int {
	if v {
		return 1
	}
	return 0
}

// DecodeBool decodes a validated boolean.
func DecodeBool(b []byte) bool {
	return len(b) > 0
}

// ValidateBool validates the encoding of a boolean.
func ValidateBool(b []byte) error {
	if len(b) == 0 || (len(b) == 1 && b[0] == 1) {
		return nil
	}
	return errors.New("boolean must be stored as zero bytes or 01")
}

// Floating point values are stored as IEEE 754 double precision values
// in big endian byte order, with trailing zero bytes removed. As the
// significand is stored last, values that don't use all of the bits of
// their significand (e.g., 1.0, 0.5, 100.0) are stored using fewer
// bytes. Zero is stored as zero bytes.
//
// Values of fields of type float are widened to double precision before
// being stored. This permits fields to switch between float and double,
// without affecting values that both types can represent. Widening a
// single precision value yields a value of at most 5 bytes.

const float64SignificandBits = 52

// WidenFloat32 converts a single precision floating point value to
// double precision. Unlike a regular conversion, it retains the payload
// of NaNs, meaning that the conversion can be reversed using
// NarrowFloat64().
func WidenFloat32(v float32) float64 {
	b := math.Float32bits(v)
	if b&0x7f800000 == 0x7f800000 && b&0x007fffff != 0 {
		return math.Float64frombits(uint64(b&0x80000000)<<32 | 0x7ff<<float64SignificandBits | uint64(b&0x007fffff)<<29)
	}
	return float64(v)
}

// NarrowFloat64 converts a double precision floating point value that
// was obtained through WidenFloat32() back to single precision.
func NarrowFloat64(v float64) float32 {
	if math.IsNaN(v) {
		b := math.Float64bits(v)
		return math.Float32frombits(uint32(b>>32)&0x80000000 | 0x7f800000 | uint32(b>>29)&0x007fffff)
	}
	return float32(v)
}

// SizeFloat returns the number of bytes needed to store a floating
// point value.
func SizeFloat(v float64) int {
	b := math.Float64bits(v)
	if b == 0 {
		return 0
	}
	return 8 - bits.TrailingZeros64(b)/8
}

// AppendFloat appends a floating point value to a byte slice.
func AppendFloat(dst []byte, v float64) []byte {
	return AppendPaddedFloat(dst, v, SizeFloat(v))
}

// AppendPaddedFloat appends a floating point value to a byte slice,
// padded with trailing zero bytes to a given width. It is used to
// store values in packed lists, in which all values have the same
// width.
func AppendPaddedFloat(dst []byte, v float64, sizeBytes int) []byte {
	b := math.Float64bits(v)
	for i := range sizeBytes {
		dst = append(dst, byte(b>>(56-8*i)))
	}
	return dst
}

// DecodeFloat decodes a validated floating point value.
func DecodeFloat(b []byte) float64 {
	var v uint64
	for i, c := range b {
		v |= uint64(c) << (56 - 8*i)
	}
	return math.Float64frombits(v)
}

var (
	errFloatNotMinimal    = errors.New("floating point value is not encoded using the fewest bytes possible")
	errNotSinglePrecision = errors.New("floating point value cannot be represented as a single precision value")
)

// ValidateFloat validates the encoding of a floating point value of a
// given number of bits.
func ValidateFloat(b []byte, bitSize int) error {
	if len(b) > 0 && b[len(b)-1] == 0 {
		return errFloatNotMinimal
	}
	return ValidatePackedFloat(b, bitSize)
}

// ValidatePackedFloat validates that a value contained in a packed list
// is a floating point value of a given number of bits. Unlike
// ValidateFloat(), it permits the value to have trailing zero bytes,
// as all values in a packed list have the same width.
func ValidatePackedFloat(b []byte, bitSize int) error {
	if len(b) > 8 {
		return errors.New("floating point value is more than 8 bytes in size")
	}
	if bitSize == 32 {
		// The value must have been obtained by widening a
		// single precision value.
		v := DecodeFloat(b)
		if math.IsNaN(v) {
			if math.Float64bits(v)&(1<<29-1) != 0 {
				return errNotSinglePrecision
			}
		} else if float64(float32(v)) != v {
			return errNotSinglePrecision
		}
	}
	return nil
}

// isMinimalPackedFloat returns whether a floating point value contained
// in a packed list cannot be stored using one byte less.
func isMinimalPackedFloat(b []byte) bool {
	return len(b) == 0 || b[len(b)-1] != 0
}

// ValidateUTF8 validates that a string field contains valid UTF-8.
func ValidateUTF8(b []byte) error {
	if !utf8.Valid(b) {
		return errInvalidUTF8
	}
	return nil
}

// ErrImplicitZeroPresent is returned when a field without explicit
// presence is present, while holding its zero value. Such fields must
// be omitted instead.
var ErrImplicitZeroPresent = errors.New("field holds its zero value, meaning it must be omitted")

// AppendFixed appends a fixed width unsigned integer to a byte slice.
// Fields of type fixed32, fixed64, sfixed32 and sfixed64 are stored as
// little endian integers using exactly 4 or 8 bytes, or as zero bytes
// if their value is zero. This permits indices of links to be patched
// in place.
func AppendFixed(dst []byte, v uint64, sizeBytes int) []byte {
	if v == 0 {
		return dst
	}
	return AppendPaddedUint(dst, v, sizeBytes)
}

// SizeFixed returns the number of bytes needed to store a fixed width
// integer.
func SizeFixed(v uint64, sizeBytes int) int {
	if v == 0 {
		return 0
	}
	return sizeBytes
}

// DecodeFixed decodes a validated fixed width integer.
func DecodeFixed(b []byte) uint64 {
	var v uint64
	for i, c := range b {
		v |= uint64(c) << (8 * i)
	}
	return v
}

// ValidateFixed validates the encoding of a fixed width integer of a
// given size in bytes.
func ValidateFixed(b []byte, sizeBytes int) error {
	if len(b) == 0 {
		return nil
	}
	if len(b) != sizeBytes {
		return fmt.Errorf("fixed width integer must be stored as zero or %d bytes", sizeBytes)
	}
	for _, c := range b {
		if c != 0 {
			return nil
		}
	}
	return errors.New("fixed width integer with value zero must be stored as zero bytes")
}
