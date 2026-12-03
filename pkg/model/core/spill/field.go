package spill

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
)

// Field of a message under construction whose type is an instance of
// the bonanza.model.core.spill.Spillable template, together with its
// value. Fields are provided to Build(), which decides whether their
// values are stored inline or spilled. Instances can be created using
// NewField() and NewListField().
type Field[TBuilderPtr any, TOuterView any, TMetadata model_core.ReferenceMetadata] interface {
	getValue() protorecord.Built[[]byte]
	getPatcher() *model_core.ReferenceMessagePatcher[TMetadata]
	getFieldNumber() protorecord.FieldNumber
	getInlineSizeBytes() int
	setInline(b TBuilderPtr)
	setSpilled(b TBuilderPtr, reference protorecord.Built[model_core_pb.DecodableReferenceView])
}

// field is the implementation of Field for fields that have a value.
// In addition to the type parameters of Field, it is parameterized by
// the type of the field's value, which differs between the fields of a
// message.
type field[
	TBuilder any,
	TBuilderPtr interface {
		*TBuilder
		protorecord.PayloadBuilder
	},
	TOuterView messagetype.TemplateArgument[TOuterView],
	TInnerView messagetype.TemplateArgument[TInnerView],
	TMetadata model_core.ReferenceMetadata,
] struct {
	setter func(TBuilderPtr, protorecord.Built[model_core_spill_pb.SpillableView[TOuterView, TInnerView]]) TBuilderPtr
	value  model_core.PatchedMessage[protorecord.Built[TInnerView], TMetadata]
}

// NewField creates a Field, given the generated setter of the field
// and its value. The setter is typically provided as a method
// expression (e.g., (*model_evaluation_pb.GraphletBuilder).SetEvaluation).
// As the type of the setter determines the type arguments of the
// field, this ensures that the message containing the field is used
// as the outer type of the Spillable.
//
// If the value is not set, the field is left unset.
func NewField[
	TBuilder any,
	TBuilderPtr interface {
		*TBuilder
		protorecord.PayloadBuilder
	},
	TOuterView messagetype.TemplateArgument[TOuterView],
	TInnerView messagetype.TemplateArgument[TInnerView],
	TMetadata model_core.ReferenceMetadata,
](
	setter func(TBuilderPtr, protorecord.Built[model_core_spill_pb.SpillableView[TOuterView, TInnerView]]) TBuilderPtr,
	value model_core.PatchedMessage[protorecord.Built[TInnerView], TMetadata],
) Field[TBuilderPtr, TOuterView, TMetadata] {
	if !value.Message.IsSet() {
		// A value that is not set can't contain any references,
		// meaning its patcher does not need to be discarded.
		return noField[TBuilderPtr, TOuterView, TMetadata]{}
	}
	return &field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]{
		setter: setter,
		value:  value,
	}
}

// NewListField creates a Field for a field whose type is an instance of
// the bonanza.model.core.spill.SpillableList alias, which is typically
// used to store the root of a B-tree. The list of elements is provided,
// and is wrapped in a List message by NewListField.
//
// If the list is empty, the field is left unset, so that empty lists
// are always encoded the same way.
func NewListField[
	TBuilder any,
	TBuilderPtr interface {
		*TBuilder
		protorecord.PayloadBuilder
	},
	TOuterView messagetype.TemplateArgument[TOuterView],
	TElementView messagetype.TemplateArgument[TElementView],
	TMetadata model_core.ReferenceMetadata,
](
	setter func(TBuilderPtr, protorecord.Built[model_core_spill_pb.SpillableListView[TOuterView, TElementView]]) TBuilderPtr,
	elements model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[TElementView]], TMetadata],
) Field[TBuilderPtr, TOuterView, TMetadata] {
	if !elements.Message.IsSet() {
		// An empty list can't contain any references, meaning
		// its patcher does not need to be discarded.
		return noField[TBuilderPtr, TOuterView, TMetadata]{}
	}
	return &field[TBuilder, TBuilderPtr, TOuterView, list_pb.ListView[TElementView], TMetadata]{
		setter: setter,
		value: model_core.NewPatchedMessage(
			(&list_pb.ListBuilder[TElementView]{}).SetElements(elements.Message).Build(),
			elements.Patcher,
		),
	}
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) getValue() protorecord.Built[[]byte] {
	return f.value.Message.Untyped()
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) getPatcher() *model_core.ReferenceMessagePatcher[TMetadata] {
	return f.value.Patcher
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) getFieldNumber() protorecord.FieldNumber {
	return protorecord.FieldNumberForSetter(f.setter)
}

// getInlineSizeBytes returns the size of the Spillable if the value is
// stored inline, not including the size of the value's outgoing
// references.
func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) getInlineSizeBytes() int {
	return f.newInline().SizeBytes()
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) setInline(b TBuilderPtr) {
	f.setter(b, f.newInline())
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) setSpilled(b TBuilderPtr, reference protorecord.Built[model_core_pb.DecodableReferenceView]) {
	f.setter(b, (&model_core_spill_pb.SpillableBuilder[TOuterView, TInnerView]{}).
		SetSpilled(reference).
		Build())
}

func (f *field[TBuilder, TBuilderPtr, TOuterView, TInnerView, TMetadata]) newInline() protorecord.Built[model_core_spill_pb.SpillableView[TOuterView, TInnerView]] {
	return (&model_core_spill_pb.SpillableBuilder[TOuterView, TInnerView]{}).
		SetInline(f.value.Message).
		Build()
}

// noField is the implementation of Field for fields that don't have a
// value. As their values are not set, Build() leaves them unset.
type noField[TBuilderPtr any, TOuterView any, TMetadata model_core.ReferenceMetadata] struct{}

func (noField[TBuilderPtr, TOuterView, TMetadata]) getValue() protorecord.Built[[]byte] {
	return protorecord.Built[[]byte]{}
}

func (noField[TBuilderPtr, TOuterView, TMetadata]) getPatcher() *model_core.ReferenceMessagePatcher[TMetadata] {
	return nil
}

func (noField[TBuilderPtr, TOuterView, TMetadata]) getFieldNumber() protorecord.FieldNumber {
	panic("field without a value is not set by Build()")
}

func (noField[TBuilderPtr, TOuterView, TMetadata]) getInlineSizeBytes() int {
	panic("field without a value has no inline size")
}

func (noField[TBuilderPtr, TOuterView, TMetadata]) setInline(b TBuilderPtr) {
	panic("field without a value cannot be stored inline")
}

func (noField[TBuilderPtr, TOuterView, TMetadata]) setSpilled(b TBuilderPtr, reference protorecord.Built[model_core_pb.DecodableReferenceView]) {
	panic("field without a value cannot be spilled")
}
