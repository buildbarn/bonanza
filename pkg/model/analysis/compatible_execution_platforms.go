package analysis

import (
	"context"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeCompatibleExecutionPlatformsValue(ctx context.Context, key model_analysis_pb.CompatibleExecutionPlatforms_KeyView, e CompatibleExecutionPlatformsEnvironment[TReference, TMetadata]) (PatchedCompatibleExecutionPlatformsValue[TMetadata], error) {
	registeredExecutionPlatforms := e.GetRegisteredExecutionPlatformsValue(&model_analysis_pb.RegisteredExecutionPlatforms_KeyBuilder{})
	if !registeredExecutionPlatforms.IsSet() {
		return PatchedCompatibleExecutionPlatformsValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	allExecutionPlatforms := registeredExecutionPlatforms.Message.GetExecutionPlatforms()
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	var compatibleExecutionPlatforms []protorecord.Built[model_analysis_pb.ExecutionPlatformView]
	for executionPlatform := range allExecutionPlatforms.Values() {
		if constraintsAreCompatible(executionPlatform.GetConstraints().Values(), key.GetConstraints().Values()) {
			compatibleExecutionPlatforms = append(compatibleExecutionPlatforms, model_core.Patch(e, model_core.Nested(registeredExecutionPlatforms, executionPlatform)).Merge(patcher))
		}
	}
	if len(compatibleExecutionPlatforms) == 0 {
		return PatchedCompatibleExecutionPlatformsValue[TMetadata]{}, fmt.Errorf("none of the %d registered execution platforms are compatible with the provided constraints", allExecutionPlatforms.Len())
	}

	return model_core.NewPatchedMessage(
		(&model_analysis_pb.CompatibleExecutionPlatforms_ValueBuilder{}).
			SetExecutionPlatforms(protorecord.BuildRepeatedMessage(compatibleExecutionPlatforms...)),
		patcher,
	), nil
}
