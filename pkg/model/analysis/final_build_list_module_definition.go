package analysis

import (
	"context"
	"sort"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeFinalBuildListModuleDefinitionValue(ctx context.Context, key model_analysis_pb.FinalBuildListModuleDefinition_KeyView, e FinalBuildListModuleDefinitionEnvironment[TReference, TMetadata]) (PatchedFinalBuildListModuleDefinitionValue[TMetadata], error) {
	buildListValue := e.GetModuleFinalBuildListValue(&model_analysis_pb.ModuleFinalBuildList_KeyBuilder{})
	if !buildListValue.IsSet() {
		return PatchedFinalBuildListModuleDefinitionValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// The final build list is sorted by name, and contains at
	// most one version of each module.
	buildList := buildListValue.Message.GetBuildList()
	i, ok := sort.Find(
		buildList.Len(),
		func(i int) int { return strings.Compare(key.GetModuleName(), buildList.At(i).GetName()) },
	)
	if !ok {
		// The module is not part of the final build list.
		// Return an empty value, so that changes to the versions
		// of other modules don't cause this value to change.
		return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.FinalBuildListModuleDefinition_ValueBuilder{}), nil
	}
	return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.FinalBuildListModuleDefinition_ValueBuilder {
		return (&model_analysis_pb.FinalBuildListModuleDefinition_ValueBuilder{}).SetDefinition(
			model_core.Patch(e, model_core.Nested(buildListValue, buildList.At(i).GetDefinition())).Merge(patcher),
		)
	}), nil
}
