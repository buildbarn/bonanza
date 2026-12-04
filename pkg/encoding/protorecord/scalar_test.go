package protorecord_test

import (
	"math"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"

	"github.com/stretchr/testify/require"
)

func TestScalar(t *testing.T) {
	t.Run("Int", func(t *testing.T) {
		for _, tc := range []struct {
			value    int64
			expected []byte
		}{
			{0, nil},
			{1, []byte{0x01}},
			{-1, []byte{0xff}},
			{127, []byte{0x7f}},
			{128, []byte{0x80, 0x00}},
			{-128, []byte{0x80}},
			{-129, []byte{0x7f, 0xff}},
			{255, []byte{0xff, 0x00}},
			{math.MaxInt64, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x7f}},
			{math.MinInt64, []byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x80}},
		} {
			data := protorecord.AppendInt(nil, tc.value)
			require.Equal(t, tc.expected, data, "Value %d", tc.value)
			require.Equal(t, len(tc.expected), protorecord.SizeInt(tc.value))
			require.NoError(t, protorecord.ValidateInt(data, 64))
			require.Equal(t, tc.value, protorecord.DecodeInt(data))
		}
	})

	t.Run("Uint", func(t *testing.T) {
		for _, tc := range []struct {
			value    uint64
			expected []byte
		}{
			{0, nil},
			{1, []byte{0x01}},
			{127, []byte{0x7f}},
			// Values are stored as if they were signed, so
			// that the encoding doesn't depend on the type.
			{255, []byte{0xff, 0x00}},
			{math.MaxUint64, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00}},
		} {
			data := protorecord.AppendUint(nil, tc.value)
			require.Equal(t, tc.expected, data, "Value %d", tc.value)
			require.Equal(t, len(tc.expected), protorecord.SizeUint(tc.value))
			require.NoError(t, protorecord.ValidateUint(data, 64))
			require.Equal(t, tc.value, protorecord.DecodeUint(data))
		}

		// Signed and unsigned values are interchangeable.
		require.Equal(t, protorecord.AppendInt(nil, 255), protorecord.AppendUint(nil, 255))
	})

	t.Run("InvalidIntegers", func(t *testing.T) {
		// Zero must be stored as zero bytes.
		require.Error(t, protorecord.ValidateInt([]byte{0x00}, 64))
		// Redundant sign bytes.
		require.Error(t, protorecord.ValidateInt([]byte{0x01, 0x00}, 64))
		require.Error(t, protorecord.ValidateInt([]byte{0xff, 0xff}, 64))
		// Out of range for 32-bit fields.
		require.Error(t, protorecord.ValidateInt(protorecord.AppendInt(nil, math.MaxInt32+1), 32))
		require.NoError(t, protorecord.ValidateInt(protorecord.AppendInt(nil, math.MinInt32), 32))
		require.Error(t, protorecord.ValidateUint(protorecord.AppendUint(nil, math.MaxUint32+1), 32))
		require.NoError(t, protorecord.ValidateUint(protorecord.AppendUint(nil, math.MaxUint32), 32))
		// Negative values in unsigned fields.
		require.Error(t, protorecord.ValidateUint([]byte{0xff}, 64))
		// Signed values don't support nine bytes.
		require.Error(t, protorecord.ValidateInt(protorecord.AppendUint(nil, math.MaxUint64), 64))
	})

	t.Run("Bool", func(t *testing.T) {
		require.Equal(t, []byte{0x02}, protorecord.AppendBool(nil, false))
		require.Equal(t, []byte{0x03}, protorecord.AppendBool(nil, true))
		require.Equal(t, 1, protorecord.SizeBool(false))
		require.Equal(t, 1, protorecord.SizeBool(true))
		// Absent fields are false.
		require.False(t, protorecord.DecodeLastBool(nil))
		require.False(t, protorecord.DecodeLastBool([]byte{0x02}))
		require.True(t, protorecord.DecodeLastBool([]byte{0x03}))
		// Multiple values stored as a bitmask, of which the
		// last one is used.
		require.False(t, protorecord.DecodeLastBool([]byte{0x05}))
		require.True(t, protorecord.DecodeLastBool([]byte{0x0d}))
		require.True(t, protorecord.DecodeLastBool([]byte{0x00, 0x03}))
	})

	t.Run("Float", func(t *testing.T) {
		// Values are stored in big endian byte order, with
		// trailing zero bytes removed.
		require.Empty(t, protorecord.AppendFloat(nil, 0))
		require.Equal(t, []byte{0x80}, protorecord.AppendFloat(nil, math.Copysign(0, -1)))
		require.Equal(t, []byte{0x3f, 0xf0}, protorecord.AppendFloat(nil, 1))
		require.Equal(t, []byte{0x40, 0x59}, protorecord.AppendFloat(nil, 100))
		require.Equal(t, []byte{0x3f, 0xb9, 0x99, 0x99, 0x99, 0x99, 0x99, 0x9a}, protorecord.AppendFloat(nil, 0.1))
		for _, v := range []float64{0, 1, -2.25, 0.1, math.Inf(-1), math.MaxFloat64, math.SmallestNonzeroFloat64, math.Float64frombits(0x7ff0000000000123)} {
			data := protorecord.AppendFloat(nil, v)
			require.Len(t, data, protorecord.SizeFloat(v))
			require.NoError(t, protorecord.ValidateFloat(data, 64))
			require.Equal(t, math.Float64bits(v), math.Float64bits(protorecord.DecodeFloat(data)))
		}
		require.Equal(t, 0.0, protorecord.DecodeFloat(nil))

		require.Error(t, protorecord.ValidateFloat([]byte{0x3f, 0xf0, 0x00}, 64))
		require.NoError(t, protorecord.ValidatePackedFloat([]byte{0x3f, 0xf0, 0x00}, 64))
		require.Error(t, protorecord.ValidateFloat(make([]byte, 9), 64))
	})

	t.Run("Float32", func(t *testing.T) {
		// Single precision values are widened to double
		// precision, so that fields can switch between float
		// and double. This conversion is lossless, even for
		// NaNs, and yields values of at most 5 bytes.
		for _, v := range []float32{0, 1.5, -0.1, math.MaxFloat32, math.SmallestNonzeroFloat32, float32(math.Inf(1)), math.Float32frombits(0x7f800123), math.Float32frombits(0xffc00001)} {
			widened := protorecord.WidenFloat32(v)
			data := protorecord.AppendFloat(nil, widened)
			require.LessOrEqual(t, len(data), 5)
			require.NoError(t, protorecord.ValidateFloat(data, 32))
			require.Equal(t, math.Float32bits(v), math.Float32bits(protorecord.NarrowFloat64(protorecord.DecodeFloat(data))))
		}
		require.Equal(t, 1.5, protorecord.DecodeFloat(protorecord.AppendFloat(nil, protorecord.WidenFloat32(1.5))))

		// Values that cannot be represented as single precision
		// values are rejected.
		require.Error(t, protorecord.ValidateFloat(protorecord.AppendFloat(nil, 0.1), 32))
		require.Error(t, protorecord.ValidateFloat(protorecord.AppendFloat(nil, math.MaxFloat64), 32))
		require.Error(t, protorecord.ValidateFloat(protorecord.AppendFloat(nil, math.Float64frombits(0x7ff0000000000001)), 32))
	})
}

func TestPackedList(t *testing.T) {
	t.Run("Ints", func(t *testing.T) {
		values := []int64{1, -1, 300, 0}
		data := protorecord.AppendPackedInts(nil, values)
		// A stride of 2, followed by four 2-byte values.
		require.Equal(t, []byte{0x02, 0x01, 0x00, 0xff, 0xff, 0x2c, 0x01, 0x00, 0x00}, data)

		p, err := protorecord.ParsePacked(mustNewRegion(data), 0)
		require.NoError(t, err)
		require.Equal(t, 4, p.Len())
		for i, v := range values {
			require.NoError(t, protorecord.ValidatePackedInt(p.At(i), 64))
			require.Equal(t, v, protorecord.DecodeInt(p.At(i)))
		}
	})

	t.Run("Zeros", func(t *testing.T) {
		// Values take at least one byte, even if they are zero.
		// This ensures that the number of values is bounded by
		// the size of the list.
		data := protorecord.AppendPackedInts(nil, []int64{0, 0, 0})
		require.Equal(t, []byte{0x01, 0x00, 0x00, 0x00}, data)

		p, err := protorecord.ParsePacked(mustNewRegion(data), 0)
		require.NoError(t, err)
		require.Equal(t, 3, p.Len())
		require.Equal(t, int64(0), protorecord.DecodeInt(p.At(2)))

		// Lists of more than 128 zeros used to be encoded
		// incorrectly, as their number did not fit in the
		// header.
		for _, n := range []int{128, 129, 200} {
			data := protorecord.AppendPackedInts(nil, make([]int64, n))
			require.Len(t, data, n+1)
			p, err := protorecord.ParsePacked(mustNewRegion(data), 0)
			require.NoError(t, err)
			require.Equal(t, n, p.Len())
		}
	})

	t.Run("Uints", func(t *testing.T) {
		values := []uint64{0, 1, math.MaxUint64}
		data := protorecord.AppendPackedUints(nil, values)
		p, err := protorecord.ParsePacked(mustNewRegion(data), 0)
		require.NoError(t, err)
		for i, v := range values {
			require.NoError(t, protorecord.ValidatePackedUint(p.At(i), 64))
			require.Equal(t, v, protorecord.DecodeUint(p.At(i)))
		}
	})

	t.Run("Fixed", func(t *testing.T) {
		data := protorecord.AppendPackedFixed(nil, []uint64{1, 2}, 4)
		require.Equal(t, []byte{0x04, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}, data)

		_, err := protorecord.ParsePacked(mustNewRegion(data), 4)
		require.NoError(t, err)
		_, err = protorecord.ParsePacked(mustNewRegion(data), 8)
		require.Error(t, err)
	})

	t.Run("Floats", func(t *testing.T) {
		// Floating point values are padded with trailing zero
		// bytes to the width of the widest value.
		values := []float64{1, 0.5, 2.5, 0}
		data := protorecord.AppendPackedHeader(nil, len(values), 2, false)
		for _, v := range values {
			data = protorecord.AppendPaddedFloat(data, v, 2)
		}
		require.Equal(t, []byte{0x02, 0x3f, 0xf0, 0x3f, 0xe0, 0x40, 0x04, 0x00, 0x00}, data)

		p, err := protorecord.ParsePacked(mustNewRegion(data), protorecord.PackedWidthFloat)
		require.NoError(t, err)
		for i, v := range values {
			require.NoError(t, protorecord.ValidatePackedFloat(p.At(i), 64))
			require.Equal(t, v, protorecord.DecodeFloat(p.At(i)))
		}

		// Values wider than necessary.
		_, err = protorecord.ParsePacked(mustNewRegion([]byte{0x03, 0x3f, 0xf0, 0x00, 0x3f, 0xe0, 0x00}), protorecord.PackedWidthFloat)
		require.Error(t, err)
	})

	t.Run("Links", func(t *testing.T) {
		data := protorecord.AppendPackedLinks(nil, []uint32{1, 2})
		// A stride of zero indicates that the values are links.
		require.Equal(t, []byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}, data)
		require.NoError(t, protorecord.ValidateLinkField(mustNewRegion(data), protorecord.FieldLayoutPackedScalarsOrLinks, protorecord.UnknownLinkTableSize))
		links := protorecord.NewValidatedPackedLinks(mustNewRegion(data))
		require.Equal(t, 2, links.Len())
		require.Equal(t, []byte{0x02, 0x00, 0x00, 0x00}, links.At(1).Raw())
	})

	t.Run("Invalid", func(t *testing.T) {
		// Values wider than necessary.
		_, err := protorecord.ParsePacked(mustNewRegion([]byte{0x02, 0x01, 0x00, 0x02, 0x00}), 0)
		require.Error(t, err)
		_, err = protorecord.ParsePacked(mustNewRegion([]byte{0x02, 0x00, 0x00, 0x00, 0x00}), 0)
		require.Error(t, err)
		// Size not divisible by the stride.
		_, err = protorecord.ParsePacked(mustNewRegion([]byte{0x02, 0x01, 0x02, 0x03}), 0)
		require.Error(t, err)
		// A header without any values.
		_, err = protorecord.ParsePacked(mustNewRegion([]byte{0x01}), 0)
		require.Error(t, err)
		// Scalar values having stride zero, which is used for
		// links.
		_, err = protorecord.ParsePacked(mustNewRegion([]byte{0x00, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}), 4)
		require.Error(t, err)
		// Links not having stride zero.
		require.Error(t, protorecord.ValidateFieldElements(mustNewRegion([]byte{0x04, 0x01, 0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}), protorecord.FieldLayoutPackedScalarsOrLinks, acceptLinks))
	})
}

// acceptLinks is a function for validating elements of fields that
// accepts all elements that are flagged as containing links.
func acceptLinks(_ int, _ protorecord.Region, hasLinks bool) error {
	if !hasLinks {
		return protorecord.ErrLinkFlagMismatch
	}
	return nil
}
