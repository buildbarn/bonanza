package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestRepeated(t *testing.T) {
	// A message containing a repeated message field, where
	// occurrences of the field are interleaved with another field.
	// Each element carries a distinct link index, so that elements
	// can be told apart.
	newElement := func(index uint32) *model_starlark_pb.List_ElementBuilder {
		return (&model_starlark_pb.List_ElementBuilder{}).
			SetParent((&model_starlark_pb.List_Element_ParentBuilder{}).
				SetReference((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference((&model_core_pb.ReferenceBuilder{}).
						SetIndex(index).Build()).Build()).Build())
	}
	var elements []protorecord.Built[model_starlark_pb.List_ElementView]
	for i := uint32(1); i <= 5; i++ {
		elements = append(elements, newElement(i).Build())
	}
	data, err := (&model_starlark_pb.ListBuilder{}).
		SetElements(elements).MarshalBinary()
	require.NoError(t, err)
	list, err := protorecord.Parse[model_starlark_pb.ListView](data, protorecord.UnknownLinkTableSize)
	require.NoError(t, err)

	getIndex := func(element model_starlark_pb.List_ElementView) uint32 {
		return element.GetParent().GetReference().GetReference().GetIndex()
	}
	getIndices := func(r protorecord.Repeated[model_starlark_pb.List_ElementView]) []uint32 {
		var indices []uint32
		for element := range r.Values() {
			indices = append(indices, getIndex(element))
		}
		return indices
	}

	// Lists of elements in the list layout.
	var elementsData [][]byte
	var elementSizes []int
	for _, element := range elements {
		elementData, err := element.MarshalBinary()
		require.NoError(t, err)
		elementsData = append(elementsData, elementData)
		elementSizes = append(elementSizes, len(elementData))
	}
	// All elements contain a link, meaning they are flagged.
	listData := protorecord.AppendList(nil, elementSizes, func(int) bool { return true }, func(dst []byte, i int) []byte {
		return append(dst, elementsData[i]...)
	})
	parseList := func(data []byte) (protorecord.Repeated[model_starlark_pb.List_ElementView], error) {
		return protorecord.NewRepeatedFromList[model_starlark_pb.List_ElementView](
			data,
			func(b []byte) error {
				_, err := protorecord.Parse[model_starlark_pb.List_ElementView](b, protorecord.UnknownLinkTableSize)
				return err
			},
		)
	}

	for name, r := range map[string]protorecord.Repeated[model_starlark_pb.List_ElementView]{
		"Field": list.GetElements(),
		"List":  util.Must(parseList(listData)),
		// Lists of messages that are built, as used by
		// model_core.Unpatch().
		"Built": protorecord.ToView(protorecord.BuildList(elements)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("Access", func(t *testing.T) {
				require.False(t, r.IsEmpty())
				require.Equal(t, 5, r.Len())
				require.Equal(t, []uint32{1, 2, 3, 4, 5}, getIndices(r))
				for i := range 5 {
					require.Equal(t, uint32(i+1), getIndex(r.At(i)))
				}
				for i, element := range r.All() {
					require.Equal(t, uint32(i+1), getIndex(element))
				}
				require.Len(t, r.ToSlice(), 5)
			})

			t.Run("OutOfRange", func(t *testing.T) {
				require.Panics(t, func() { r.At(5) })
			})

			t.Run("MarshalBinary", func(t *testing.T) {
				// Regardless of how the list is stored,
				// MarshalBinary() should yield the list
				// layout.
				marshaled, err := r.MarshalBinary()
				require.NoError(t, err)
				require.Equal(t, listData, marshaled)
			})

			t.Run("Identity", func(t *testing.T) {
				// Copies of the same Repeated share
				// their data, while a Repeated with
				// the same contents stored elsewhere
				// does not. Identities are compared
				// using ==, as require.Equal() would
				// compare the data they point to.
				copied := r
				require.True(t, r.Identity() == copied.Identity())
				require.True(t, r.Identity() != protorecord.NewRepeatedFromSlice(r.ToSlice()).Identity())
				require.True(t, r.Identity() != protorecord.RepeatedIdentity{})
			})
		})
	}

	t.Run("IdentityOfSingleElement", func(t *testing.T) {
		// Repeated fields holding a single element are stored
		// as if they were singular. Repeated obtained from the
		// same message should still be identical.
		data, err := (&model_starlark_pb.ListBuilder{}).
			SetElements(elements[:1]).MarshalBinary()
		require.NoError(t, err)
		list, err := protorecord.Parse[model_starlark_pb.ListView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, 1, list.GetElements().Len())
		require.True(t, list.GetElements().Identity() == list.GetElements().Identity())
		require.True(t, list.GetElements().Identity() != protorecord.RepeatedIdentity{})
	})

	t.Run("Empty", func(t *testing.T) {
		for name, r := range map[string]protorecord.Repeated[model_starlark_pb.List_ElementView]{
			"ZeroValue": {},
			"Field":     model_starlark_pb.ListView{}.GetElements(),
			"List":      util.Must(parseList(nil)),
			"Built":     protorecord.ToView(protorecord.BuildList[model_starlark_pb.List_ElementView](nil)),
		} {
			t.Run(name, func(t *testing.T) {
				require.True(t, r.IsEmpty())
				require.Equal(t, 0, r.Len())
				require.Empty(t, getIndices(r))
				marshaled, err := r.MarshalBinary()
				require.NoError(t, err)
				require.Empty(t, marshaled)
				require.True(t, r.Identity() == protorecord.RepeatedIdentity{})
			})
		}
	})

	t.Run("InvalidList", func(t *testing.T) {
		// Header that claims to contain more sizes than fit.
		_, err := parseList([]byte{0x0a, 0x00})
		require.EqualError(t, err, "list header contains 5 sizes, which exceeds the size of the list")

		// Element that is not a valid List.Element message.
		_, err = parseList([]byte{0x00, 0xff})
		require.ErrorContains(t, err, "Failed to parse element 0: ")
	})

	t.Run("BuildList", func(t *testing.T) {
		// Building a list should yield the list layout, with
		// elements containing links being flagged.
		built := protorecord.BuildList(elements)
		require.Equal(t, len(listData), built.SizeBytes())
		require.True(t, built.ContainsLinks())
		require.Equal(t, listData, protorecord.Marshal(built))
	})

	t.Run("FromSlice", func(t *testing.T) {
		r := protorecord.NewRepeatedFromSlice(list.GetElements().ToSlice()[3:5])
		require.Equal(t, []uint32{4, 5}, getIndices(r))
		require.Equal(t, uint32(5), getIndex(r.At(1)))
	})
}
