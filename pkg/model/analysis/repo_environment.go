package analysis

import (
	"context"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeRepoEnvironmentValue(ctx context.Context, key model_analysis_pb.RepoEnvironment_KeyView, e RepoEnvironmentEnvironment[TReference, TMetadata]) (PatchedRepoEnvironmentValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	if !buildSpecification.IsSet() {
		return PatchedRepoEnvironmentValue[TMetadata]{}, evaluation.ErrMissingDependency
	}
	return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.RepoEnvironment_ValueBuilder{}).
		SetEnvironmentVariables(protorecord.NewEmbedded(buildSpecification.Message.GetRepoEnvironment(), noReferences))), nil
}

// getRepoEnvironmentVariables returns the environment variables that
// are announced through repository_os.environ and set when running
// commands through execute() and which(). These are the ones of the
// repo platform, with the ones provided through --repo_env applied on
// top.
func getRepoEnvironmentVariables(repoPlatform model_analysis_pb.RegisteredRepoPlatform_ValueView, repoEnvironment model_analysis_pb.RepoEnvironment_ValueView) map[string]string {
	environment := map[string]string{}
	for environmentVariable := range repoPlatform.GetRepositoryOsEnviron().Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	for environmentVariable := range repoEnvironment.GetEnvironmentVariables().Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	return environment
}
