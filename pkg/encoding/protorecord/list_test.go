package protorecord_test

import (
	"bytes"
	"math"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"

	"github.com/stretchr/testify/require"
)

func appendTestList(dst []byte, elements ...[]byte) []byte {
	sizes := make([]int, 0, len(elements))
	for _, element := range elements {
		sizes = append(sizes, len(element))
	}
	return protorecord.AppendList(dst, sizes, protorecord.NoLinks, func(dst []byte, i int) []byte {
		return append(dst, elements[i]...)
	})
}

// listElements validates a list, and returns the elements contained in
// it.
func listElements(b []byte) ([][]byte, error) {
	l, err := protorecord.ParseList(mustNewRegion(b))
	if err != nil {
		return nil, err
	}
	elements := make([][]byte, 0, l.Len())
	for i := range l.Len() {
		elements = append(elements, l.At(i).Raw())
	}
	return elements, nil
}

func TestList(t *testing.T) {
	t.Run("Empty", func(t *testing.T) {
		require.Empty(t, appendTestList(nil))
		require.Equal(t, uint32(0), protorecord.ComputeListSizeBytes(0, 0))

		elements, err := listElements(nil)
		require.NoError(t, err)
		require.Empty(t, elements)
	})

	t.Run("Example", func(t *testing.T) {
		// The worked example from the design document: elements
		// of 5, 0 and 12 bytes are stored with k = 2, followed
		// by the sizes 5 and 5 (the start offsets of the second
		// and third element). All integers are shifted left by
		// one bit, as the lowest bit flags links.
		a := bytes.Repeat([]byte{'a'}, 5)
		c := bytes.Repeat([]byte{'c'}, 12)
		data := appendTestList(nil, a, nil, c)
		require.Equal(t, append([]byte{0x04, 0x0a, 0x0a}, append(append([]byte(nil), a...), c...)...), data)
		require.Equal(t, uint32(20), protorecord.ComputeListSizeBytes(3, 17))

		elements, err := listElements(data)
		require.NoError(t, err)
		require.Equal(t, [][]byte{a, {}, c}, elements)
	})

	t.Run("SingleElement", func(t *testing.T) {
		// A list containing a single element is only prefixed
		// with k = 0.
		data := appendTestList(nil, []byte("hello"))
		require.Equal(t, []byte("\x00hello"), data)
	})

	t.Run("Width", func(t *testing.T) {
		require.Equal(t, 1, protorecord.ListWidthBytes(1))
		require.Equal(t, 1, protorecord.ListWidthBytes(127))
		require.Equal(t, 2, protorecord.ListWidthBytes(128))
		require.Equal(t, 2, protorecord.ListWidthBytes(32767))
		require.Equal(t, 3, protorecord.ListWidthBytes(32768))
		require.Equal(t, 3, protorecord.ListWidthBytes(1<<21))
		require.Equal(t, 4, protorecord.ListWidthBytes(1<<23))
		require.Equal(t, 4, protorecord.ListWidthBytes(1<<31-1))
		if math.MaxInt > math.MaxUint32 {
			// Sizes of 2 GiB and larger can only be provided
			// on platforms where int is 64 bits. Sizes that
			// exceed 4 GiB are clamped.
			for _, sizeBytes := range []uint64{1 << 31, math.MaxUint32, 1 << 40} {
				require.Equal(t, 5, protorecord.ListWidthBytes(int(sizeBytes)))
			}
		}

		// As lists are less than 4 GiB in size, integers in the
		// header are at most 5 bytes wide. A list holding a
		// single element whose size crosses 2^31 bytes switches
		// from 4 to 5 bytes.
		require.Equal(t, uint32(1<<31-1), protorecord.ComputeListSizeBytes(1, 1<<31-5))
		require.Equal(t, uint32(1<<31+1), protorecord.ComputeListSizeBytes(1, 1<<31-4))
		require.Equal(t, uint32(protorecord.TooLargeSizeBytes), protorecord.ComputeListSizeBytes(1, 1<<40))

		// Lists close to the boundary between widths. The width
		// that is used must always be the one a decoder infers
		// from the total size.
		for payloadsSizeBytes := 80; payloadsSizeBytes < 180; payloadsSizeBytes++ {
			for elementsCount := 1; elementsCount <= 40; elementsCount++ {
				elements := make([][]byte, elementsCount)
				elements[0] = make([]byte, payloadsSizeBytes)
				data := appendTestList(nil, elements...)
				require.Len(t, data, int(protorecord.ComputeListSizeBytes(elementsCount, uint64(payloadsSizeBytes))))
				require.Len(t, data, elementsCount*protorecord.ListWidthBytes(len(data))+payloadsSizeBytes)

				parsed, err := listElements(data)
				require.NoError(t, err)
				require.Len(t, parsed, elementsCount)
				require.Len(t, parsed[0], payloadsSizeBytes)
			}
		}
	})

	t.Run("Invalid", func(t *testing.T) {
		for name, data := range map[string][]byte{
			// k = 3 requires at least 4 bytes of header.
			"TooManySizes": {0x06, 0x00, 0x00},
			// The third element starts before the second.
			"Decreasing": {0x04, 0x04, 0x02, 'a', 'b'},
			// The second element starts beyond the payloads.
			"OutOfBounds": {0x02, 0x06, 'a', 'b'},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := listElements(data)
				require.Error(t, err)
			})
		}
	})
}
