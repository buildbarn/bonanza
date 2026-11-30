package analysis

import (
	"context"
	"errors"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (*baseComputer[TReference, TMetadata]) ComputeTargetOutputValue(ctx context.Context, key model_core.Message[model_analysis_pb.TargetOutput_KeyView, TReference], e TargetOutputEnvironment[TReference, TMetadata]) (PatchedTargetOutputValue[TMetadata], error) {
	analysisReaders, gotAnalysisReaders := getAnalysisReaders(e)

	patchedVariant := model_core.Patch(e, model_core.Nested(key, key.Message.GetVariant()))
	configuredTarget := e.GetConfiguredTargetValue(
		model_core.NewPatchedMessage(
			(&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
				SetLabel(key.Message.GetLabel()).
				SetVariant(patchedVariant.Message),
			patchedVariant.Patcher,
		),
	)
	if !configuredTarget.IsSet() || !gotAnalysisReaders {
		return PatchedTargetOutputValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	packageRelativePath := key.Message.GetPackageRelativePath()
	output, err := btree.FindBySummary(
		ctx,
		analysisReaders.ConfiguredTargetOutput,
		model_core.Nested(configuredTarget, configuredTarget.Message.GetOutputs()),
		configuredTargetOutputListSummarizer,
		func(leaf model_analysis_pb.ConfiguredTarget_Value_OutputView) int {
			return strings.Compare(packageRelativePath, leaf.GetPackageRelativePath())
		},
		func(firstKey string) int {
			return strings.Compare(packageRelativePath, firstKey)
		},
	)
	if err != nil {
		return PatchedTargetOutputValue[TMetadata]{}, err
	}
	if !output.IsSet() {
		return PatchedTargetOutputValue[TMetadata]{}, errors.New("target does not yield an output with the provided package relative path")
	}
	outputLevel := output.Message

	patchedDefinition := model_core.Patch(e, model_core.Nested(output, outputLevel.GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.TargetOutput_ValueBuilder{}).SetDefinition(patchedDefinition.Message),
		patchedDefinition.Patcher,
	), nil
}
