package protorecord_test

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
)

// getTestedMessageTypes returns all message types for which regular
// messages, builders and views are generated, so that they can be
// tested against protobuf-go.
func getTestedMessageTypes(t *testing.T) []protoreflect.MessageType {
	var messageTypes []protoreflect.MessageType
	for _, conversions := range protorecordtest.AllConversions() {
		messageTypes = append(messageTypes, conversions.MessageType)
	}
	// Ensure that both the test messages and well-known types are
	// tested.
	_, ok := protorecordtest.GetConversions((&testmessages_pb.Nested{}).ProtoReflect().Type())
	require.True(t, ok)
	_, ok = protorecordtest.GetConversions((&durationpb.Duration{}).ProtoReflect().Type())
	require.True(t, ok)
	t.Logf("testing %d message types", len(messageTypes))
	return messageTypes
}

func TestProtoConverters(t *testing.T) {
	// Views should yield exactly the same messages as regular
	// unmarshaling. Test this for random instances of all messages
	// for which views are generated.
	messageTypes := getTestedMessageTypes(t)

	r := rand.New(rand.NewPCG(1, 2))
	marshalOptions := proto.MarshalOptions{Deterministic: true}
	for _, mt := range messageTypes {
		conversions, _ := protorecordtest.GetConversions(mt)
		for i := 0; i < 20; i++ {
			original := mt.New()
			protorecordtest.FillRandom(r, original, 3)
			protobufData, err := marshalOptions.Marshal(original.Interface())
			require.NoError(t, err)
			expected := mt.New().Interface()
			require.NoError(t, proto.Unmarshal(protobufData, expected))

			data := protorecordtest.MarshalRegular(t, original.Interface())
			actual, err := conversions.FromRecord(data)
			require.NoError(t, err, mt.Descriptor().FullName())
			require.True(t, proto.Equal(expected, actual), "%s: %v != %v", mt.Descriptor().FullName(), expected, actual)

			// Converting back should yield identical data.
			require.Equal(t, data, protorecordtest.MarshalRegular(t, actual), mt.Descriptor().FullName())
		}
	}
}

func TestMarshalRecord(t *testing.T) {
	// Marshaling messages using reflection, as done by
	// protoc-gen-go-view to embed the values of options in
	// descriptors, should yield the same results as marshaling
	// them using builders.
	messageTypes := getTestedMessageTypes(t)

	r := rand.New(rand.NewPCG(3, 4))
	for _, mt := range messageTypes {
		for i := 0; i < 20; i++ {
			m := mt.New()
			protorecordtest.FillRandom(r, m, 3)
			actual, err := codegen.MarshalRecord(m)
			require.NoError(t, err, mt.Descriptor().FullName())
			require.Equal(t, protorecordtest.MarshalRegular(t, m.Interface()), actual, mt.Descriptor().FullName())
		}
	}
}

// appendLinkIndices appends the indices of all links contained in a
// message, in the order in which they are marshaled.
func appendLinkIndices(indices []uint32, m protoreflect.Message) []uint32 {
	// Regular messages cannot hold the indices of links. Links are
	// marshaled as having index zero, and sets of links as being
	// empty.
	switch descriptor := m.Descriptor(); {
	case codegen.IsLink(descriptor):
		return append(indices, 0)
	case codegen.IsLinkSet(descriptor):
		return indices
	}
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if !m.Has(field) {
			continue
		}
		switch {
		case field.Message() != nil && field.IsList():
			list := m.Get(field).List()
			for j := 0; j < list.Len(); j++ {
				indices = appendLinkIndices(indices, list.Get(j).Message())
			}
		case field.Message() != nil:
			indices = appendLinkIndices(indices, m.Get(field).Message())
		}
	}
	return indices
}

func TestLinkSlots(t *testing.T) {
	// The link slots reported by views of messages should point to
	// the indices of all links contained in them.
	messageTypes := getTestedMessageTypes(t)

	r := rand.New(rand.NewPCG(7, 8))
	sawLinks := false
	for _, mt := range messageTypes {
		conversions, ok := protorecordtest.GetConversions(mt)
		if !ok {
			continue
		}
		parse := conversions.LinkSlots
		for i := 0; i < 20; i++ {
			m := mt.New()
			protorecordtest.FillRandom(r, m, 3)
			data := protorecordtest.MarshalRegular(t, m.Interface())

			expectedIndices := appendLinkIndices(nil, m)
			slots, err := parse(data)
			require.NoError(t, err)
			var actualIndices []uint32
			for _, slot := range slots {
				require.Equal(t, slot.Index, binary.LittleEndian.Uint32(data[slot.Offset:]))
				actualIndices = append(actualIndices, slot.Index)
			}
			// Slots are reported in the order in which
			// fields are stored, which may differ from the
			// order in which they are declared. For example,
			// members of oneofs are stored last by the
			// Protobuf wire format.
			slices.Sort(expectedIndices)
			slices.Sort(actualIndices)
			require.Equal(t, expectedIndices, actualIndices, mt.Descriptor().FullName())
			if len(slots) > 0 {
				sawLinks = true
			}
		}
	}
	require.True(t, sawLinks)
}

func TestLinksInUnknownFields(t *testing.T) {
	// Message types that don't declare any links may still contain
	// them in fields that are unknown to the schema (e.g., because
	// the message was written using a newer version of the schema).
	// Field "scalars" of Nested holds a Scalars message containing
	// a link with index 5 in unknown field 60.
	scalars := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		60: {payload: binary.LittleEndian.AppendUint32(nil, 5), layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
	})
	flagged := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		1: {payload: scalars, layout: protorecord.FieldLayoutLinkOrMessageWithLinks},
	})
	unflagged := appendTestRecord(nil, map[protorecord.FieldNumber]testField{
		1: {payload: scalars},
	})

	registry, err := reflection.NewRegistry(testmessages_pb.TestmessagesFileDescriptor)
	require.NoError(t, err)
	nestedDescriptor, ok := registry.FindMessageByName("bonanza.encoding.protorecord.testmessages.Nested")
	require.True(t, ok)

	t.Run("View", func(t *testing.T) {
		view, err := protorecord.Parse[testmessages_pb.NestedView](flagged, 6)
		require.NoError(t, err)
		require.True(t, view.ContainsLinks())
		require.True(t, view.GetScalars().ContainsLinks())
		require.Equal(t, []protorecord.LinkSlot{{Offset: len(flagged) - 4, Index: 5}}, view.AppendLinkSlots(nil, 0))

		// The index of the link is checked, and the field
		// containing the message needs to be flagged.
		_, err = protorecord.Parse[testmessages_pb.NestedView](flagged, 5)
		require.ErrorContains(t, err, "link index 5 is out of range")
		_, err = protorecord.Parse[testmessages_pb.NestedView](unflagged, 6)
		require.ErrorIs(t, err, protorecord.ErrLinkFlagMismatch)
	})

	t.Run("Dynamic", func(t *testing.T) {
		message, err := reflection.ParseDynamicMessage(nestedDescriptor, flagged, 6)
		require.NoError(t, err)
		require.True(t, message.ContainsLinks())
		require.Equal(t, []protorecord.LinkSlot{{Offset: len(flagged) - 4, Index: 5}}, message.AppendLinkSlots(nil, 0))

		_, err = reflection.ParseDynamicMessage(nestedDescriptor, flagged, 5)
		require.ErrorContains(t, err, "link index 5 is out of range")
		_, err = reflection.ParseDynamicMessage(nestedDescriptor, unflagged, 6)
		require.ErrorIs(t, err, protorecord.ErrLinkFlagMismatch)
	})
}

func TestOneofSharedPayload(t *testing.T) {
	// Builders store the values of all message-typed members of a
	// oneof in a single field. Setting one member to an unset value
	// should only clear the oneof if that member is set.
	scalars := (&testmessages_pb.ScalarsBuilder{}).SetInt32(42).Build()
	b := (&testmessages_pb.NestedBuilder{}).SetChoiceScalars(scalars)
	b.SetChoiceLink(protorecord.Built[testmessages_pb.LinkView]{})
	require.True(t, b.HasChoiceScalars())
	require.False(t, b.HasChoiceLink())
	view, err := protorecord.Parse[testmessages_pb.NestedView](protorecord.BuildPayload[[]byte](b).Marshal(), 0)
	require.NoError(t, err)
	require.Equal(t, testmessages_pb.Nested_ChoiceScalars_case, view.WhichChoice())
	require.Equal(t, int32(42), view.GetChoiceScalars().GetInt32())

	// Setting the member that is set to an unset value clears it.
	b.SetChoiceScalars(protorecord.Built[testmessages_pb.ScalarsView]{})
	require.False(t, b.HasChoiceScalars())
	require.Empty(t, protorecord.BuildPayload[[]byte](b).Marshal())

	// Setting a scalar member replaces a message-typed member.
	b.SetChoiceScalars(scalars).SetText("hello")
	require.False(t, b.HasChoiceScalars())
	view, err = protorecord.Parse[testmessages_pb.NestedView](protorecord.BuildPayload[[]byte](b).Marshal(), 0)
	require.NoError(t, err)
	require.Equal(t, testmessages_pb.Nested_Text_case, view.WhichChoice())
	require.Equal(t, "hello", view.GetText())
}

func TestParseMaximumDepth(t *testing.T) {
	nested := func() *testmessages_pb.NestedBuilder {
		return &testmessages_pb.NestedBuilder{}
	}

	t.Run("Singular", func(t *testing.T) {
		// The maximum depth is the number of levels of nested
		// messages permitted below the message being parsed.
		data := nested().SetChild(nested().SetChild(nested().Build()).Build()).Build().Marshal()
		_, err := (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 2, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		_, err = (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 1, protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "message exceeds maximum nesting depth")
	})

	t.Run("List", func(t *testing.T) {
		// Elements of lists are nested at the same level as
		// singular fields.
		data := nested().SetChildren(protorecord.BuildRepeatedMessage(
			nested().SetChild(nested().Build()).Build(),
			nested().Build(),
		)).Build().Marshal()
		_, err := (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 2, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		_, err = (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 1, protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "message exceeds maximum nesting depth")
	})

	t.Run("ScalarsOnly", func(t *testing.T) {
		// Messages that only contain scalar fields don't have
		// any levels of nested messages.
		data := nested().SetText("hello").Build().Marshal()
		_, err := (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 0, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		_, err = (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), -1, protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "message exceeds maximum nesting depth")
	})

	t.Run("UnknownFields", func(t *testing.T) {
		// Unknown fields containing links are known to hold
		// messages, meaning they are subject to the same limit.
		// Links count as a level, as is the case for known
		// fields.
		data := nested().SetChild(nested().SetChild(nested().
			SetLink((&testmessages_pb.LinkBuilder{}).SetIndex(0).Build()).
			Build()).Build()).Build().Marshal()
		_, err := (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 3, protorecord.UnknownLinkTableSize)
		require.NoError(t, err)
		_, err = (testmessages_pb.NestedView{}).Parse(mustNewRegion(data), 2, protorecord.UnknownLinkTableSize)
		require.ErrorContains(t, err, "message exceeds maximum nesting depth")
		require.NoError(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, 3, protorecord.UnknownLinkTableSize))
		require.ErrorContains(t, protorecord.ValidateLinksOfLayout(mustNewRegion(data), protorecord.FieldLayoutLinkOrMessageWithLinks, 2, protorecord.UnknownLinkTableSize), "message exceeds maximum nesting depth")
	})
}
