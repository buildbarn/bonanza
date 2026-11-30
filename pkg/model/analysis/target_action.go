package analysis

import (
	"bytes"
	"context"
	"errors"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (*baseComputer[TReference, TMetadata]) ComputeTargetActionValue(ctx context.Context, key model_core.Message[model_analysis_pb.TargetAction_KeyView, TReference], e TargetActionEnvironment[TReference, TMetadata]) (PatchedTargetActionValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	id := key.Message.GetId()
	if !id.IsSet() {
		return PatchedTargetActionValue[TMetadata]{}, errors.New("no target action identifier specified")
	}
	patchedVariant := model_core.Patch(e, model_core.Nested(key, id.GetVariant()))
	configuredTarget := e.GetConfiguredTargetValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
				SetLabel(id.GetLabel()).
				SetVariant(patchedVariant.Message),
			patchedVariant.Patcher,
		),
	)
	if !configuredTarget.IsSet() || !gotAnalysisReaders {
		return PatchedTargetActionValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	actionID := id.GetActionId()
	action, err := btree.FindBySummary(
		ctx,
		analysisReaders.ConfiguredTargetAction,
		model_core.Nested(configuredTarget, configuredTarget.Message.GetActions()),
		configuredTargetActionListSummarizer,
		func(leaf model_analysis_pb.ConfiguredTarget_Value_ActionView) int {
			return bytes.Compare(actionID, leaf.GetId())
		},
		func(firstKey []byte) int {
			return bytes.Compare(actionID, firstKey)
		},
	)
	if err != nil {
		return PatchedTargetActionValue[TMetadata]{}, err
	}
	if !action.IsSet() {
		return PatchedTargetActionValue[TMetadata]{}, errors.New("target does not yield an action with the provided identifier")
	}
	actionLevel := action.Message

	patchedDefinition := model_core.Patch(e, model_core.Nested(action, actionLevel.GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.TargetAction_ValueBuilder{}).SetDefinition(patchedDefinition.Message),
		patchedDefinition.Patcher,
	), nil
}
