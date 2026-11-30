package analysis

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
)

// addViewsWithoutReferences copies a list of views of messages that
// don't contain any references into a repeated field of a message under
// construction.
func addViewsWithoutReferences[
	TView interface {
		protorecord.RepeatedElement[TView]
		protorecord.VerbatimEmbeddable
	},
	TBuilder any,
](views protorecord.Repeated[TView], add func(protorecord.Built[TView]) TBuilder) {
	for view := range views.Values() {
		add(model_core.EmbedViewWithoutReferences(view))
	}
}

// ptrTo returns a pointer to a copy of a value.
func ptrTo[T any](v T) *T {
	return &v
}
