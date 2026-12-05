package analysis

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeModuleRegistryUrlsValue(ctx context.Context, key model_analysis_pb.ModuleRegistryUrls_KeyView, e ModuleRegistryUrlsEnvironment[TReference, TMetadata]) (PatchedModuleRegistryUrlsValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedModuleRegistryUrlsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.ModuleRegistryUrls_ValueBuilder{}).
		SetRegistryUrls(protorecord.NewEmbedded(buildSpecification.Message.GetModuleRegistryUrls(), noReferences))), nil
}
