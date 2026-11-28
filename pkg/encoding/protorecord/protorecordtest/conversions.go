package protorecordtest

import (
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Conversions provides access to the code that is generated for a
// message type, so that it can be tested against protobuf-go.
type Conversions struct {
	// The type of the regular message.
	MessageType protoreflect.MessageType
	// Converts a regular message to a builder.
	ToBuilder func(proto.Message) protorecord.MessageBuilder
	// Parses a message stored in the record layout using its view,
	// and converts it to a regular message.
	FromRecord func([]byte) (proto.Message, error)
	// Parses a message stored in the record layout using its view,
	// and returns the locations of the links contained in it.
	LinkSlots func([]byte) ([]protorecord.LinkSlot, error)
}

type testView[TMessage proto.Message] interface {
	ToProto() TMessage
	AppendLinkSlots(dst []protorecord.LinkSlot, offset int) []protorecord.LinkSlot
}

func newConversions[TMessage proto.Message, TView testView[TMessage], TBuilder protorecord.MessageBuilder](toBuilder func(TMessage) TBuilder, parse func([]byte, int) (TView, error)) Conversions {
	var zero TMessage
	return Conversions{
		MessageType: zero.ProtoReflect().Type(),
		ToBuilder: func(m proto.Message) protorecord.MessageBuilder {
			return toBuilder(m.(TMessage))
		},
		FromRecord: func(b []byte) (proto.Message, error) {
			v, err := parse(b, protorecord.UnknownLinkTableSize)
			if err != nil {
				return nil, err
			}
			return v.ToProto(), nil
		},
		LinkSlots: func(b []byte) ([]protorecord.LinkSlot, error) {
			v, err := parse(b, protorecord.UnknownLinkTableSize)
			if err != nil {
				return nil, err
			}
			return v.AppendLinkSlots(nil, 0), nil
		},
	}
}

// conversions contains the conversions of all message types for which
// both regular messages and views and builders are generated: the
// well-known types and the messages declared in testmessages.proto.
var conversions = map[protoreflect.FullName]Conversions{
	"google.protobuf.Any":         newConversions(wellknown.NewAnyBuilderFromProto, protorecord.Parse[wellknown.AnyView]),
	"google.protobuf.BoolValue":   newConversions(wellknown.NewBoolValueBuilderFromProto, protorecord.Parse[wellknown.BoolValueView]),
	"google.protobuf.BytesValue":  newConversions(wellknown.NewBytesValueBuilderFromProto, protorecord.Parse[wellknown.BytesValueView]),
	"google.protobuf.DoubleValue": newConversions(wellknown.NewDoubleValueBuilderFromProto, protorecord.Parse[wellknown.DoubleValueView]),
	"google.protobuf.Duration":    newConversions(wellknown.NewDurationBuilderFromProto, protorecord.Parse[wellknown.DurationView]),
	"google.protobuf.Empty":       newConversions(wellknown.NewEmptyBuilderFromProto, protorecord.Parse[wellknown.EmptyView]),
	"google.protobuf.FloatValue":  newConversions(wellknown.NewFloatValueBuilderFromProto, protorecord.Parse[wellknown.FloatValueView]),
	"google.protobuf.Int32Value":  newConversions(wellknown.NewInt32ValueBuilderFromProto, protorecord.Parse[wellknown.Int32ValueView]),
	"google.protobuf.Int64Value":  newConversions(wellknown.NewInt64ValueBuilderFromProto, protorecord.Parse[wellknown.Int64ValueView]),
	"google.protobuf.StringValue": newConversions(wellknown.NewStringValueBuilderFromProto, protorecord.Parse[wellknown.StringValueView]),
	"google.protobuf.Timestamp":   newConversions(wellknown.NewTimestampBuilderFromProto, protorecord.Parse[wellknown.TimestampView]),
	"google.protobuf.UInt32Value": newConversions(wellknown.NewUInt32ValueBuilderFromProto, protorecord.Parse[wellknown.UInt32ValueView]),
	"google.protobuf.UInt64Value": newConversions(wellknown.NewUInt64ValueBuilderFromProto, protorecord.Parse[wellknown.UInt64ValueView]),
	"google.rpc.Status":           newConversions(wellknown.NewStatusBuilderFromProto, protorecord.Parse[wellknown.StatusView]),

	"bonanza.encoding.protorecord.testmessages.Annotation":       newConversions(testmessages_pb.NewAnnotationBuilderFromProto, protorecord.Parse[testmessages_pb.AnnotationView]),
	"bonanza.encoding.protorecord.testmessages.ExplicitPresence": newConversions(testmessages_pb.NewExplicitPresenceBuilderFromProto, protorecord.Parse[testmessages_pb.ExplicitPresenceView]),
	"bonanza.encoding.protorecord.testmessages.Link":             newConversions(testmessages_pb.NewLinkBuilderFromProto, protorecord.Parse[testmessages_pb.LinkView]),
	"bonanza.encoding.protorecord.testmessages.LinkSet":          newConversions(testmessages_pb.NewLinkSetBuilderFromProto, protorecord.Parse[testmessages_pb.LinkSetView]),
	"bonanza.encoding.protorecord.testmessages.Nested":           newConversions(testmessages_pb.NewNestedBuilderFromProto, protorecord.Parse[testmessages_pb.NestedView]),
	"bonanza.encoding.protorecord.testmessages.RepeatedScalars":  newConversions(testmessages_pb.NewRepeatedScalarsBuilderFromProto, protorecord.Parse[testmessages_pb.RepeatedScalarsView]),
	"bonanza.encoding.protorecord.testmessages.Scalars":          newConversions(testmessages_pb.NewScalarsBuilderFromProto, protorecord.Parse[testmessages_pb.ScalarsView]),
}

// GetConversions returns the conversions of a message type, if
// regular messages, views and builders are generated for it.
func GetConversions(mt protoreflect.MessageType) (Conversions, bool) {
	c, ok := conversions[mt.Descriptor().FullName()]
	return c, ok
}

// AllConversions returns the conversions of all message types for
// which regular messages, views and builders are generated, sorted by
// the full name of the message type.
func AllConversions() []Conversions {
	all := make([]Conversions, 0, len(conversions))
	for _, name := range slices.Sorted(maps.Keys(conversions)) {
		all = append(all, conversions[name])
	}
	return all
}

// FillRandom sets random fields of a message, recursing into nested
// messages up to a given depth.
func FillRandom(r *rand.Rand, m protoreflect.Message, depth int) {
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if r.IntN(2) == 0 {
			continue
		}
		switch {
		case field.IsMap():
			mapValue := m.Mutable(field).Map()
			for j := r.IntN(3); j > 0; j-- {
				key := randomScalar(r, field.MapKey()).MapKey()
				if field.MapValue().Kind() == protoreflect.MessageKind {
					value := mapValue.NewValue()
					if depth > 0 {
						FillRandom(r, value.Message(), depth-1)
					}
					mapValue.Set(key, value)
				} else {
					mapValue.Set(key, randomScalar(r, field.MapValue()))
				}
			}
		case field.IsList():
			list := m.Mutable(field).List()
			for j := r.IntN(4); j > 0; j-- {
				if field.Kind() == protoreflect.MessageKind {
					element := list.NewElement()
					if depth > 0 {
						FillRandom(r, element.Message(), depth-1)
					}
					list.Append(element)
				} else {
					list.Append(randomScalar(r, field))
				}
			}
		case field.Kind() == protoreflect.MessageKind:
			value := m.NewField(field)
			if depth > 0 {
				FillRandom(r, value.Message(), depth-1)
			}
			m.Set(field, value)
		default:
			m.Set(field, randomScalar(r, field))
		}
	}
}

var randomStrings = []string{"", "a", "hello", "héllo wörld", "日本語", "\x00", strings.Repeat("x", 300)}

func randomScalar(r *rand.Rand, field protoreflect.FieldDescriptor) protoreflect.Value {
	switch field.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(r.IntN(2) == 0)
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32(int32(r.Uint32()))
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64(int64(r.Uint64()))
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32(r.Uint32())
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64(r.Uint64())
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32(r.Float32())
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(r.Float64())
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(randomStrings[r.IntN(len(randomStrings))])
	case protoreflect.BytesKind:
		b := make([]byte, r.IntN(20))
		for i := range b {
			b[i] = byte(r.Uint32())
		}
		return protoreflect.ValueOfBytes(b)
	case protoreflect.EnumKind:
		values := field.Enum().Values()
		return protoreflect.ValueOfEnum(values.Get(r.IntN(values.Len())).Number())
	default:
		panic("unsupported kind")
	}
}

// MarshalRegular marshals a regular message in the record layout, so
// that it can be parsed using the view of its type.
func MarshalRegular(t testing.TB, m proto.Message) []byte {
	c, ok := conversions[m.ProtoReflect().Descriptor().FullName()]
	require.True(t, ok, "no conversions for message type %s", m.ProtoReflect().Descriptor().FullName())
	return c.ToBuilder(m).AppendTo(nil)
}
