package evaluation_test

import (
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The tests in this package use well-known types as keys, values and
// progress messages. As these are declared in packages that we don't
// control, they can't be converted to builders and views generically.
// These functions perform the conversions explicitly.

// toTestBuilder converts a regular message used by the tests to a
// builder, so that it can be stored in the record layout.
func toTestBuilder(m proto.Message) protorecord.PayloadBuilder {
	switch v := m.(type) {
	case *wrapperspb.StringValue:
		return wellknown.NewStringValueBuilderFromProto(v)
	case *wrapperspb.UInt32Value:
		return wellknown.NewUInt32ValueBuilderFromProto(v)
	case *wrapperspb.UInt64Value:
		return wellknown.NewUInt64ValueBuilderFromProto(v)
	default:
		panic(fmt.Sprintf("unsupported message type %T", m))
	}
}

// marshalTestMessage marshals a regular message used by the tests in
// the record layout.
func marshalTestMessage(m proto.Message) []byte {
	return util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](toTestBuilder(m))))
}

// unmarshalTestMessage unmarshals a message used by the tests that is
// stored in the record layout.
func unmarshalTestMessage(b []byte, m proto.Message) error {
	var converted proto.Message
	switch m.(type) {
	case *wrapperspb.StringValue:
		v, err := protorecord.Parse[wellknown.StringValueView](b, protorecord.UnknownLinkTableSize)
		if err != nil {
			return err
		}
		converted = v.ToProto()
	case *wrapperspb.UInt32Value:
		v, err := protorecord.Parse[wellknown.UInt32ValueView](b, protorecord.UnknownLinkTableSize)
		if err != nil {
			return err
		}
		converted = v.ToProto()
	case *wrapperspb.UInt64Value:
		v, err := protorecord.Parse[wellknown.UInt64ValueView](b, protorecord.UnknownLinkTableSize)
		if err != nil {
			return err
		}
		converted = v.ToProto()
	default:
		return fmt.Errorf("unsupported message type %T", m)
	}
	proto.Reset(m)
	proto.Merge(m, converted)
	return nil
}

// newTestKey creates an evaluation key from a regular message.
func newTestKey(m proto.Message) protorecord.Built[model_core_pb.TopLevelAnyView] {
	return model_core.NewTopLevelAny(protoMessageType(m.ProtoReflect().Descriptor()), toTestBuilder(m))
}

// marshalTestTopLevelAny wraps a regular message used by the tests in a
// model_core_pb.TopLevelAny.
func marshalTestTopLevelAny[TMessage proto.Message, TReference any](m model_core.TopLevelMessage[TMessage, TReference]) (model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, TReference], error) {
	return model_core.NewTopLevelMessage(
		model_core.PackAny(protoMessageType(m.Message.ProtoReflect().Descriptor()), toTestBuilder(m.Message)),
		m.OutgoingReferences,
	), nil
}

// protoMessageType returns the type of the messages described by a
// descriptor of a regular message.
func protoMessageType(descriptor protoreflect.MessageDescriptor) protorecord.Built[messagetype_pb.TypeView] {
	packageName := string(descriptor.ParentFile().Package())
	relativeName := strings.TrimPrefix(string(descriptor.FullName()), packageName+".")
	var messages []protorecord.Built[messagetype_pb.Type_MessageView]
	for _, messageName := range strings.Split(relativeName, ".") {
		messages = append(messages, messagetype_pb.NewMessage(messageName))
	}
	return messagetype_pb.NewType(packageName, messages...)
}
