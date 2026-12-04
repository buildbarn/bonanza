package protorecord_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"
)

func TestField(t *testing.T) {
	noLinks := func(_ int, _ protorecord.Region, hasLinks bool) error {
		if hasLinks {
			return protorecord.ErrLinkFlagMismatch
		}
		return nil
	}

	t.Run("Single", func(t *testing.T) {
		// A repeated field holding a single value is encoded
		// identically to a singular field.
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{1: {payload: []byte("abc")}})

		require.Equal(t, [][]byte{[]byte("abc")}, protorecord.NewRepeatedBytesFromValidatedField(protorecord.NewValidatedMessage(data), 1).ToSlice())
		// RepeatedMessage does not inspect the contents of
		// elements, so the payload does not need to be a valid
		// message.
		r := protorecord.NewRepeatedMessageFromValidatedField[testmessages_pb.AnnotationView](protorecord.NewValidatedMessage(data), 1)
		require.Equal(t, 1, r.Len())
		require.False(t, r.IsEmpty())
		require.Equal(t, []byte("abc"), r.At(0).Raw())
		payload, ok := protorecord.GetRecordSingularField(mustNewRegion(data), 1)
		require.True(t, ok)
		require.Equal(t, []byte("abc"), payload)

		require.Nil(t, protorecord.NewRepeatedBytesFromValidatedField(protorecord.NewValidatedMessage(data), 2).ToSlice())
		require.True(t, protorecord.NewRepeatedMessageFromValidatedField[testmessages_pb.AnnotationView](protorecord.NewValidatedMessage(data), 2).IsEmpty())
	})

	t.Run("List", func(t *testing.T) {
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: appendTestList(nil, []byte("a"), []byte("b")), layout: protorecord.FieldLayoutListOfFlaggedElements},
		})
		require.Equal(t, [][]byte{[]byte("a"), []byte("b")}, protorecord.NewRepeatedBytesFromValidatedField(protorecord.NewValidatedMessage(data), 1).ToSlice())
		require.False(t, protorecord.RecordHasLinks(mustNewRegion(data)))

		// Singular fields use the last value.
		payload, ok := protorecord.GetRecordSingularField(mustNewRegion(data), 1)
		require.True(t, ok)
		require.Equal(t, []byte("b"), payload)
	})

	t.Run("Packed", func(t *testing.T) {
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: protorecord.AppendPackedInts(nil, []int64{1, 300}), layout: protorecord.FieldLayoutPackedScalarsOrLinks},
			2: {payload: protorecord.AppendInt(nil, 5)},
		})
		require.False(t, protorecord.RecordHasLinks(mustNewRegion(data)))
		message := protorecord.NewValidatedMessage(data)
		require.Equal(t, []int64{1, 300}, protorecord.NewRepeatedIntFromValidatedField[int64](message, 1).ToSlice())
		require.Equal(t, []int64{5}, protorecord.NewRepeatedIntFromValidatedField[int64](message, 2).ToSlice())
		require.Nil(t, protorecord.NewRepeatedIntFromValidatedField[int64](message, 3).ToSlice())
		payload, ok := protorecord.GetRecordSingularField(mustNewRegion(data), 1)
		require.True(t, ok)
		require.Equal(t, int64(300), protorecord.DecodeInt(payload))
	})

	t.Run("Validate", func(t *testing.T) {
		require.NoError(t, protorecord.ValidateFieldElements(mustNewRegion([]byte("abc")), protorecord.FieldLayoutValueWithoutLinks, noLinks))
		require.NoError(t, protorecord.ValidateFieldElements(mustNewRegion(appendTestList(nil, []byte("a"), []byte("b"))), protorecord.FieldLayoutListOfFlaggedElements, noLinks))
		// Lists holding a single element must be stored as a
		// single element.
		require.Error(t, protorecord.ValidateFieldElements(mustNewRegion(appendTestList(nil, []byte("a"))), protorecord.FieldLayoutListOfFlaggedElements, noLinks))
		require.Error(t, protorecord.ValidateFieldElements(mustNewRegion([]byte("abc")), protorecord.FieldLayoutPackedScalarsOrLinks, noLinks))

		validateInt := func(b []byte) error { return protorecord.ValidateInt(b, 64) }
		validatePackedInt := func(b []byte) error { return protorecord.ValidatePackedInt(b, 64) }
		require.NoError(t, protorecord.ValidatePackedField(protorecord.AppendInt(nil, 7), protorecord.FieldLayoutValueWithoutLinks, 0, validateInt, validatePackedInt))
		require.NoError(t, protorecord.ValidatePackedField(protorecord.AppendPackedInts(nil, []int64{7, 8}), protorecord.FieldLayoutPackedScalarsOrLinks, 0, validateInt, validatePackedInt))
		require.Error(t, protorecord.ValidatePackedField(protorecord.AppendPackedInts(nil, []int64{7}), protorecord.FieldLayoutPackedScalarsOrLinks, 0, validateInt, validatePackedInt))
		require.Error(t, protorecord.ValidatePackedField(protorecord.AppendInt(nil, 7), protorecord.FieldLayoutListOfFlaggedElements, 0, validateInt, validatePackedInt))
	})

	t.Run("ReferenceSet", func(t *testing.T) {
		// Sets containing a single link are encoded identically to a link.
		single := protorecord.AppendLinkSet(nil, []uint32{3})
		require.Equal(t, []byte{0x03, 0x00, 0x00, 0x00}, single)
		require.Len(t, single, protorecord.ComputeLinkSetSizeBytes(1))
		require.Equal(t, protorecord.FieldLayoutLinkOrMessageWithLinks, protorecord.LinkSetLayout(len(single)))
		require.Equal(t, []uint32{3}, protorecord.GetLinkSetIndices(single))

		multiple := protorecord.AppendLinkSet(nil, []uint32{1, 3})
		require.Len(t, multiple, protorecord.ComputeLinkSetSizeBytes(2))
		require.Equal(t, protorecord.FieldLayoutPackedScalarsOrLinks, protorecord.LinkSetLayout(len(multiple)))
		require.NoError(t, protorecord.ValidateLinkSet(multiple, protorecord.UnknownLinkTableSize))

		// Indices are checked against the number of outgoing
		// references, both for single links and packed lists.
		require.NoError(t, protorecord.ValidateLinkSet(single, 4))
		require.Error(t, protorecord.ValidateLinkSet(single, 3))
		require.NoError(t, protorecord.ValidateLinkSet(multiple, 4))
		require.Error(t, protorecord.ValidateLinkSet(multiple, 3))
		require.Equal(t, []protorecord.LinkSlot{
			{Offset: 1, Index: 1},
			{Offset: 5, Index: 3},
		}, protorecord.AppendLinkSetSlots(nil, multiple, 0))

		require.Empty(t, protorecord.AppendLinkSet(nil, nil))
		require.Equal(t, protorecord.FieldLayoutValueWithoutLinks, protorecord.LinkSetLayout(0))

		// Packed lists of scalars and lists containing a single
		// link are not valid sets of links.
		require.Error(t, protorecord.ValidateLinkSet(protorecord.AppendPackedFixed(nil, []uint64{1, 3}, 4), protorecord.UnknownLinkTableSize))
		require.Error(t, protorecord.ValidateLinkSet(protorecord.AppendPackedLinks(nil, []uint32{1}), protorecord.UnknownLinkTableSize))

		// Links in packed lists can be located without a
		// schema, but only if the list is flagged as holding
		// links.
		data := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
			1: {payload: multiple, layout: protorecord.FieldLayoutPackedScalarsOrLinks},
			2: {payload: protorecord.AppendPackedFixed(nil, []uint64{1, 3}, 4), layout: protorecord.FieldLayoutPackedScalarsOrLinks},
		})
		require.True(t, protorecord.RecordHasLinks(mustNewRegion(data)))
		require.Len(t, protorecord.AppendRecordLinkSlots(nil, mustNewRegion(data), 0), 2)
	})
}
