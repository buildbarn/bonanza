package reflection_test

import (
	"math"
	"math/rand/v2"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// dynamicScalarToProtoreflect converts a scalar value obtained through
// a DynamicMessage to the equivalent value used by protobuf-go.
func dynamicScalarToProtoreflect(fd protoreflect.FieldDescriptor, v reflection.DynamicValue) protoreflect.Value {
	switch fd.Kind() {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(v.Bool())
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32(int32(v.Int()))
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64(v.Int())
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32(uint32(v.Uint()))
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64(v.Uint())
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32(float32(v.Float()))
	case protoreflect.DoubleKind:
		return protoreflect.ValueOfFloat64(v.Float())
	case protoreflect.StringKind:
		return protoreflect.ValueOfString(v.String())
	case protoreflect.BytesKind:
		return protoreflect.ValueOfBytes(v.Bytes())
	case protoreflect.EnumKind:
		return protoreflect.ValueOfEnum(protoreflect.EnumNumber(v.Enum()))
	default:
		panic("not a scalar kind")
	}
}

func requireEqualDynamicValue(t *testing.T, fd protoreflect.FieldDescriptor, expected protoreflect.Value, actual reflection.DynamicValue) {
	if fd.Kind() == protoreflect.MessageKind {
		requireEqualDynamicMessage(t, expected.Message(), actual.Message())
		return
	}
	actualValue := dynamicScalarToProtoreflect(fd, actual)
	switch fd.Kind() {
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		// Compare floats bitwise, so that NaNs compare equal.
		require.Equal(t, math.Float64bits(expected.Float()), math.Float64bits(actualValue.Float()), fd.FullName())
	default:
		require.True(t, expected.Equal(actualValue), "%s: %v != %v", fd.FullName(), expected, actualValue)
	}
}

func requireEqualDynamicMessage(t *testing.T, expected protoreflect.Message, actual reflection.DynamicMessage) {
	require.True(t, actual.IsSet())
	fields := expected.Descriptor().Fields()
	presentFields := 0
	for i := range fields.Len() {
		fd := fields.Get(i)
		actualField, ok := actual.Descriptor().FieldByNumber(protorecord.Number(fd.Number()))
		require.True(t, ok, fd.FullName())
		switch {
		case fd.IsMap():
			expectedMap := expected.Get(fd).Map()
			actualEntries := actual.GetList(actualField)
			require.Equal(t, expectedMap.Len(), actualEntries.Len(), fd.FullName())
			keyField, valueField := actualField.MapKey(), actualField.MapValue()
			for entry := range actualEntries.All() {
				entryMessage := entry.Message()
				key := dynamicScalarToProtoreflect(fd.MapKey(), entryMessage.Get(keyField)).MapKey()
				require.True(t, expectedMap.Has(key), fd.FullName())
				requireEqualDynamicValue(t, fd.MapValue(), expectedMap.Get(key), entryMessage.Get(valueField))
			}
		case fd.IsList():
			expectedList := expected.Get(fd).List()
			actualList := actual.GetList(actualField)
			require.Equal(t, expectedList.Len(), actualList.Len(), fd.FullName())
			for j := range expectedList.Len() {
				requireEqualDynamicValue(t, fd, expectedList.Get(j), actualList.At(j))
			}
		default:
			require.Equal(t, expected.Has(fd), actual.Has(actualField), fd.FullName())
			if expected.Has(fd) {
				requireEqualDynamicValue(t, fd, expected.Get(fd), actual.Get(actualField))
			} else if fd.Kind() == protoreflect.MessageKind {
				require.False(t, actual.Get(actualField).Message().IsSet())
			}
		}
		if actual.Has(actualField) {
			presentFields++
		}
	}

	// Fields() should yield exactly the fields that are present.
	iteratedFields := 0
	for fd := range actual.Fields() {
		require.True(t, actual.Has(fd))
		iteratedFields++
	}
	require.Equal(t, presentFields, iteratedFields)
}

func TestDynamicMessage(t *testing.T) {
	// Accessing messages through DynamicMessage should yield the
	// same values as protobuf-go.
	registry := newTestRegistry(t)
	r := rand.New(rand.NewPCG(5, 6))
	messageTypes := 0
	for _, conversions := range protorecordtest.AllConversions() {
		mt := conversions.MessageType
		fullName := string(mt.Descriptor().FullName())
		parseView := conversions.LinkSlots
		descriptor, ok := registry.FindMessageByName(fullName)
		require.True(t, ok, fullName)
		messageTypes++
		for i := 0; i < 20; i++ {
			m := mt.New()
			protorecordtest.FillRandom(r, m, 3)
			data := protorecordtest.MarshalRegular(t, m.Interface())
			dynamic, err := reflection.ParseDynamicMessage(descriptor, data, protorecord.UnknownLinkTableSize)
			require.NoError(t, err, fullName)
			require.Equal(t, string(data), string(dynamic.Raw()))
			requireEqualDynamicMessage(t, m, dynamic)

			// Links should be located in the same way as by the generated views.
			expectedSlots, err := parseView(data)
			require.NoError(t, err)
			require.Equal(t, expectedSlots, dynamic.AppendLinkSlots(nil, 0), fullName)
			require.Equal(t, len(expectedSlots) > 0, dynamic.ContainsLinks(), fullName)
		}
	}
	// Only messages for which protoc-gen-go generates code can be
	// tested against protobuf-go. These include the well-known
	// types and the messages declared in testmessages.proto.
	require.Greater(t, messageTypes, 20)
}

func TestDynamicMessageValidation(t *testing.T) {
	// DynamicMessage should accept all data that is accepted by
	// the generated views. It may accept data that is not stored in
	// its canonical form, which the views reject.
	registry := newTestRegistry(t)
	r := rand.New(rand.NewPCG(9, 10))
	accepted, rejected := 0, 0
	for _, conversions := range protorecordtest.AllConversions() {
		mt := conversions.MessageType
		fullName := string(mt.Descriptor().FullName())
		convert := conversions.FromRecord
		descriptor, ok := registry.FindMessageByName(fullName)
		require.True(t, ok, fullName)
		for i := 0; i < 20; i++ {
			m := mt.New()
			protorecordtest.FillRandom(r, m, 3)
			data := protorecordtest.MarshalRegular(t, m.Interface())
			if len(data) == 0 {
				continue
			}
			corrupted := append([]byte(nil), data...)
			for j := r.IntN(3); j >= 0; j-- {
				corrupted[r.IntN(len(corrupted))] = byte(r.Uint32())
			}
			if _, err := convert(corrupted); err == nil {
				accepted++
				_, err := reflection.ParseDynamicMessage(descriptor, corrupted, protorecord.UnknownLinkTableSize)
				require.NoError(t, err, fullName)
			} else {
				rejected++
			}
		}
	}
	// Ensure the test exercises both outcomes.
	require.Greater(t, accepted, 100)
	require.Greater(t, rejected, 100)
}
