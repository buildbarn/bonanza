package analysis

import (
	"context"
	"sort"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeTargetProviderValue(ctx context.Context, key model_core.Message[model_analysis_pb.TargetProvider_KeyView, TReference], e TargetProviderEnvironment[TReference, TMetadata]) (PatchedTargetProviderValue[TMetadata], error) {
	targetProviders := e.GetTargetProvidersValue(
		model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.TargetProviders_KeyBuilder {
			return (&model_analysis_pb.TargetProviders_KeyBuilder{}).
				SetLabel(key.Message.GetLabel()).
				SetVariant(model_core.Patch(e, model_core.Nested(key, key.Message.GetVariant())).Merge(patcher))
		}),
	)
	if !targetProviders.IsSet() {
		return PatchedTargetProviderValue[TMetadata]{}, model_evaluation.ErrMissingDependency
	}

	providerIdentifier := key.Message.GetProviderIdentifier()
	providerInstances := targetProviders.Message.GetProviderInstances()
	if providerIndex, ok := sort.Find(
		providerInstances.Len(),
		func(i int) int {
			return strings.Compare(providerIdentifier, providerInstances.At(i).GetProviderInstanceProperties().GetProviderIdentifier())
		},
	); ok {
		fields := model_core.Patch(e, model_core.Nested(targetProviders, providerInstances.At(providerIndex).GetFields()))
		return model_core.NewPatchedMessage(
			(&model_analysis_pb.TargetProvider_ValueBuilder{}).SetFields(fields.Message),
			fields.Patcher,
		), nil
	}
	return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.TargetProvider_ValueBuilder{}), nil
}
