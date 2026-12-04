package analysis

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/storage/object"
)

// noReferences can be provided to protorecord.NewEmbedded() to embed
// messages that cannot contain any references, either because they are
// lists of scalars, or because they are part of keys of computed
// values, which have no outgoing references.
func noReferences(uint32) *uint32 {
	panic("message that cannot contain references contains references")
}

// addPatchedViews copies a list of views of messages into a repeated
// field of a message under construction. References contained in the
// messages are captured, and registered with the provided
// ReferenceMessagePatcher.
func addPatchedViews[
	TView interface {
		protorecord.RepeatedElement[TView]
		protorecord.Embeddable
	},
	TBuilder any,
	TReference object.BasicReference,
	TMetadata model_core.ReferenceMetadata,
](
	capturer model_core.ExistingObjectCapturer[TReference, TMetadata],
	patcher *model_core.ReferenceMessagePatcher[TMetadata],
	views model_core.Message[protorecord.Repeated[TView], TReference],
	add func(protorecord.Built[TView]) TBuilder,
) {
	for view := range views.Message.Values() {
		add(model_core.Patch(capturer, model_core.Nested(views, view)).Merge(patcher))
	}
}

// ptrTo returns a pointer to a copy of a value.
func ptrTo[T any](v T) *T {
	return &v
}
