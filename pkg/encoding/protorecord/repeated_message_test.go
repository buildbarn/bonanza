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
					SetReference((&model_core_pb.ReferenceBuilder{}).
						SetIndex(index).Build()).Build()).Build())
	}
	var elements []protorecord.Built[model_starlark_pb.ValueListView]
	for i := uint32(1); i <= 5; i++ {
		elements = append(elements, newElement(i).Build())
	}
	data := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
		SetElements(protorecord.BuildRepeatedMessage(elements...)).Build().Marshal()
	list, err := protorecord.Parse[list_pb.ListView[model_starlark_pb.ValueListView]](data, protorecord.UnknownLinkTableSize)
	require.NoError(t, err)

	getIndex := func(element model_starlark_pb.ValueListView) uint32 {
		return element.GetParent().GetReference().GetReference().GetIndex()
	}
	getIndices := func(r protorecord.RepeatedMessage[model_starlark_pb.ValueListView]) []uint32 {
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
		elementData := element.Marshal()
		elementsData = append(elementsData, elementData)
		elementSizes = append(elementSizes, len(elementData))
	}
	// All elements contain a link, meaning they are flagged.
	listData := protorecord.AppendList(nil, elementSizes, func(int) bool { return true }, func(dst []byte, i int) []byte {
		return append(dst, elementsData[i]...)
	})
	parseList := func(data []byte) (protorecord.RepeatedMessage[model_starlark_pb.ValueListView], error) {
		return protorecord.ParseRepeatedMessage[model_starlark_pb.ValueListView](
			data,
			func(r protorecord.Region) error {
				_, err := (model_starlark_pb.ValueListView{}).Parse(r, protorecord.DefaultMaximumDepth, protorecord.UnknownLinkTableSize)
				return err
			},
		)
	}

	for name, r := range map[string]protorecord.RepeatedMessage[model_starlark_pb.ValueListView]{
		"Field": list.GetElements(),
		"List":  util.Must(parseList(listData)),
		// Lists of messages that are built, as used by
		// model_core.Unpatch().
		"Built": protorecord.ToView(protorecord.BuildRepeatedMessage(elements...)),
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
				require.True(t, r.Identity() != protorecord.NewRepeatedMessageFromSlice(r.ToSlice()).Identity())
				require.True(t, r.Identity() != protorecord.RepeatedIdentity{})
			})
		})
	}

	t.Run("IdentityOfSingleElement", func(t *testing.T) {
		// Repeated fields holding a single element are stored
		// as if they were singular. RepeatedMessage obtained
		// from the same message should still be identical.
		data := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements[:1]...)).Build().Marshal()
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
			"List":      util.Must(parseList(nil)),
			"Built":     protorecord.ToView(protorecord.BuildRepeatedMessage[model_starlark_pb.ValueListView]()),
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
		_, err := parseList([]byte{0x0a, 0x00})
		require.EqualError(t, err, "list header contains 5 sizes, which exceeds the size of the list")

		// Element that is not a valid List.Element message.
		_, err = parseList([]byte{0x00, 0xff})
		require.ErrorContains(t, err, "Failed to parse element 0: ")
	})

	t.Run("BuildRepeatedMessage", func(t *testing.T) {
		// Building a list should yield the list layout, with
		// elements containing links being flagged.
		built := protorecord.BuildRepeatedMessage(elements...)
		require.Equal(t, len(listData), built.SizeBytes())
		require.True(t, built.ContainsLinks())
		require.Equal(t, listData, built.Marshal())
	})

	t.Run("FromSlice", func(t *testing.T) {
		r := protorecord.NewRepeatedMessageFromSlice(list.GetElements().ToSlice()[3:5])
		require.Equal(t, []uint32{4, 5}, getIndices(r))
		require.Equal(t, uint32(5), getIndex(r.At(1)))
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

		single := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements[2])).Build().Marshal()
		singleList, err := protorecord.Parse[list_pb.ListView[model_starlark_pb.ValueListView]](single, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(
			t,
			single,
			(&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
				SetElements(protorecordtest.EmbedWithSameLinks(r)).Build().Marshal(),
		)
		require.Equal(t, getIndices(singleList.GetElements()), getIndices(r))
	})
}
