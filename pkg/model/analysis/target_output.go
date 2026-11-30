package analysis

import (
	"context"
	"errors"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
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
	output, err := btree.Find(
		ctx,
		analysisReaders.ConfiguredTargetOutput,
		model_core.Nested(configuredTarget, configuredTarget.Message.GetOutputs()),
		func(entry model_core.Message[model_analysis_pb.ConfiguredTargetOutputListView, TReference]) (int, model_core_pb.DecodableReferenceView) {
			switch entry.Message.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				return strings.Compare(packageRelativePath, entry.Message.GetLeaf().GetPackageRelativePath()), model_core_pb.DecodableReferenceView{}
			case model_core_btree_pb.Node_Parent_case:
				parent := entry.Message.GetParent()
				return strings.Compare(packageRelativePath, parent.GetSummary().GetFirstPackageRelativePath()), parent.GetReference()
			default:
				return 0, model_core_pb.DecodableReferenceView{}
			}
		},
	)
	if err != nil {
		return PatchedTargetOutputValue[TMetadata]{}, err
	}
	if !output.IsSet() {
		return PatchedTargetOutputValue[TMetadata]{}, errors.New("target does not yield an output with the provided package relative path")
	}
	outputLevel := output.Message.GetLeaf()
	if !outputLevel.IsSet() {
		return PatchedTargetOutputValue[TMetadata]{}, errors.New("output is not a leaf")
	}

	patchedDefinition := model_core.Patch(e, model_core.Nested(output, outputLevel.GetDefinition()))
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.TargetOutput_ValueBuilder{}).SetDefinition(patchedDefinition.Message),
		patchedDefinition.Patcher,
	), nil
}
