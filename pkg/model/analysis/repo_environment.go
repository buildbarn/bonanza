package analysis

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeRepoEnvironmentValue(ctx context.Context, key model_analysis_pb.RepoEnvironment_KeyView, e RepoEnvironmentEnvironment[TReference, TMetadata]) (PatchedRepoEnvironmentValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedRepoEnvironmentValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	environmentVariables := model_core.Patch(e, model_core.Nested(buildSpecification, buildSpecification.Message.GetRepoEnvironment()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.RepoEnvironment_ValueBuilder{}).SetEnvironmentVariables(environmentVariables.Message),
		environmentVariables.Patcher,
	), nil
}
