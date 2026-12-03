package analysis

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeModulesWithMultipleVersionsValue(ctx context.Context, key model_analysis_pb.ModulesWithMultipleVersions_KeyView, e ModulesWithMultipleVersionsEnvironment[TReference, TMetadata]) (PatchedModulesWithMultipleVersionsValue[TMetadata], error) {
	modulesWithOverridesValue := e.GetModulesWithOverridesValue(&model_analysis_pb.ModulesWithOverrides_KeyBuilder{})
	if !modulesWithOverridesValue.IsSet() {
		return PatchedModulesWithMultipleVersionsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	var overridesList []protorecord.Built[model_analysis_pb.OverridesListModuleView]
	for module := range modulesWithOverridesValue.Message.GetOverridesList().Values() {
		if module.GetVersions().Len() > 0 {
			overridesList = append(overridesList, model_core.Patch(e, model_core.Nested(modulesWithOverridesValue, module)).Merge(patcher))
		}
	}
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.ModulesWithMultipleVersions_ValueBuilder{}).SetOverridesList(protorecord.BuildRepeatedMessage(overridesList...)),
		patcher,
	), nil
}

func (baseComputer[TReference, TMetadata]) ComputeModulesWithMultipleVersionsObject(modulesWithMultipleVersionsValue model_core.Message[model_analysis_pb.ModulesWithMultipleVersions_ValueView, TReference]) (map[label.Module]OverrideVersions, error) {
	return parseOverridesList(modulesWithMultipleVersionsValue.Message.GetOverridesList())
}
