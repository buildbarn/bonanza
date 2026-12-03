package spill

import (
	"context"
	"errors"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
)

// Get the value of a field whose type is an instance of the
// bonanza.model.core.spill.Spillable template. If the value is stored
// inline, it is returned as is. If it is spilled, the spill object is
// loaded, and the value is read from the same field of the message
// contained in it. If the field is not set, a message that is not set
// is returned.
//
// The field is accessed through its generated getter, which is
// typically provided as a method expression (e.g.,
// model_evaluation_pb.GraphletView.GetEvaluation). As spill objects
// contain messages of the same type as the one containing the field,
// the same getter is used for both, and a single reader suffices.
func Get[
	TOuterView messagetype.TemplateArgument[TOuterView],
	TInnerView messagetype.TemplateArgument[TInnerView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, TOuterView],
	outer model_core.Message[TOuterView, TReference],
	getField func(TOuterView) model_core_spill_pb.SpillableView[TOuterView, TInnerView],
) (model_core.Message[TInnerView, TReference], error) {
	field := getField(outer.Message)
	if !field.IsSet() {
		return model_core.Message[TInnerView, TReference]{}, nil
	}
	switch field.WhichLocation() {
	case model_core_spill_pb.Spillable_Inline_case:
		return model_core.Nested(outer, field.GetInline()), nil
	case model_core_spill_pb.Spillable_Spilled_case:
		spillObject, err := model_parser.Dereference(ctx, reader, model_core.Nested(outer, field.GetSpilled()))
		if err != nil {
			return model_core.Message[TInnerView, TReference]{}, err
		}
		spilledField := getField(spillObject.Message)
		if spilledField.WhichLocation() != model_core_spill_pb.Spillable_Inline_case {
			return model_core.Message[TInnerView, TReference]{}, errors.New("field is not stored inline in the spill object it refers to")
		}
		return model_core.Nested(spillObject, spilledField.GetInline()), nil
	default:
		return model_core.Message[TInnerView, TReference]{}, errors.New("field is set, but neither stored inline nor spilled")
	}
}

// GetList is identical to Get(), except that it is used for fields
// whose types are instances of the
// bonanza.model.core.spill.SpillableList alias. Instead of returning
// the list, it returns its elements. If the field is not set, an empty
// list of elements is returned.
func GetList[
	TOuterView messagetype.TemplateArgument[TOuterView],
	TElementView messagetype.TemplateArgument[TElementView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, TOuterView],
	outer model_core.Message[TOuterView, TReference],
	getField func(TOuterView) model_core_spill_pb.SpillableListView[TOuterView, TElementView],
) (model_core.Message[protorecord.RepeatedMessage[TElementView], TReference], error) {
	list, err := Get(ctx, reader, outer, getField)
	if err != nil {
		return model_core.Message[protorecord.RepeatedMessage[TElementView], TReference]{}, err
	}
	return model_core.Nested(list, list.Message.GetElements()), nil
}
