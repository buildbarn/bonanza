package analysis

import (
	"context"
	"fmt"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
)

func (c *baseComputer[TReference, TMetadata]) ComputeEmptyDefaultInfoValue(ctx context.Context, key model_analysis_pb.EmptyDefaultInfo_KeyView, e EmptyDefaultInfoEnvironment[TReference, TMetadata]) (PatchedEmptyDefaultInfoValue[TMetadata], error) {
	starlarkValueEncoders, gotStarlarkValueEncoders := getStarlarkValueEncoders(e)

	valueEncodingOptionsFactory, err := c.newValueEncodingOptionsFactory(e, starlarkValueEncoders)
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, err
	}

	allBuiltinsModulesNames := e.GetBuiltinsModuleNamesValue(&model_analysis_pb.BuiltinsModuleNames_KeyBuilder{})
	defaultInfoProviderIdentifierStr := defaultInfoProviderIdentifier.String()
	defaultInfoProviderValue := e.GetCompiledBzlFileGlobalValue((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).
		SetIdentifier(defaultInfoProviderIdentifierStr))
	if !allBuiltinsModulesNames.IsSet() || !defaultInfoProviderValue.IsSet() || !gotStarlarkValueEncoders {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, evaluation.ErrMissingDependency
	}

	// Construct the provider object.
	defaultInfoProviderGlobal := defaultInfoProviderValue.Message.GetGlobal()
	if defaultInfoProviderGlobal.WhichKind() != model_starlark_pb.Value_Provider_case {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, fmt.Errorf("%#v is not a provider", defaultInfoProviderIdentifierStr)
	}
	defaultInfoProvider, err := model_starlark.DecodeProvider[TReference, TMetadata](model_core.Nested(defaultInfoProviderValue, defaultInfoProviderGlobal.GetProvider()))
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, fmt.Errorf("failed to decode provider %#v: %w", defaultInfoProviderIdentifierStr, err)
	}

	// Call into the DefaultInfo provider to create a new instance.
	thread, err := c.newStarlarkThread(ctx, e, starlarkValueEncoders, allBuiltinsModulesNames.Message.GetBuiltinsModuleNames().ToSlice())
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, err
	}
	identifierGenerator, err := c.getReferenceEqualIdentifierGeneratorForKey(keyMessageTypeEmptyDefaultInfo, key.Raw())
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, fmt.Errorf("failed to obtain identifier generator for reference equal values: %w", err)
	}
	thread.SetLocal(model_starlark.ReferenceEqualIdentifierGeneratorKey, identifierGenerator)

	defaultInfo, err := defaultInfoProvider.Instantiate(thread, eval.Args{})
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, formatStarlarkError(err)
	}

	// Encode the DefaultInfo provider instance.
	encodedDefaultInfoBuilder, err := defaultInfo.Encode(thread, nil, valueEncodingOptionsFactory.newValueEncodingOptions(ctx, nil))
	if err != nil {
		return PatchedEmptyDefaultInfoValue[TMetadata]{}, fmt.Errorf("failed to encode DefaultInfo provider instance: %w", err)
	}
	return model_core.NewPatchedMessage(
		(&model_analysis_pb.EmptyDefaultInfo_ValueBuilder{}).SetDefaultInfo(encodedDefaultInfoBuilder.Message.Build()),
		encodedDefaultInfoBuilder.Patcher,
	), nil
}
