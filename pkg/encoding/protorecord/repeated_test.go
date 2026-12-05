package protorecord_test

import (
	"testing"
	"unsafe"

	"bonanza.build/pkg/encoding/protorecord"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// requireCachedSlice checks that ToSlice() returns the expected values,
// and that repeated calls return the same slice, which has no spare
// capacity.
func requireCachedSlice[T any](t *testing.T, expected []T, toSlice func() []T) {
	t.Helper()
	first := toSlice()
	require.Equal(t, expected, first)
	require.Equal(t, len(first), cap(first))
	require.Same(t, unsafe.SliceData(first), unsafe.SliceData(toSlice()))
}

func TestToSliceCaching(t *testing.T) {
	for name, count := range map[string]int{
		// Repeated fields holding a single value are stored as
		// if the field were singular.
		"Single": 1,
		"List":   2,
	} {
		t.Run(name, func(t *testing.T) {
			bools := []bool{true, false}[:count]
			ints := []int32{1, -300}[:count]
			doubles := []float64{1.5, 0.1}[:count]
			strings := []string{"hello", "world"}[:count]
			bytes := [][]byte{[]byte("foo"), []byte("bar")}[:count]
			children := make([]protorecord.Built[testmessages_pb.NestedView], 0, count)
			for _, s := range strings {
				children = append(children, (&testmessages_pb.NestedBuilder{}).SetText(s).Build())
			}
			data := util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).
				SetRepeatedScalars((&testmessages_pb.RepeatedScalarsBuilder{}).
					SetBool(protorecord.BuildRepeatedBool(bools...)).
					SetInt32(protorecord.BuildRepeatedInt(ints...)).
					SetDouble(protorecord.BuildRepeatedFloat(doubles...)).
					SetString_(protorecord.BuildRepeatedString(strings...)).
					SetBytes(protorecord.BuildRepeatedBytes(bytes...)).
					Build()).
				SetChildren(protorecord.BuildRepeatedMessage(children...)).
				Build()))

			m, err := protorecord.Parse[testmessages_pb.NestedView](data, 0)
			require.NoError(t, err)
			repeatedScalars := m.GetRepeatedScalars()
			requireCachedSlice(t, bools, repeatedScalars.GetBool().ToSlice)
			requireCachedSlice(t, ints, repeatedScalars.GetInt32().ToSlice)
			requireCachedSlice(t, doubles, repeatedScalars.GetDouble().ToSlice)
			requireCachedSlice(t, strings, repeatedScalars.GetString_().ToSlice)
			requireCachedSlice(t, bytes, repeatedScalars.GetBytes().ToSlice)

			childrenSlice := m.GetChildren().ToSlice()
			require.Len(t, childrenSlice, count)
			for i, child := range childrenSlice {
				require.Equal(t, strings[i], child.GetText())
			}
			require.Equal(t, len(childrenSlice), cap(childrenSlice))
			require.Same(t, unsafe.SliceData(childrenSlice), unsafe.SliceData(m.GetChildren().ToSlice()))

			// Slices are cached per buffer. Parsing the same
			// data again yields a new buffer.
			m2, err := protorecord.Parse[testmessages_pb.NestedView](data, 0)
			require.NoError(t, err)
			require.NotSame(t, unsafe.SliceData(repeatedScalars.GetString_().ToSlice()), unsafe.SliceData(m2.GetRepeatedScalars().GetString_().ToSlice()))
		})
	}

	t.Run("Empty", func(t *testing.T) {
		m, err := protorecord.Parse[testmessages_pb.NestedView](nil, 0)
		require.NoError(t, err)
		require.Nil(t, m.GetRepeatedScalars().GetInt32().ToSlice())
		require.Nil(t, m.GetRepeatedScalars().GetString_().ToSlice())
		require.Nil(t, m.GetChildren().ToSlice())
	})
}
