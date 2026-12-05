package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// protoToView converts a message that is constructed using a builder
// to a view, so that it can be provided to functions that take views.
func protoToView[TView model_format.ViewParser[TView]](builder protorecord.PayloadBuilder) TView {
	return builderToView[TView](builder)
}

// protosToViews converts a list of messages that are constructed using
// builders to views.
func protosToViews[TView messagetype_pb.TemplateArgument[TView], TBuilder protorecord.PayloadBuilder](builders []TBuilder) protorecord.RepeatedMessage[TView] {
	return buildersToViews[TView](builders)
}

func builderToView[TView model_format.ViewParser[TView]](builder protorecord.PayloadBuilder) TView {
	return util.Must(protorecord.Parse[TView](util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](builder))), protorecord.UnknownLinkTableSize))
}

func testMessageBuilderView[TView model_format.ViewParser[TView], TBuilder protorecord.PayloadBuilder, TReference any](m model_core.Message[TBuilder, TReference]) model_core.Message[TView, TReference] {
	return model_core.Nested(m, builderToView[TView](m.Message))
}

// setTestIntList sets a repeated integer field of a builder to the
// provided values. It can be used in combination with method
// expressions of setters.
func setTestIntList[TBuilder any, T protorecord.Integer](builder TBuilder, values []T, set func(TBuilder, protorecord.Built[protorecord.RepeatedInt[T]]) TBuilder) TBuilder {
	return set(builder, protorecord.BuildRepeatedInt(values...))
}

// setTestStrings sets a repeated string field of a builder to the
// provided values. It can be used in combination with method
// expressions of setters.
func setTestStrings[TBuilder any](builder TBuilder, values []string, set func(TBuilder, protorecord.Built[protorecord.RepeatedString]) TBuilder) TBuilder {
	return set(builder, protorecord.BuildRepeatedString(values...))
}

func setTestMessages[TBuilder, TMessage any, TView protorecord.RepeatedMessageElement[TView]](builder TBuilder, messages []TMessage, set func(TBuilder, protorecord.Built[protorecord.RepeatedMessage[TView]]) TBuilder) TBuilder {
	built := make([]protorecord.Built[TView], 0, len(messages))
	for _, message := range messages {
		// Builders are built before being added.
		if b, ok := any(message).(interface {
			Build() protorecord.Built[TView]
		}); ok {
			built = append(built, b.Build())
		} else {
			built = append(built, any(message).(protorecord.Built[TView]))
		}
	}
	return set(builder, protorecord.BuildRepeatedMessage(built...))
}

func requireEqualBuilders(t *testing.T, want, got protorecord.PayloadBuilder) {
	t.Helper()
	require.Equal(t, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](want))), util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](got))))
}

func buildersToViews[TView messagetype_pb.TemplateArgument[TView], TBuilder protorecord.PayloadBuilder](builders []TBuilder) protorecord.RepeatedMessage[TView] {
	elements := make([]protorecord.Built[TView], 0, len(builders))
	for _, builder := range builders {
		elements = append(elements, protorecord.BuildPayload[TView](builder))
	}
	return protorecord.ToView((&list_pb.ListBuilder[TView]{}).SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()).GetElements()
}
