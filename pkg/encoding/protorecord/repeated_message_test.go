package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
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
	newElement := func(index uint32) *model_starlark_pb.ValueListBuilder {
		return (&model_starlark_pb.ValueListBuilder{}).
			SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
				SetReference((&model_core_pb.DecodableReferenceBuilder{}).
					SetReference(new(model_core_pb.Reference(index))).Build()).Build())
	}
	var elements []protorecord.Built[model_starlark_pb.ValueListView]
	for i := uint32(1); i <= 5; i++ {
		elements = append(elements, newElement(i).Build())
	}
	data := util.Must(protorecord.Marshal((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
		SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()))
	list, err := protorecord.Parse[list_pb.ListView[model_starlark_pb.ValueListView]](data, protorecord.UnknownLinkTableSize)
	require.NoError(t, err)

	getIndex := func(element model_starlark_pb.ValueListView) uint32 {
		reference, _ := element.GetParent().GetReference().GetReference()
		return uint32(reference)
	}
	getIndices := func(r protorecord.RepeatedMessage[model_starlark_pb.ValueListView]) []uint32 {
		var indices []uint32
		for element := range r.Values() {
			indices = append(indices, getIndex(element))
		}
		return indices
	}

	// Lists of messages that are built, as used by
	// model_core.Unpatch().
	newBuiltList := func(elements ...protorecord.Built[model_starlark_pb.ValueListView]) protorecord.RepeatedMessage[model_starlark_pb.ValueListView] {
		return protorecord.ToView((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()).GetElements()
	}

	for name, r := range map[string]protorecord.RepeatedMessage[model_starlark_pb.ValueListView]{
		"Field": list.GetElements(),
		"Built": newBuiltList(elements...),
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

			t.Run("Identity", func(t *testing.T) {
				// Copies of the same RepeatedMessage
				// share their data, while a
				// RepeatedMessage with the same
				// contents stored elsewhere does not.
				// Identities are compared using ==, as
				// require.Equal() would compare the
				// data they point to.
				copied := r
				require.True(t, r.Identity() == copied.Identity())
				require.True(t, r.Identity() != newBuiltList(elements...).Identity())
				require.True(t, r.Identity() != protorecord.RepeatedIdentity{})
			})
		})
	}

	t.Run("IdentityOfSingleElement", func(t *testing.T) {
		// Repeated fields holding a single element are stored
		// as if they were singular. RepeatedMessage obtained
		// from the same message should still be identical.
		data := util.Must(protorecord.Marshal((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements[:1]...)).Build()))
		list, err := protorecord.Parse[list_pb.ListView[model_starlark_pb.ValueListView]](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, 1, list.GetElements().Len())
		require.True(t, list.GetElements().Identity() == list.GetElements().Identity())
		require.True(t, list.GetElements().Identity() != protorecord.RepeatedIdentity{})
	})

	t.Run("Empty", func(t *testing.T) {
		for name, r := range map[string]protorecord.RepeatedMessage[model_starlark_pb.ValueListView]{
			"ZeroValue": {},
			"Field":     list_pb.ListView[model_starlark_pb.ValueListView]{}.GetElements(),
			"Built":     newBuiltList(),
		} {
			t.Run(name, func(t *testing.T) {
				require.True(t, r.IsEmpty())
				require.Equal(t, 0, r.Len())
				require.Empty(t, getIndices(r))
				require.True(t, r.Identity() == protorecord.RepeatedIdentity{})
			})
		}
	})

	t.Run("InvalidList", func(t *testing.T) {
		// Header that claims to contain more sizes than fit.
		_, err := protorecord.ParseList(util.Must(protorecord.NewRegion([]byte{0x0a, 0x00})))
		require.EqualError(t, err, "list header contains 5 sizes, which exceeds the size of the list")
	})

	t.Run("BuildRepeatedMessage", func(t *testing.T) {
		// Building a list should yield the list layout, with
		// elements containing links being flagged.
		var elementsData [][]byte
		var elementSizes []int
		for _, element := range elements {
			elementData := util.Must(protorecord.Marshal(element))
			elementsData = append(elementsData, elementData)
			elementSizes = append(elementSizes, len(elementData))
		}
		listData := protorecord.AppendList(nil, elementSizes, func(int) bool { return true }, func(dst []byte, i int) []byte {
			return append(dst, elementsData[i]...)
		})

		built := protorecord.BuildRepeatedMessage(elements...)
		sizeBytes, layout := built.FieldSize()
		require.Equal(t, uint32(len(listData)), sizeBytes)
		require.Equal(t, protorecord.FieldLayoutListOfFlaggedElements, layout)
		require.True(t, built.ContainsLinks())
		require.Equal(t, listData, built.AppendTo(nil))
	})

	t.Run("FromSingle", func(t *testing.T) {
		// The list should refer to the element without copying
		// it, and be identical to a list obtained from a
		// repeated field holding a single element.
		element := list.GetElements().At(2)
		r := protorecord.NewRepeatedMessageFromSingle(element)
		require.Equal(t, 1, r.Len())
		require.Equal(t, []uint32{3}, getIndices(r))
		require.True(t, r.ContainsLinks())
		require.Equal(t, &element.Raw()[0], &r.Raw()[0])
		require.Equal(t, element.Region(), r.At(0).Region())

		single := util.Must(protorecord.Marshal((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements[2])).Build()))
		singleList, err := protorecord.Parse[list_pb.ListView[model_starlark_pb.ValueListView]](single, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(
			t,
			single,
			util.Must(protorecord.Marshal((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecordtest.EmbedWithSameLinks(r)).Build())),
		)
		require.Equal(t, getIndices(singleList.GetElements()), getIndices(r))
	})
}
