package analysis

import (
	"context"
	"sort"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeModuleWithLocalOverrideRootDirectoryValue(ctx context.Context, key model_analysis_pb.ModuleWithLocalOverrideRootDirectory_KeyView, e ModuleWithLocalOverrideRootDirectoryEnvironment[TReference, TMetadata]) (PatchedModuleWithLocalOverrideRootDirectoryValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedModuleWithLocalOverrideRootDirectoryValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// The build specification lists modules in sorted order.
	modules := buildSpecification.Message.GetModules()
	i, ok := sort.Find(
		modules.Len(),
		func(i int) int { return strings.Compare(key.GetModuleName(), modules.At(i).GetName()) },
	)
	if !ok {
		// No local override for this module. Return an empty
		// value, so that changes to the overrides of other
		// modules don't cause this value to change.
		return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.ModuleWithLocalOverrideRootDirectory_ValueBuilder{}), nil
	}

	rootDirectoryReference := model_core.Patch(e, model_core.Nested(buildSpecification, modules.At(i).GetRootDirectoryReference()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.ModuleWithLocalOverrideRootDirectory_ValueBuilder{}).SetRootDirectoryReference(rootDirectoryReference.Message),
		rootDirectoryReference.Patcher,
	), nil
}
