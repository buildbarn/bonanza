package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// protoToView converts a message that is constructed using a builder
// to a view, so that it can be provided to functions that take views.
func protoToView[TView any, TViewPtr model_format.ViewParser[TView]](builder protorecord.MessageBuilder) TView {
	return builderToView[TView, TViewPtr](builder)
}

// protosToViews converts a list of messages that are constructed using
// builders to views.
func protosToViews[TView protorecord.RepeatedElement[TView], TViewPtr model_format.ViewParser[TView], TBuilder protorecord.MessageBuilder](builders []TBuilder) protorecord.Repeated[TView] {
	return buildersToViews[TView, TViewPtr](builders)
}

func builderToView[TView any, TViewPtr model_format.ViewParser[TView]](builder protorecord.MessageBuilder) TView {
	return util.Must(protorecord.Parse[TView, TViewPtr](protorecord.Marshal(builder), protorecord.UnknownLinkTableSize))
}

func testMessageBuilderView[TView any, TViewPtr model_format.ViewParser[TView], TBuilder protorecord.MessageBuilder, TReference any](m model_core.Message[TBuilder, TReference]) model_core.Message[TView, TReference] {
	return model_core.Nested(m, builderToView[TView, TViewPtr](m.Message))
}

func addTestFields[TBuilder, TField, TValue any](builder TBuilder, fields []TField, add func(TBuilder, TValue) TBuilder) TBuilder {
	for _, field := range fields {
		// Builders of message fields are built before being
		// added.
		if b, ok := any(field).(interface{ Build() TValue }); ok {
			add(builder, b.Build())
		} else {
			add(builder, any(field).(TValue))
		}
	}
	return builder
}

func addTestProtoMessages[TBuilder any, TMessage protorecord.MessageBuilder, TValue any](builder TBuilder, messages []TMessage, add func(TBuilder, TValue) TBuilder) TBuilder {
	for _, message := range messages {
		if b, ok := any(message).(interface{ Build() TValue }); ok {
			add(builder, b.Build())
		} else {
			add(builder, any(message).(TValue))
		}
	}
	return builder
}

func requireEqualBuilders(t *testing.T, want, got protorecord.MessageBuilder) {
	t.Helper()
	require.Equal(t, protorecord.Marshal(want), protorecord.Marshal(got))
}

func buildersToViews[TView protorecord.RepeatedElement[TView], TViewPtr model_format.ViewParser[TView], TBuilder protorecord.MessageBuilder](builders []TBuilder) protorecord.Repeated[TView] {
	views := make([]TView, 0, len(builders))
	for _, builder := range builders {
		views = append(views, builderToView[TView, TViewPtr](builder))
	}
	return protorecord.NewRepeatedFromSlice(views)
}
