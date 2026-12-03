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
