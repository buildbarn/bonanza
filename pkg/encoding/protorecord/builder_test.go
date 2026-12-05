package protorecord_test

import (
	"testing"
	"unsafe"

	"bonanza.build/pkg/encoding/protorecord"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	testlinks_pb "bonanza.build/pkg/proto/encoding/protorecord/testlinks"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestFieldNumberForSetter(t *testing.T) {
	t.Run("Message", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(1), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetScalars))
		require.Equal(t, protorecord.FieldNumber(4), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChild))
		require.Equal(t, protorecord.FieldNumber(5), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChildren))
	})

	t.Run("Oneof", func(t *testing.T) {
		require.Equal(t, protorecord.FieldNumber(10), protorecord.FieldNumberForSetter((*testmessages_pb.NestedBuilder).SetChoiceScalars))
	})
}

func TestNewEmbeddedAllocations(t *testing.T) {
	// Embedding views without links should copy their data
	// verbatim, which doesn't require any allocations.
	noLinks := func(int) *int { panic("message does not contain links") }
	scalars := (&testmessages_pb.ScalarsBuilder{}).SetInt64(42).SetString_("hello").Build()
	child := func(text string) protorecord.Built[testmessages_pb.NestedView] {
		return (&testmessages_pb.NestedBuilder{}).SetText(text).Build()
	}
	ints := protorecord.BuildRepeatedInt[int32](1, 2, 3)

	t.Run("Message", func(t *testing.T) {
		view := protorecord.ToView(scalars)
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.NewEmbedded(view, noLinks)
		}))
		require.Equal(t, util.Must(protorecord.Marshal(scalars)), util.Must(protorecord.Marshal(protorecord.NewEmbedded(view, noLinks))))
	})

	t.Run("List", func(t *testing.T) {
		children := protorecord.BuildRepeatedMessage(child("a"), child("b"))
		parent := util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).SetChildren(children).Build()))
		view := util.Must(protorecord.Parse[testmessages_pb.NestedView](parent, 0)).GetChildren()
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.NewEmbedded(view, noLinks)
		}))
		require.Equal(t, children.AppendTo(nil), protorecord.NewEmbedded(view, noLinks).AppendTo(nil))
	})

	t.Run("PackedList", func(t *testing.T) {
		// Lists of scalar values can only be stored in fields.
		parent := util.Must(protorecord.Marshal((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(ints).Build()))
		view := util.Must(protorecord.Parse[testmessages_pb.RepeatedScalarsView](parent, 0)).GetInt32()
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.NewEmbedded(view, noLinks)
		}))
		require.Equal(t, parent, util.Must(protorecord.Marshal((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(protorecord.NewEmbedded(view, noLinks)).Build())))
	})

	t.Run("Links", func(t *testing.T) {
		// Embedding views containing links should rewrite the
		// indices of all links.
		for _, count := range []int{1, 3, 8, 9} {
			oldIndices := make([]*testlinks_pb.Link, 0, count)
			newIndices := make([]int, 0, count)
			expectedLinks := make([]testlinks_pb.Link, 0, count)
			for i := range count {
				oldIndices = append(oldIndices, new(testlinks_pb.Link(i)))
				newIndices = append(newIndices, 100+i)
				expectedLinks = append(expectedLinks, testlinks_pb.Link(100+i))
			}
			view := protorecord.ToView((&testlinks_pb.LinksBuilder{}).
				SetChild((&testlinks_pb.LinksBuilder{}).
					SetLinks(protorecord.BuildRepeatedLink(oldIndices...)).
					Build()).
				Build())
			getNewIndex := func(oldIndex int) *int { return &newIndices[oldIndex] }
			embedded := protorecord.ToView(protorecord.NewEmbedded(view, getNewIndex))
			require.Equal(t, expectedLinks, embedded.GetChild().GetLinks().ToSlice())
		}
	})

	t.Run("Fields", func(t *testing.T) {
		// Payloads copied verbatim should be stored in fields
		// of messages under construction identically to the
		// payloads they were copied from, both when holding a
		// single element and multiple elements.
		for name, children := range map[string]protorecord.Built[protorecord.RepeatedMessage[testmessages_pb.NestedView]]{
			"Single":   protorecord.BuildRepeatedMessage(child("a")),
			"Multiple": protorecord.BuildRepeatedMessage(child("a"), child("b")),
		} {
			t.Run(name, func(t *testing.T) {
				expected := util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).
					SetScalars(scalars).
					SetChildren(children).
					SetRepeatedScalars((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(ints).Build()).
					Build()))

				parent := util.Must(protorecord.Parse[testmessages_pb.NestedView](expected, 0))
				actual := util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).
					SetScalars(protorecord.NewEmbedded(parent.GetScalars(), noLinks)).
					SetChildren(protorecord.NewEmbedded(parent.GetChildren(), noLinks)).
					SetRepeatedScalars((&testmessages_pb.RepeatedScalarsBuilder{}).
						SetInt32(protorecord.NewEmbedded(parent.GetRepeatedScalars().GetInt32(), noLinks)).
						Build()).
					Build()))

				require.Equal(t, expected, actual)
			})
		}
	})
}

func TestBuiltSize(t *testing.T) {
	// Built is passed around by value a lot, meaning it should
	// remain small. On 64-bit platforms it should be no larger
	// than four words.
	if unsafe.Sizeof(uintptr(0)) == 8 {
		require.Equal(t, uintptr(32), unsafe.Sizeof(protorecord.Built[[]byte]{}))
	}
}

func TestSingletonLists(t *testing.T) {
	// Lists holding a single element are stored as if the field
	// were singular. This should be the case regardless of whether
	// the list is built or embedded from a view of the field holding
	// it.
	noLinks := func(int) *int { panic("message does not contain links") }

	t.Run("Scalars", func(t *testing.T) {
		// Values whose bytes are all zero are stored using
		// zero bytes.
		for name, value := range map[string]int32{
			"Zero":     0,
			"OneByte":  5,
			"TwoBytes": 300,
		} {
			t.Run(name, func(t *testing.T) {
				built := protorecord.BuildRepeatedInt(value)
				require.Equal(t, protorecord.AppendInt(nil, int64(value)), built.AppendTo(nil))

				parent := util.Must(protorecord.Marshal((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(built).Build()))
				parentView := util.Must(protorecord.Parse[testmessages_pb.RepeatedScalarsView](parent, 0))
				embedded := protorecord.NewEmbedded(parentView.GetInt32(), noLinks)
				require.Equal(t, parent, util.Must(protorecord.Marshal((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(embedded).Build())))
			})
		}
	})

	t.Run("Messages", func(t *testing.T) {
		child := (&testmessages_pb.NestedBuilder{}).SetText("a").Build()
		childData := util.Must(protorecord.Marshal(child))

		built := protorecord.BuildRepeatedMessage(child)
		require.Equal(t, childData, built.AppendTo(nil))

		parent := util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).SetChildren(built).Build()))
		parentView := util.Must(protorecord.Parse[testmessages_pb.NestedView](parent, 0))
		embedded := protorecord.NewEmbedded(parentView.GetChildren(), noLinks)
		require.Equal(t, childData, embedded.AppendTo(nil))
		require.Equal(t, parent, util.Must(protorecord.Marshal((&testmessages_pb.NestedBuilder{}).SetChildren(embedded).Build())))
	})

	t.Run("MessagesWithLinks", func(t *testing.T) {
		oldIndex, newIndex := testlinks_pb.Link(3), 7
		getNewIndex := func(int) *int { return &newIndex }
		child := (&testlinks_pb.LinksBuilder{}).SetLink(&oldIndex).Build()
		expectedChild := util.Must(protorecord.Marshal((&testlinks_pb.LinksBuilder{}).SetLink(new(testlinks_pb.Link(newIndex))).Build()))

		view := protorecord.ToView((&list_pb.ListBuilder[testlinks_pb.LinksView]{}).
			SetElements(protorecord.BuildRepeatedMessage(child)).
			Build()).GetElements()
		embedded := protorecord.NewEmbedded(view, getNewIndex)
		require.Equal(t, expectedChild, embedded.AppendTo(nil))
	})

	t.Run("Links", func(t *testing.T) {
		oldIndex, newIndex := testlinks_pb.Link(3), 7
		built := protorecord.BuildRepeatedLink(&oldIndex)
		require.Equal(t, protorecord.AppendLink(nil, int(oldIndex)), built.AppendTo(nil))

		parent := util.Must(protorecord.Marshal((&testlinks_pb.LinksBuilder{}).SetLinks(built).Build()))
		parentView := util.Must(protorecord.Parse[testlinks_pb.LinksView](parent, protorecord.UnknownLinkTableSize))
		embedded := protorecord.NewEmbedded(parentView.GetLinks(), func(int) *int { return &newIndex })
		require.Equal(t,
			[]testlinks_pb.Link{testlinks_pb.Link(newIndex)},
			protorecord.ToView((&testlinks_pb.LinksBuilder{}).SetLinks(embedded).Build()).GetLinks().ToSlice())
	})

	t.Run("Allocations", func(t *testing.T) {
		// Lists holding a single message or link refer to the
		// element directly, meaning no list needs to be
		// allocated.
		children := []protorecord.Built[testmessages_pb.NestedView]{
			(&testmessages_pb.NestedBuilder{}).SetText("a").Build(),
		}
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.BuildRepeatedMessage(children...)
		}))
		links := []*testlinks_pb.Link{new(testlinks_pb.Link(3))}
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.BuildRepeatedLink(links...)
		}))
	})
}

// sizedPayload is a payload of a given size, which cannot be
// marshaled. It is used to test payloads that are too large to be
// marshaled, without allocating any memory for them.
type sizedPayload uint32

func (p sizedPayload) ComputeSize() (uint32, protorecord.PayloadFlags) {
	return uint32(p), 0
}

func (sizedPayload) AppendTo([]byte) []byte {
	panic("payload cannot be marshaled")
}

func TestTooLargePayloads(t *testing.T) {
	requireTooLarge := func(t *testing.T, m protorecord.Built[testmessages_pb.NestedView]) {
		t.Helper()
		require.Equal(t, uint32(protorecord.TooLargeSizeBytes), m.SizeBytes())
		_, err := protorecord.Marshal(m)
		require.Equal(t, protorecord.ErrPayloadTooLarge, err)
	}
	gigabytes := func(n uint32) protorecord.Built[testmessages_pb.NestedView] {
		return protorecord.BuildPayload[testmessages_pb.NestedView](sizedPayload(n << 30))
	}

	t.Run("Saturated", func(t *testing.T) {
		requireTooLarge(t, protorecord.BuildPayload[testmessages_pb.NestedView](sizedPayload(protorecord.TooLargeSizeBytes)))
	})

	t.Run("List", func(t *testing.T) {
		// The sum of the sizes of the elements exceeds 4 GiB.
		// The size should saturate, as opposed to wrap around.
		sizeBytes, _ := protorecord.BuildRepeatedMessage(
			gigabytes(3),
			gigabytes(3),
		).FieldSize()
		require.Equal(t, uint32(protorecord.TooLargeSizeBytes), sizeBytes)
	})

	t.Run("Record", func(t *testing.T) {
		children := protorecord.BuildRepeatedMessage(
			gigabytes(3),
			gigabytes(3),
		)
		requireTooLarge(t, (&testmessages_pb.NestedBuilder{}).SetChildren(children).Build())
		requireTooLarge(t, (&testmessages_pb.NestedBuilder{}).
			SetChildren(protorecord.BuildRepeatedMessage((&testmessages_pb.NestedBuilder{}).SetChildren(children).Build())).
			Build())
	})
}
