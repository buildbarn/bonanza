package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestResolvedToolchains(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	const toolchainType = "@@rules+//toolchains:type"
	toolchainConstraint := []*model_analysis_pb.ConstraintBuilder{
		(&model_analysis_pb.ConstraintBuilder{}).
			SetSetting("@@platforms//os:os").
			SetValue("@@platforms//os:linux"),
	}

	newEnvironment := func(compatibleToolchains []*model_analysis_pb.RegisteredToolchainBuilder) *MockResolvedToolchainsEnvironmentForTesting {
		e := NewMockResolvedToolchainsEnvironmentForTesting(ctrl)
		e.EXPECT().GetCompatibleExecutionPlatformsValue(
			eqKey(&model_analysis_pb.CompatibleExecutionPlatforms_KeyBuilder{}),
		).Return(testMessageBuilderView[model_analysis_pb.CompatibleExecutionPlatforms_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CompatibleExecutionPlatforms_ValueBuilder{}).
			SetExecutionPlatforms(protorecord.BuildRepeatedMessage((&model_analysis_pb.ExecutionPlatformBuilder{}).
				SetLabel("@@platforms//host").Build())))))
		e.EXPECT().GetVisibleTargetValue(
			eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.VisibleTarget_KeyBuilder {
				return (&model_analysis_pb.VisibleTarget_KeyBuilder{}).
					SetFromPackage("@@rules+//toolchains").
					SetToLabel(toolchainType)
			}),
		).Return(testMessageBuilderView[model_analysis_pb.VisibleTarget_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.VisibleTarget_ValueBuilder{}).
			SetLabel(toolchainType))))
		e.EXPECT().GetCompatibleToolchainsForTypeValue(
			eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.CompatibleToolchainsForType_KeyBuilder {
				return (&model_analysis_pb.CompatibleToolchainsForType_KeyBuilder{}).
					SetToolchainType(toolchainType)
			}),
		).Return(testMessageBuilderView[model_analysis_pb.CompatibleToolchainsForType_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(&model_analysis_pb.CompatibleToolchainsForType_ValueBuilder{}, compatibleToolchains, (*model_analysis_pb.CompatibleToolchainsForType_ValueBuilder).SetToolchains))))
		return e
	}
	expectToolchainTypeInfo := func(e *MockResolvedToolchainsEnvironmentForTesting, noMatchError string) {
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetTargetProviderValue(
			eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetProvider_KeyBuilder {
				return (&model_analysis_pb.TargetProvider_KeyBuilder{}).
					SetLabel(toolchainType).
					SetProviderIdentifier("@@builtins_core+//:exports.bzl%ToolchainTypeInfo")
			}),
		).Return(testMessageBuilderView[model_analysis_pb.TargetProvider_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.TargetProvider_ValueBuilder{}).
			SetFields((&model_starlark_pb.Struct_FieldsBuilder{}).
				SetKeys(protorecord.BuildRepeatedString("no_match_error", "type_label")).
				SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(newStringValue(noMatchError).Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf((&model_starlark_pb.ValueBuilder{}).
						SetLabel(toolchainType).Build()).Build())).Build()))))
	}
	compute := func(e *MockResolvedToolchainsEnvironmentForTesting, mandatory bool) (*model_analysis_pb.ResolvedToolchains_ValueBuilder, error) {
		value, err := bct.computer.ComputeResolvedToolchainsValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.ResolvedToolchains_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(&model_analysis_pb.ResolvedToolchains_KeyBuilder{}, []*model_starlark_pb.ToolchainTypeBuilder{(&model_starlark_pb.ToolchainTypeBuilder{}).
				SetToolchainType(toolchainType).
				SetMandatory(mandatory)}, (*model_analysis_pb.ResolvedToolchains_KeyBuilder).SetToolchains))),
			e,
		)
		return value.Message, err
	}

	t.Run("OptionalWithoutToolchains", func(t *testing.T) {
		// Optional toolchain types without any toolchains
		// should resolve to the empty string. There is no need
		// to load the toolchain type's ToolchainTypeInfo.
		e := newEnvironment(nil)

		value, err := compute(e, false)
		require.NoError(t, err)
		requireEqualBuilders(t, setTestStrings((&model_analysis_pb.ResolvedToolchains_ValueBuilder{}).
			SetPlatformLabel("@@platforms//host"), []string{""}, (*model_analysis_pb.ResolvedToolchains_ValueBuilder).SetToolchainIdentifiers), value)
	})

	t.Run("MandatoryWithoutToolchains", func(t *testing.T) {
		e := newEnvironment(nil)
		expectToolchainTypeInfo(e, "")

		_, err := compute(e, true)
		require.EqualError(t, err, "dependency on toolchain type \"@@rules+//toolchains:type\" is mandatory, but no toolchains exist that are compatible with the target")
	})

	t.Run("MandatoryWithoutToolchainsNoMatchError", func(t *testing.T) {
		// If toolchain_type(no_match_error = ...) is provided,
		// its value should be appended to the error message.
		e := newEnvironment(nil)
		expectToolchainTypeInfo(e, "Please install the frobnicator")

		_, err := compute(e, true)
		require.EqualError(t, err, "dependency on toolchain type \"@@rules+//toolchains:type\" is mandatory, but no toolchains exist that are compatible with the target: Please install the frobnicator")
	})

	t.Run("MandatoryWithoutCompatibleExecutionPlatformNoMatchError", func(t *testing.T) {
		// The same holds if toolchains exist, but none of them
		// are compatible with any of the execution platforms.
		e := newEnvironment([]*model_analysis_pb.RegisteredToolchainBuilder{
			(&model_analysis_pb.RegisteredToolchainBuilder{}).
				SetCompatibleWith(setTestMessages(&model_analysis_pb.RegisteredToolchain_CompatibleWithBuilder{}, toolchainConstraint, (*model_analysis_pb.RegisteredToolchain_CompatibleWithBuilder).SetExec).Build()).
				SetToolchain("@@rules+//toolchains:linux"),
		})
		expectToolchainTypeInfo(e, "Please install the frobnicator")

		_, err := compute(e, true)
		require.EqualError(t, err, "dependency on toolchain type \"@@rules+//toolchains:type\" is mandatory, but none of the 1 toolchains that are compatible with the target are also compatible with any of the 1 execution platforms: Please install the frobnicator")
	})
}
