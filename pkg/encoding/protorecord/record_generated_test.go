package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	testlinks_pb "bonanza.build/pkg/proto/encoding/protorecord/testlinks"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"

	"github.com/stretchr/testify/require"
)

func TestRecordGenerated(t *testing.T) {
	failed := func() *model_initialsizeclass_pb.PreviousExecutionBuilder {
		return (&model_initialsizeclass_pb.PreviousExecutionBuilder{}).SetFailed((&wellknown.EmptyBuilder{}).Build())
	}

	t.Run("SingleElement", func(t *testing.T) {
		// A repeated field holding a single element is stored
		// as if the field were singular, without a list header.
		data := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			SetPreviousExecutions(protorecord.BuildRepeatedMessage(failed().Build())).Build().Marshal()
		require.Equal(t, []byte{0x04, 0x04}, data)

		v, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		executions := v.GetPreviousExecutions()
		require.Equal(t, 1, executions.Len())
		require.Equal(t, model_initialsizeclass_pb.PreviousExecution_Failed_case, executions.At(0).WhichOutcome())
	})

	t.Run("MultipleElements", func(t *testing.T) {
		data := (&model_initialsizeclass_pb.PerSizeClassStatsBuilder{}).
			SetPreviousExecutions(protorecord.BuildRepeatedMessage(failed().Build(), failed().Build())).Build().Marshal()
		// Field 1 with field layout 2, holding a list of two elements.
		require.Equal(t, []byte{0x06, 0x02, 0x02, 0x04, 0x04}, data)

		v, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.Equal(t, 2, v.GetPreviousExecutions().Len())
	})

	t.Run("SingletonListRejected", func(t *testing.T) {
		// Storing a single element in the list layout is not
		// permitted, as it would give the field two encodings.
		_, err := protorecord.Parse[model_initialsizeclass_pb.PerSizeClassStatsView]([]byte{0x06, 0x00, 0x04}, protorecord.UnknownLinkTableSize)
		require.Error(t, err)
	})

	t.Run("RepeatedReference", func(t *testing.T) {
		buildReferences := func(indices []int) protorecord.Built[protorecord.RepeatedLink[model_core_pb.Reference]] {
			references := make([]*model_core_pb.Reference, 0, len(indices))
			for _, index := range indices {
				references = append(references, new(model_core_pb.Reference(index)))
			}
			return protorecord.BuildRepeatedLink(references...)
		}

		// Two or more references are stored in the packed
		// layout, using stride zero.
		require.Equal(t, []byte{0x0b, 0x00, 0x01, 0x00, 0x00, 0x00, 0x03, 0x00, 0x00, 0x00}, (&model_core_pb.OpaqueBuilder{}).
			SetReferences(buildReferences([]int{1, 3})).Build().Marshal())

		for _, indices := range [][]int{{2}, {0, 2, 5}} {
			data := (&model_core_pb.OpaqueBuilder{}).
				SetValue([]byte("x")).
				SetReferences(buildReferences(indices)).Build().Marshal()

			v, err := protorecord.Parse[model_core_pb.OpaqueView](data, protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			var got []int
			for reference := range v.GetReferences().Values() {
				got = append(got, int(reference))
			}
			require.Equal(t, indices, got)
			require.True(t, v.ContainsLinks())

			// The links can be located both with and without a schema.
			slots := v.AppendLinkSlots(nil, 0)
			require.Equal(t, slots, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0))
			var found []int
			for _, slot := range slots {
				found = append(found, slot.Index)
			}
			require.Equal(t, indices, found)
		}
	})

	t.Run("ListOfLinks", func(t *testing.T) {
		packed := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			6: {payload: protorecord.AppendPackedLinks(nil, []uint32{0, 2}), layout: protorecord.FieldLayoutPackedScalarsOrLinks},
		})

		// Repeated fields holding two or more links store them
		// in the packed layout, which permits locating them
		// without knowing the schema.
		data := (&testlinks_pb.LinksBuilder{}).
			SetLinks(protorecord.BuildRepeatedLink(new(testlinks_pb.Link(0)), new(testlinks_pb.Link(2)))).Build().Marshal()
		require.Equal(t, packed, data)

		v, err := protorecord.Parse[testlinks_pb.LinksView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.True(t, v.ContainsLinks())
		require.Equal(t, []testlinks_pb.Link{0, 2}, v.GetLinks().ToSlice())
		slots := v.AppendLinkSlots(nil, 0)
		require.Equal(t, slots, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0))
		require.Len(t, slots, 2)

		// Storing links in the list layout is not permitted, as
		// it would give the field two encodings.
		allTrue := func(int) bool { return true }
		_, err = protorecord.Parse[testlinks_pb.LinksView](appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			6: {
				payload: protorecord.AppendList(nil, []int{4, 4}, allTrue, func(dst []byte, i int) []byte {
					return append(dst, byte(2*i), 0, 0, 0)
				}),
				layout: protorecord.FieldLayoutListOfFlaggedElements,
			},
		}), protorecord.UnknownLinkTableSize)
		require.Error(t, err)

		// Neither is storing a single link in the packed layout.
		_, err = protorecord.Parse[testlinks_pb.LinksView](appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			6: {payload: protorecord.AppendPackedLinks(nil, []uint32{2}), layout: protorecord.FieldLayoutPackedScalarsOrLinks},
		}), protorecord.UnknownLinkTableSize)
		require.Error(t, err)
	})

	t.Run("BuildRepeatedLink", func(t *testing.T) {
		// Indices are only read when marshaling, meaning they
		// can be assigned after the list is built.
		first, second := new(testlinks_pb.Link(-1)), new(testlinks_pb.Link(-1))
		links := protorecord.BuildRepeatedLink(first, second)
		built := (&testlinks_pb.LinksBuilder{}).SetLinks(links).Build()
		*first, *second = 0, 2
		require.Equal(t, (&testlinks_pb.LinksBuilder{}).
			SetLinks(protorecord.BuildRepeatedLink(new(testlinks_pb.Link(0)), new(testlinks_pb.Link(2)))).Build().Marshal(), built.Marshal())

		// Lists that are not stored in a field always use the
		// packed layout, even if they hold a single link.
		require.Equal(t, protorecord.AppendPackedLinks(nil, []uint32{0, 2}), links.Marshal())
		single := protorecord.BuildRepeatedLink(new(testlinks_pb.Link(3)))
		require.Equal(t, protorecord.AppendPackedLinks(nil, []uint32{3}), single.Marshal())
		require.Equal(t, []testlinks_pb.Link{3}, protorecord.ToView(single).ToSlice())
		require.Equal(t, []testlinks_pb.Link{0, 2}, protorecord.ToView(links).ToSlice())

		require.False(t, protorecord.BuildRepeatedLink[testlinks_pb.Link]().IsSet())
	})

	t.Run("EmbedLinks", func(t *testing.T) {
		parse := func(b protorecord.PayloadBuilder) testlinks_pb.LinksView {
			v, err := protorecord.Parse[testlinks_pb.LinksView](protorecord.BuildPayload[[]byte](b).Marshal(), protorecord.UnknownLinkTableSize)
			require.NoError(t, err)
			return v
		}
		for _, indices := range [][]testlinks_pb.Link{{3}, {0, 2, 5}} {
			values := make([]*testlinks_pb.Link, 0, len(indices))
			for _, index := range indices {
				values = append(values, new(index))
			}
			original := parse((&testlinks_pb.LinksBuilder{}).SetLinks(protorecord.BuildRepeatedLink(values...)))
			links := original.GetLinks()
			require.True(t, links.ContainsLinks())

			// Copying links verbatim retains their indices,
			// both when stored in a field and standalone.
			require.Equal(t, indices, parse((&testlinks_pb.LinksBuilder{}).
				SetLinks(protorecordtest.EmbedWithSameLinks(links))).GetLinks().ToSlice())
			require.Equal(t, indices, protorecord.ToView(protorecordtest.EmbedWithSameLinks(links)).ToSlice())

			// When embedding links, their indices can be
			// rewritten.
			slots := links.AppendLinkSlots(nil, 0)
			require.Len(t, slots, len(indices))
			embedded := protorecord.NewEmbedded(links, func(oldIndex int) *int {
				return new(oldIndex + 10)
			})
			var expected []testlinks_pb.Link
			for _, index := range indices {
				expected = append(expected, index+10)
			}
			require.Equal(t, expected, parse((&testlinks_pb.LinksBuilder{}).SetLinks(embedded)).GetLinks().ToSlice())
			require.Equal(t, expected, protorecord.ToView(embedded).ToSlice())
		}

		// Standalone lists holding a single link are converted
		// to a singular field when embedded.
		standalone := protorecord.ToView(protorecord.BuildRepeatedLink(new(testlinks_pb.Link(4))))
		require.Equal(t, []testlinks_pb.Link{4}, parse((&testlinks_pb.LinksBuilder{}).
			SetLinks(protorecordtest.EmbedWithSameLinks(standalone))).GetLinks().ToSlice())
		require.Equal(t, []testlinks_pb.Link{7}, parse((&testlinks_pb.LinksBuilder{}).
			SetLinks(protorecord.NewEmbedded(standalone, func(int) *int { return new(7) }))).GetLinks().ToSlice())
	})

	t.Run("SingularLink", func(t *testing.T) {
		// Indices are only read when marshaling, meaning they
		// can be assigned after the field is set.
		index := new(testlinks_pb.Link(-1))
		built := (&testlinks_pb.LinksBuilder{}).SetLink(index).Build()
		require.Panics(t, func() { built.Marshal() })
		*index = 7
		data := built.Marshal()
		require.Equal(t, appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			5: {payload: []byte{0x07, 0x00, 0x00, 0x00}, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
		}), data)

		v, err := protorecord.Parse[testlinks_pb.LinksView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		link, ok := v.GetLink()
		require.True(t, ok)
		require.Equal(t, testlinks_pb.Link(7), link)
		_, ok = v.GetChoiceLink()
		require.False(t, ok)

		// A singular field holding a link is encoded
		// identically to a repeated field holding one link.
		require.Equal(t, []testlinks_pb.Link{7}, protorecord.NewRepeatedLinkFromValidatedField[testlinks_pb.Link](v.Message, 5).ToSlice())

		_, err = protorecord.Parse[testlinks_pb.LinksView](data, 7)
		require.ErrorContains(t, err, "link index 7 is out of range")
	})

	t.Run("EmbedWithSameLinks", func(t *testing.T) {
		// Messages embedded verbatim retain their links,
		// meaning the parent must flag them as such.
		child, err := protorecord.Parse[testlinks_pb.LinksView]((&testlinks_pb.LinksBuilder{}).
			SetLink(new(testlinks_pb.Link(2))).Build().Marshal(), protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		data := (&testlinks_pb.LinksBuilder{}).
			SetChild(protorecordtest.EmbedWithSameLinks(child)).
			SetText("x").Build().Marshal()

		v, err := protorecord.Parse[testlinks_pb.LinksView](data, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		require.True(t, v.ContainsLinks())
		link, ok := v.GetChild().GetLink()
		require.True(t, ok)
		require.Equal(t, testlinks_pb.Link(2), link)
	})
}
