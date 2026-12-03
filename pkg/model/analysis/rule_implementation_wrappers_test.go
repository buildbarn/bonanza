package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestRuleImplementationWrappers(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	expectIdentifiers := func(e *MockRuleImplementationWrappersEnvironmentForTesting) {
		e.EXPECT().GetRuleImplementationWrappersIdentifiersValue(gomock.Any()).
			Return(testMessageBuilderView[model_analysis_pb.RuleImplementationWrappersIdentifiers_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.RuleImplementationWrappersIdentifiers_ValueBuilder{}).
				SetRuleIdentifier("@@rules+//:wrappers.bzl%rule_wrapper").
				SetSubruleIdentifier("@@rules+//:wrappers.bzl%subrule_wrapper").
				SetAspectIdentifier("@@rules+//:wrappers.bzl%aspect_wrapper"))))
	}

	newFunction := func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree], name string) *model_starlark_pb.FunctionBuilder {
		return (&model_starlark_pb.FunctionBuilder{}).
			SetFilename("@@rules+//:wrappers.bzl").
			SetNamePath(protorecord.BuildRepeatedMessage((&model_starlark_pb.Function_NameBuilder{}).
				SetName(name).Build()))
	}
	expectGlobal := func(e *MockRuleImplementationWrappersEnvironmentForTesting, identifier, name string) {
		message := model_core.Message[*model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder, model_core.CreatedObjectTree]{}
		if name != "" {
			message = newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder {
				return (&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
					SetGlobal((&model_starlark_pb.ValueBuilder{}).
						SetFunction(newFunction(patcher, name).Build()).Build())
			})
		}
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(identifier)),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](message))
	}

	t.Run("MissingDependency", func(t *testing.T) {
		// All wrappers should be requested, even if one of
		// them is unavailable. As no value is returned, no
		// objects may be captured.
		e := NewMockRuleImplementationWrappersEnvironmentForTesting(ctrl)
		expectIdentifiers(e)
		expectGlobal(e, "@@rules+//:wrappers.bzl%rule_wrapper", "rule_wrapper")
		expectGlobal(e, "@@rules+//:wrappers.bzl%subrule_wrapper", "")
		expectGlobal(e, "@@rules+//:wrappers.bzl%aspect_wrapper", "aspect_wrapper")

		_, err := bct.computer.ComputeRuleImplementationWrappersValue(ctx, testBuilderView[model_analysis_pb.RuleImplementationWrappers_KeyView](&model_analysis_pb.RuleImplementationWrappers_KeyBuilder{}), e)
		require.ErrorIs(t, err, evaluation.ErrMissingDependency)
	})

	t.Run("Success", func(t *testing.T) {
		e := NewMockRuleImplementationWrappersEnvironmentForTesting(ctrl)
		expectIdentifiers(e)
		expectGlobal(e, "@@rules+//:wrappers.bzl%rule_wrapper", "rule_wrapper")
		expectGlobal(e, "@@rules+//:wrappers.bzl%subrule_wrapper", "subrule_wrapper")
		expectGlobal(e, "@@rules+//:wrappers.bzl%aspect_wrapper", "aspect_wrapper")

		value, err := bct.computer.ComputeRuleImplementationWrappersValue(ctx, testBuilderView[model_analysis_pb.RuleImplementationWrappers_KeyView](&model_analysis_pb.RuleImplementationWrappers_KeyBuilder{}), e)
		require.NoError(t, err)
		requireEqualPatchedBuilders(t, func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.RuleImplementationWrappers_ValueBuilder {
			return (&model_analysis_pb.RuleImplementationWrappers_ValueBuilder{}).
				SetRule(newFunction(patcher, "rule_wrapper").Build()).
				SetSubrule(newFunction(patcher, "subrule_wrapper").Build()).
				SetAspect(newFunction(patcher, "aspect_wrapper").Build())
		}, value)
	})
}
