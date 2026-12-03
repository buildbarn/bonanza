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

func TestGeneratingRuleAspects(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	expectAspect := func(e *MockGeneratingRuleAspectsEnvironmentForTesting, identifier string, applyToGeneratingRules bool) {
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(identifier)),
		).Return(model_core.NewSimpleMessage[model_core.CreatedObjectTree](
			testBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](
				(&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).SetGlobal(
					(&model_starlark_pb.ValueBuilder{}).SetAspect(
						(&model_starlark_pb.AspectBuilder{}).SetDefinition(
							(&model_starlark_pb.Aspect_DefinitionBuilder{}).SetApplyToGeneratingRules(applyToGeneratingRules).Build(),
						).Build(),
					).Build(),
				),
			),
		))
	}
	const (
		aspect1 = "@@rules+//:defs.bzl%aspect1"
		aspect2 = "@@rules+//:defs.bzl%aspect2"
		aspect3 = "@@rules+//:defs.bzl%aspect3"
	)

	t.Run("Success", func(t *testing.T) {
		e := NewMockGeneratingRuleAspectsEnvironmentForTesting(ctrl)
		expectAspect(e, aspect1, true)
		expectAspect(e, aspect2, false)
		expectAspect(e, aspect3, true)

		value, err := bct.computer.ComputeGeneratingRuleAspectsValue(ctx, testBuilderView[model_analysis_pb.GeneratingRuleAspects_KeyView]((&model_analysis_pb.GeneratingRuleAspects_KeyBuilder{}).SetAspectIdentifiers(protorecord.BuildRepeatedString(aspect1, aspect2, aspect3))), e)
		require.NoError(t, err)
		require.Equal(t, []uint32{0, 2}, testBuilderView[model_analysis_pb.GeneratingRuleAspects_ValueView](value.Message).GetAspectIndices().ToSlice())
	})

	t.Run("MissingDefinition", func(t *testing.T) {
		// All definitions should be requested, even if some of
		// them are missing.
		e := NewMockGeneratingRuleAspectsEnvironmentForTesting(ctrl)
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(aspect1)),
		).Return(model_core.Message[model_analysis_pb.CompiledBzlFileGlobal_ValueView, model_core.CreatedObjectTree]{})
		expectAspect(e, aspect2, false)

		_, err := bct.computer.ComputeGeneratingRuleAspectsValue(ctx, testBuilderView[model_analysis_pb.GeneratingRuleAspects_KeyView]((&model_analysis_pb.GeneratingRuleAspects_KeyBuilder{}).SetAspectIdentifiers(protorecord.BuildRepeatedString(aspect1, aspect2))), e)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("NotAnAspect", func(t *testing.T) {
		e := NewMockGeneratingRuleAspectsEnvironmentForTesting(ctrl)
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(aspect1)),
		).Return(model_core.NewSimpleMessage[model_core.CreatedObjectTree](
			testBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](
				(&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).SetGlobal(
					(&model_starlark_pb.ValueBuilder{}).SetBool(true).Build(),
				),
			),
		))

		_, err := bct.computer.ComputeGeneratingRuleAspectsValue(ctx, testBuilderView[model_analysis_pb.GeneratingRuleAspects_KeyView]((&model_analysis_pb.GeneratingRuleAspects_KeyBuilder{}).SetAspectIdentifiers(protorecord.BuildRepeatedString(aspect1))), e)
		require.EqualError(t, err, "\"@@rules+//:defs.bzl%aspect1\" is not an aspect")
	})
}
