package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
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
		require.Equal(t, scalars.Marshal(), protorecord.NewEmbedded(view, noLinks).Marshal())
	})

	t.Run("List", func(t *testing.T) {
		// Lists holding multiple elements are stored
		// identically regardless of whether they are the value
		// of a field.
		children := protorecord.BuildRepeatedMessage(child("a"), child("b"))
		view := protorecord.ToView(children)
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.NewEmbedded(view, noLinks)
		}))
		require.Equal(t, children.Marshal(), protorecord.NewEmbedded(view, noLinks).Marshal())
	})

	t.Run("PackedList", func(t *testing.T) {
		view := protorecord.ToView(ints)
		require.Equal(t, 0.0, testing.AllocsPerRun(100, func() {
			protorecord.NewEmbedded(view, noLinks)
		}))
		require.Equal(t, ints.Marshal(), protorecord.NewEmbedded(view, noLinks).Marshal())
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
				expected := (&testmessages_pb.NestedBuilder{}).
					SetScalars(scalars).
					SetChildren(children).
					SetRepeatedScalars((&testmessages_pb.RepeatedScalarsBuilder{}).SetInt32(ints).Build()).
					Build().
					Marshal()
				parent := util.Must(protorecord.Parse[testmessages_pb.NestedView](expected, 0))
				actual := (&testmessages_pb.NestedBuilder{}).
					SetScalars(protorecord.NewEmbedded(parent.GetScalars(), noLinks)).
					SetChildren(protorecord.NewEmbedded(parent.GetChildren(), noLinks)).
					SetRepeatedScalars((&testmessages_pb.RepeatedScalarsBuilder{}).
						SetInt32(protorecord.NewEmbedded(parent.GetRepeatedScalars().GetInt32(), noLinks)).
						Build()).
					Build().
					Marshal()
				require.Equal(t, expected, actual)
			})
		}
	})
}
