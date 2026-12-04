package protorecord_test

import (
	"math"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"
)

func TestPacked(t *testing.T) {
	parse := func(t *testing.T, b *testmessages_pb.RepeatedScalarsBuilder) testmessages_pb.RepeatedScalarsView {
		v, err := protorecord.Parse[testmessages_pb.RepeatedScalarsView](b.Build().Marshal(), protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		return v
	}

	t.Run("RoundTrip", func(t *testing.T) {
		// Lists holding a single value are stored as if the
		// field were singular, which uses a different encoding
		// for zero values. Test both single values and lists of
		// values, including zeros.
		for _, n := range []int{1, 2, 3} {
			bools := []bool{false, true, true}[:n]
			int32s := []int32{0, -1, math.MaxInt32}[:n]
			int64s := []int64{0, math.MinInt64, 300}[:n]
			uint32s := []uint32{0, 1, math.MaxUint32}[:n]
			uint64s := []uint64{0, math.MaxUint64, 255}[:n]
			floats := []float32{0, -1.5, float32(math.Inf(1))}[:n]
			doubles := []float64{0, math.Pi, -0.0}[:n]
			colors := []testmessages_pb.Color{0, testmessages_pb.Color(2), testmessages_pb.Color(-1)}[:n]

			v := parse(t, (&testmessages_pb.RepeatedScalarsBuilder{}).
				SetBool(protorecord.BuildRepeatedBool(bools...)).
				SetInt32(protorecord.BuildRepeatedInt[int32](int32s...)).
				SetSint32(protorecord.BuildRepeatedInt[int32](int32s...)).
				SetInt64(protorecord.BuildRepeatedInt[int64](int64s...)).
				SetSint64(protorecord.BuildRepeatedInt[int64](int64s...)).
				SetUint32(protorecord.BuildRepeatedInt[uint32](uint32s...)).
				SetUint64(protorecord.BuildRepeatedInt[uint64](uint64s...)).
				SetFixed32(protorecord.BuildRepeatedInt[uint32](uint32s...)).
				SetSfixed32(protorecord.BuildRepeatedInt[int32](int32s...)).
				SetFixed64(protorecord.BuildRepeatedInt[uint64](uint64s...)).
				SetSfixed64(protorecord.BuildRepeatedInt[int64](int64s...)).
				SetFloat(protorecord.BuildRepeatedFloat[float32](floats...)).
				SetDouble(protorecord.BuildRepeatedFloat[float64](doubles...)).
				SetColor(protorecord.BuildRepeatedInt[testmessages_pb.Color](colors...)))

			require.Equal(t, bools, v.GetBool().ToSlice())
			require.Equal(t, int32s, v.GetInt32().ToSlice())
			require.Equal(t, int32s, v.GetSint32().ToSlice())
			require.Equal(t, int64s, v.GetInt64().ToSlice())
			require.Equal(t, int64s, v.GetSint64().ToSlice())
			require.Equal(t, uint32s, v.GetUint32().ToSlice())
			require.Equal(t, uint64s, v.GetUint64().ToSlice())
			require.Equal(t, uint32s, v.GetFixed32().ToSlice())
			require.Equal(t, int32s, v.GetSfixed32().ToSlice())
			require.Equal(t, uint64s, v.GetFixed64().ToSlice())
			require.Equal(t, int64s, v.GetSfixed64().ToSlice())
			require.Equal(t, floats, v.GetFloat().ToSlice())
			require.Equal(t, doubles, v.GetDouble().ToSlice())
			require.Equal(t, colors, v.GetColor().ToSlice())

			// Copying the fields to another message should
			// yield an identical message.
			copied := (&testmessages_pb.RepeatedScalarsBuilder{}).
				SetBool(protorecordtest.EmbedWithSameLinks(v.GetBool())).
				SetInt32(protorecordtest.EmbedWithSameLinks(v.GetInt32())).
				SetSint32(protorecordtest.EmbedWithSameLinks(v.GetSint32())).
				SetInt64(protorecordtest.EmbedWithSameLinks(v.GetInt64())).
				SetSint64(protorecordtest.EmbedWithSameLinks(v.GetSint64())).
				SetUint32(protorecordtest.EmbedWithSameLinks(v.GetUint32())).
				SetUint64(protorecordtest.EmbedWithSameLinks(v.GetUint64())).
				SetFixed32(protorecordtest.EmbedWithSameLinks(v.GetFixed32())).
				SetSfixed32(protorecordtest.EmbedWithSameLinks(v.GetSfixed32())).
				SetFixed64(protorecordtest.EmbedWithSameLinks(v.GetFixed64())).
				SetSfixed64(protorecordtest.EmbedWithSameLinks(v.GetSfixed64())).
				SetFloat(protorecordtest.EmbedWithSameLinks(v.GetFloat())).
				SetDouble(protorecordtest.EmbedWithSameLinks(v.GetDouble())).
				SetColor(protorecordtest.EmbedWithSameLinks(v.GetColor()))
			require.Equal(t, v.Raw(), copied.Build().Marshal())

			// Lists copied from fields always use the
			// packed layout when marshaled on their own.
			require.Equal(t, protorecord.BuildRepeatedInt[uint32](uint32s...).Marshal(), protorecordtest.EmbedWithSameLinks(v.GetFixed32()).Marshal())
			require.Equal(t, protorecord.BuildRepeatedInt[int64](int64s...).Marshal(), protorecordtest.EmbedWithSameLinks(v.GetSfixed64()).Marshal())
			require.Equal(t, protorecord.BuildRepeatedInt[int64](int64s...).Marshal(), protorecordtest.EmbedWithSameLinks(v.GetInt64()).Marshal())
			require.Equal(t, protorecord.BuildRepeatedFloat[float64](doubles...).Marshal(), protorecordtest.EmbedWithSameLinks(v.GetDouble()).Marshal())
		}
	})

	t.Run("Empty", func(t *testing.T) {
		// Building an empty list yields an unset value, meaning
		// that the field is cleared.
		require.False(t, protorecord.BuildRepeatedInt[uint32]().IsSet())
		v := parse(t, (&testmessages_pb.RepeatedScalarsBuilder{}).
			SetUint32(protorecord.BuildRepeatedInt[uint32](1, 2)).
			SetUint32(protorecord.BuildRepeatedInt[uint32]()))
		require.Empty(t, v.Raw())
		require.True(t, v.GetUint32().IsEmpty())
		require.False(t, v.GetUint32().IsSet())
		require.Nil(t, v.GetUint32().ToSlice())
		require.False(t, protorecordtest.EmbedWithSameLinks(v.GetUint32()).IsSet())
	})

	t.Run("ToView", func(t *testing.T) {
		// Lists that are not stored in a field always use the
		// packed layout, even if they only hold a single value.
		for _, values := range [][]uint32{{0}, {7}, {1, 300, 70000}} {
			p := protorecord.ToView(protorecord.BuildRepeatedInt[uint32](values...))
			require.Equal(t, len(values), p.Len())
			require.Equal(t, values, p.ToSlice())

			// Storing such a list in a field should convert
			// lists holding a single value to the encoding
			// of a singular field.
			v := parse(t, (&testmessages_pb.RepeatedScalarsBuilder{}).
				SetFixed32(protorecordtest.EmbedWithSameLinks(p)))
			require.Equal(t, values, v.GetFixed32().ToSlice())
			require.Equal(
				t,
				(&testmessages_pb.RepeatedScalarsBuilder{}).
					SetFixed32(protorecord.BuildRepeatedInt[uint32](values...)).Build().Marshal(),
				v.Raw(),
			)
		}
	})
}

func TestRepeatedBool(t *testing.T) {
	t.Run("Encoding", func(t *testing.T) {
		// Fields holding a single value store it as if the
		// field were singular. Fields holding two or more
		// values store them as a bitmask, followed by a set bit
		// indicating the number of values.
		for _, tc := range []struct {
			values   []bool
			expected []byte
		}{
			{[]bool{false}, []byte{0x02}},
			{[]bool{true}, []byte{0x03}},
			{[]bool{false, false}, []byte{0x04}},
			{[]bool{true, false, true}, []byte{0x0d}},
			{[]bool{true, true, true, true, true, true, true, false}, []byte{0x7f, 0x01}},
			{[]bool{false, false, false, false, false, false, false, false, true}, []byte{0x00, 0x03}},
		} {
			v, err := protorecord.Parse[testmessages_pb.RepeatedScalarsView]((&testmessages_pb.RepeatedScalarsBuilder{}).
				SetBool(protorecord.BuildRepeatedBool(tc.values...)).Build().Marshal(), protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			require.Equal(t, tc.values, v.GetBool().ToSlice())
			payload, layout, ok := protorecord.GetRecordFieldWithLayout(v.Region(), 1)
			require.True(t, ok)
			require.Equal(t, protorecord.FieldLayoutValueWithoutLinks, layout)
			require.Equal(t, tc.expected, payload.Raw())
		}

		// Lists that are not stored in a field are encoded
		// identically.
		require.Equal(t, []byte{0x02}, protorecord.BuildRepeatedBool(false).Marshal())
		require.Equal(t, []byte{0x03}, protorecord.BuildRepeatedBool(true).Marshal())
	})

	t.Run("ToView", func(t *testing.T) {
		for _, values := range [][]bool{{false}, {true}, {true, false}, {false, true, false, true, false, true, false, true, true}} {
			p := protorecord.ToView(protorecord.BuildRepeatedBool(values...))
			require.Equal(t, values, p.ToSlice())

			// Storing such a list in a field should yield
			// the same encoding as building the field.
			v, err := protorecord.Parse[testmessages_pb.RepeatedScalarsView]((&testmessages_pb.RepeatedScalarsBuilder{}).
				SetBool(protorecordtest.EmbedWithSameLinks(p)).Build().Marshal(), protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			require.Equal(t, values, v.GetBool().ToSlice())
			require.Equal(
				t,
				(&testmessages_pb.RepeatedScalarsBuilder{}).
					SetBool(protorecord.BuildRepeatedBool(values...)).Build().Marshal(),
				v.Raw(),
			)

			// Copying the field to another message, and
			// marshaling the list on its own, should yield
			// identical results.
			require.Equal(t, protorecord.BuildRepeatedBool(values...).Marshal(), protorecordtest.EmbedWithSameLinks(v.GetBool()).Marshal())
		}
	})

	t.Run("SingularCompatibility", func(t *testing.T) {
		// Fields can be changed from singular to repeated, and
		// vice versa. Singular fields use the last value.
		for _, values := range [][]bool{{true}, {true, false}, {false, true}, {false, false, false, false, false, false, false, false, true}} {
			scalars, err := protorecord.Parse[testmessages_pb.ScalarsView]((&testmessages_pb.RepeatedScalarsBuilder{}).
				SetBool(protorecord.BuildRepeatedBool(values...)).Build().Marshal(), protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			require.Equal(t, values[len(values)-1], scalars.GetBool())
		}
		repeated, err := protorecord.Parse[testmessages_pb.RepeatedScalarsView]((&testmessages_pb.ScalarsBuilder{}).
			SetBool(true).Build().Marshal(), protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, []bool{true}, repeated.GetBool().ToSlice())
	})

	t.Run("Invalid", func(t *testing.T) {
		for _, payload := range [][]byte{
			// Missing the bit indicating the number of
			// values.
			{0x00},
			{0x05, 0x00},
			// Empty bitmasks, as fields holding no values
			// must be omitted.
			{},
			{0x01},
		} {
			require.Error(t, protorecord.ValidateBoolField(payload, protorecord.FieldLayoutValueWithoutLinks))
		}
		require.Error(t, protorecord.ValidateBoolField([]byte{0x05}, protorecord.FieldLayoutPackedScalarsOrLinks))
		require.NoError(t, protorecord.ValidateBoolField([]byte{0x02}, protorecord.FieldLayoutValueWithoutLinks))
		require.NoError(t, protorecord.ValidateBoolField([]byte{0x03}, protorecord.FieldLayoutValueWithoutLinks))
		require.NoError(t, protorecord.ValidateBoolField([]byte{0x05}, protorecord.FieldLayoutValueWithoutLinks))
	})
}

func TestRepeatedSingleZeroAsSingular(t *testing.T) {
	// A repeated field holding a single zero value is stored as if
	// the field were singular, meaning it is present while holding
	// its zero value. Fields with implicit presence should accept
	// this, so that fields can be changed from repeated to singular.
	data := (&testmessages_pb.RepeatedScalarsBuilder{}).
		SetBool(protorecord.BuildRepeatedBool(false)).
		SetInt32(protorecord.BuildRepeatedInt[int32](0)).
		SetSint32(protorecord.BuildRepeatedInt[int32](0)).
		SetInt64(protorecord.BuildRepeatedInt[int64](0)).
		SetSint64(protorecord.BuildRepeatedInt[int64](0)).
		SetUint32(protorecord.BuildRepeatedInt[uint32](0)).
		SetUint64(protorecord.BuildRepeatedInt[uint64](0)).
		SetFixed32(protorecord.BuildRepeatedInt[uint32](0)).
		SetSfixed32(protorecord.BuildRepeatedInt[int32](0)).
		SetFixed64(protorecord.BuildRepeatedInt[uint64](0)).
		SetSfixed64(protorecord.BuildRepeatedInt[int64](0)).
		SetFloat(protorecord.BuildRepeatedFloat[float32](0)).
		SetDouble(protorecord.BuildRepeatedFloat[float64](0)).
		SetString_(protorecord.BuildRepeatedString("")).
		SetBytes(protorecord.BuildRepeatedBytes([]byte{})).
		SetColor(protorecord.BuildRepeatedInt[testmessages_pb.Color](0)).Build().Marshal()
	require.NotEmpty(t, data)

	v, err := protorecord.Parse[testmessages_pb.ScalarsView](data, protorecord.UnknownLinkTableSize)
	require.NoError(t, err)
	require.False(t, v.GetBool())
	require.Zero(t, v.GetInt32())
	require.Zero(t, v.GetSint32())
	require.Zero(t, v.GetInt64())
	require.Zero(t, v.GetSint64())
	require.Zero(t, v.GetUint32())
	require.Zero(t, v.GetUint64())
	require.Zero(t, v.GetFixed32())
	require.Zero(t, v.GetSfixed32())
	require.Zero(t, v.GetFixed64())
	require.Zero(t, v.GetSfixed64())
	require.Zero(t, v.GetFloat())
	require.Zero(t, v.GetDouble())
	require.Empty(t, v.GetString_())
	require.Empty(t, v.GetBytes())
	require.Zero(t, v.GetColor())
}
