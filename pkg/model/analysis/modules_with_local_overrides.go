package analysis

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeModulesWithLocalOverridesValue(ctx context.Context, key model_analysis_pb.ModulesWithLocalOverrides_KeyView, e ModulesWithLocalOverridesEnvironment[TReference, TMetadata]) (PatchedModulesWithLocalOverridesValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedModulesWithLocalOverridesValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Only extract the names of the modules, so that this value
	// remains stable if the contents of these modules change. The
	// build specification already lists the modules in sorted order.
	modules := buildSpecification.Message.GetModules()
	moduleNames := make([]string, 0, modules.Len())
	for module := range modules.Values() {
		moduleNames = append(moduleNames, module.GetName())
	}
	return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.ModulesWithLocalOverrides_ValueBuilder{}).
		SetModuleNames(protorecord.BuildRepeatedString(moduleNames...))), nil
}
