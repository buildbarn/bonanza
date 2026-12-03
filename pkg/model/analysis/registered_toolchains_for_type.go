package analysis

import (
	"context"
	"sort"
	"strings"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
)

func (baseComputer[TReference, TMetadata]) ComputeRegisteredToolchainsForTypeValue(ctx context.Context, key model_analysis_pb.RegisteredToolchainsForType_KeyView, e RegisteredToolchainsForTypeEnvironment[TReference, TMetadata]) (PatchedRegisteredToolchainsForTypeValue[TMetadata], error) {
	registeredToolchainsValue := e.GetRegisteredToolchainsValue(&model_analysis_pb.RegisteredToolchains_KeyBuilder{})
	if !registeredToolchainsValue.IsSet() {
		return PatchedRegisteredToolchainsForTypeValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	registeredToolchains := registeredToolchainsValue.Message.GetToolchainTypes()
	if index, ok := sort.Find(
		registeredToolchains.Len(),
		func(i int) int {
			return strings.Compare(key.GetToolchainType(), registeredToolchains.At(i).GetToolchainType())
		},
	); ok {
		// Found one or more toolchains for this type.
		return model_core.MustBuildPatchedMessage(func(patcher *model_core.ReferenceMessagePatcher[TMetadata]) *model_analysis_pb.RegisteredToolchainsForType_ValueBuilder {
			return (&model_analysis_pb.RegisteredToolchainsForType_ValueBuilder{}).SetToolchains(
				model_core.Patch(e, model_core.Nested(registeredToolchainsValue, registeredToolchains.At(index).GetToolchains())).Merge(patcher),
			)
		}), nil
	}

	// No toolchains registered for this type.
	return model_core.NewSimplePatchedMessage[TMetadata](&model_analysis_pb.RegisteredToolchainsForType_ValueBuilder{}), nil
}
