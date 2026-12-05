package analysis

import (
	"context"
	"maps"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"
)

func (baseComputer[TReference, TMetadata]) ComputeRepoEnvironmentValue(ctx context.Context, key model_analysis_pb.RepoEnvironment_KeyView, e RepoEnvironmentEnvironment[TReference, TMetadata]) (PatchedRepoEnvironmentValue[TMetadata], error) {
	buildSpecification := e.GetBuildSpecificationValue(&model_analysis_pb.BuildSpecification_KeyBuilder{})
	repoPlatform := e.GetRegisteredRepoPlatformValue(&model_analysis_pb.RegisteredRepoPlatform_KeyBuilder{})
	if !buildSpecification.IsSet() || !repoPlatform.IsSet() {
		return PatchedRepoEnvironmentValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	environment := mergeRepoEnvironment(repoPlatform.Message, buildSpecification.Message.GetRepoEnvironment())
	environmentVariables := make([]protorecord.Built[model_command_pb.EnvironmentVariableView], 0, len(environment))
	for _, name := range slices.Sorted(maps.Keys(environment)) {
		environmentVariables = append(
			environmentVariables,
			(&model_command_pb.EnvironmentVariableBuilder{}).
				SetName(name).
				SetValue(environment[name]).
				Build(),
		)
	}
	return model_core.NewSimplePatchedMessage[TMetadata]((&model_analysis_pb.RepoEnvironment_ValueBuilder{}).
		SetEnvironmentVariables(protorecord.BuildRepeatedMessage(environmentVariables...))), nil
}

// mergeRepoEnvironment returns the environment variables of the repo
// platform, with the ones provided through --repo_env applied on top.
func mergeRepoEnvironment(repoPlatform model_analysis_pb.RegisteredRepoPlatform_ValueView, repoEnv protorecord.RepeatedMessage[model_command_pb.EnvironmentVariableView]) map[string]string {
	environment := map[string]string{}
	for environmentVariable := range repoPlatform.GetRepositoryOsEnviron().Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	for environmentVariable := range repoEnv.Values() {
		environment[environmentVariable.GetName()] = environmentVariable.GetValue()
	}
	return environment
}
