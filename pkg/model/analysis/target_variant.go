package analysis

import (
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// targetVariantWithConfiguration uses the reference table of the input
// configuration, so its embedded reference retains its index.
func targetVariantWithConfiguration[TReference any](configuration model_core.Message[model_core_pb.DecodableReferenceView, TReference]) model_core.Message[model_starlark_pb.TargetVariantView, TReference] {
	var variant model_starlark_pb.TargetVariantView
	if configuration.Message.IsSet() {
		variant = protorecord.ToView((&model_starlark_pb.TargetVariantBuilder{}).
			SetConfigurationReference(protorecord.NewEmbedded(configuration.Message, func(oldIndex uint32) *uint32 { return &oldIndex })).
			Build())
	}
	return model_core.Nested(configuration, variant)
}

// newOwnedFileView preserves the reference table of the owning target variant.
func newOwnedFileView[TReference any](variant model_core.Message[model_starlark_pb.TargetVariantView, TReference], owner string, fileType model_starlark_pb.File_Owner_Type, label string) model_core.Message[model_starlark_pb.FileView, TReference] {
	builder := (&model_starlark_pb.FileBuilder{}).
		SetOwner((&model_starlark_pb.File_OwnerBuilder{}).
			SetVariant(protorecord.NewEmbedded(variant.Message, func(oldIndex uint32) *uint32 { return &oldIndex })).
			SetTargetName(owner).
			SetType(fileType).Build()).
		SetLabel(label)
	return model_core.Nested(variant, protorecord.ToView(builder.Build()))
}

// newTargetVariant omits the variant when neither a configuration nor
// any aspects are present, preserving the encoding of evaluation keys.
func newTargetVariant[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	patcher *model_core.ReferenceMessagePatcher[TMetadata],
	capturer model_core.ExistingObjectCapturer[TReference, TMetadata],
	configurationReference protorecord.Built[model_core_pb.DecodableReferenceView],
	aspects model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView], TReference],
) *model_starlark_pb.TargetVariantBuilder {
	return newTargetVariantBuilderWithAspectsPrefix(patcher, capturer, configurationReference, aspects, aspects.Message.Len())
}

// newTargetVariantBuilderWithAspectsPrefix is identical to
// newTargetVariant(), except that only the first aspectsCount
// aspects are included in the variant.
func newTargetVariantBuilderWithAspectsPrefix[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	patcher *model_core.ReferenceMessagePatcher[TMetadata],
	capturer model_core.ExistingObjectCapturer[TReference, TMetadata],
	configurationReference protorecord.Built[model_core_pb.DecodableReferenceView],
	aspects model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.AppliedAspectView], TReference],
	aspectsCount int,
) *model_starlark_pb.TargetVariantBuilder {
	if !configurationReference.IsSet() && aspectsCount == 0 {
		return nil
	}
	createMetadata := model_core.NewExistingObjectMetadataCreator(aspects.OutgoingReferences, capturer)
	embeddedAspects := make([]protorecord.Built[model_starlark_pb.AppliedAspectView], 0, aspectsCount)
	for i, aspect := range aspects.Message.All() {
		if i >= aspectsCount {
			break
		}
		embeddedAspects = append(embeddedAspects, model_core.EmbedView(patcher, model_core.Nested(aspects, aspect), createMetadata))
	}
	return (&model_starlark_pb.TargetVariantBuilder{}).
		SetConfigurationReference(configurationReference).
		SetAspects(protorecord.BuildRepeatedMessage(embeddedAspects...))
}
