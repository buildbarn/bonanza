package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestAspectChain(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	const (
		aspect1 = "@@rules+//:defs.bzl%aspect1"
		aspect2 = "@@rules+//:defs.bzl%aspect2"
		aspect3 = "@@rules+//:defs.bzl%aspect3"
		aspect4 = "@@rules+//:defs.bzl%aspect4"
		aInfo   = "@@rules+//:defs.bzl%AInfo"
		bInfo   = "@@rules+//:defs.bzl%BInfo"
	)
	expectAspect := func(e *MockAspectChainEnvironmentForTesting, identifier string, definition *model_starlark_pb.Aspect_DefinitionBuilder) {
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(identifier)),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
			SetGlobal((&model_starlark_pb.ValueBuilder{}).
				SetAspect((&model_starlark_pb.AspectBuilder{}).
					SetDefinition(definition.Build()).Build()).Build()))))
	}
	compute := func(e *MockAspectChainEnvironmentForTesting, aspectIdentifiers ...string) (model_core.PatchedMessage[*model_analysis_pb.AspectChain_ValueBuilder, model_core.CreatedObjectTree], error) {
		return bct.computer.ComputeAspectChainValue(ctx, testBuilderView[model_analysis_pb.AspectChain_KeyView]((&model_analysis_pb.AspectChain_KeyBuilder{}).SetAspectIdentifiers(protorecord.BuildRepeatedString(aspectIdentifiers...))), e)
	}

	t.Run("Success", func(t *testing.T) {
		e := NewMockAspectChainEnvironmentForTesting(ctrl)
		// Propagates along "deps" and provides AInfo.
		expectAspect(e, aspect1, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetAttrAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
					SetNames(protorecord.BuildRepeatedString("deps")).Build()).Build()).
			SetProvides(protorecord.BuildRepeatedString(aInfo)))
		// Doesn't propagate itself, but is required by aspect3,
		// meaning it propagates along the same attrs. Provides
		// AInfo and BInfo.
		expectAspect(e, aspect2, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetProvides(protorecord.BuildRepeatedString(aInfo, bInfo)))
		// Propagates along all attrs and to toolchains of a
		// single type.
		expectAspect(e, aspect3, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetAttrAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetAll((&wellknown.EmptyBuilder{}).Build()).Build()).
			SetRequires(protorecord.BuildRepeatedString(aspect2)).
			SetToolchainsAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
					SetNames(protorecord.BuildRepeatedString("@@rules+//:toolchain_type")).Build()).Build()))
		// The last aspect only sees aspects providing BInfo.
		// It propagates to all toolchains.
		expectAspect(e, aspect4, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetAttrAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
					SetNames(protorecord.BuildRepeatedString("deps", "srcs")).Build()).Build()).
			SetRequiredAspectProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).
				SetProviderIdentifiers(protorecord.BuildRepeatedString(bInfo)).Build())).
			SetToolchainsAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetAll((&wellknown.EmptyBuilder{}).Build()).Build()))

		value, err := compute(e, aspect1, aspect2, aspect3, aspect4)
		require.NoError(t, err)
		requireEqualBuilders(t, setTestIntList((&model_analysis_pb.AspectChain_ValueBuilder{}).
			SetAttrPropagatingAspects(setTestIntList((&model_analysis_pb.AspectChain_Value_PropagatingAspectsBuilder{}).
				SetEdges(protorecord.BuildRepeatedMessage(setTestIntList((&model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder{}).
					SetName("deps"), []uint32{0, 3}, (*model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder).SetAspectIndices).Build(), setTestIntList((&model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder{}).
					SetName("srcs"), []uint32{3}, (*model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder).SetAspectIndices).Build())), []uint32{1, 2}, (*model_analysis_pb.AspectChain_Value_PropagatingAspectsBuilder).SetAllAspectIndices).Build()).
			SetToolchainPropagatingAspects(setTestIntList((&model_analysis_pb.AspectChain_Value_PropagatingAspectsBuilder{}).
				SetEdges(protorecord.BuildRepeatedMessage(setTestIntList((&model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder{}).
					SetName("@@rules+//:toolchain_type"), []uint32{1, 2}, (*model_analysis_pb.AspectChain_Value_PropagatingAspects_EdgeBuilder).SetAspectIndices).Build())), []uint32{3}, (*model_analysis_pb.AspectChain_Value_PropagatingAspectsBuilder).SetAllAspectIndices).Build()), []uint32{1}, (*model_analysis_pb.AspectChain_ValueBuilder).SetVisibleAspectIndices), value.Message)
	})

	t.Run("PropagationFunction", func(t *testing.T) {
		e := NewMockAspectChainEnvironmentForTesting(ctrl)
		expectAspect(e, aspect1, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetToolchainsAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
				SetFunction((&model_starlark_pb.FunctionBuilder{}).Build()).Build()))

		_, err := compute(e, aspect1)
		require.EqualError(t, err, "aspect \"@@rules+//:defs.bzl%aspect1\": computing toolchains_aspects using a function is not supported yet")
	})

	t.Run("MissingDefinition", func(t *testing.T) {
		// All definitions should be requested, even if some of
		// them are missing.
		e := NewMockAspectChainEnvironmentForTesting(ctrl)
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier(aspect1)),
		).Return(model_core.Message[model_analysis_pb.CompiledBzlFileGlobal_ValueView, model_core.CreatedObjectTree]{})
		expectAspect(e, aspect2, &model_starlark_pb.Aspect_DefinitionBuilder{})

		_, err := compute(e, aspect1, aspect2)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("Duplicate", func(t *testing.T) {
		e := NewMockAspectChainEnvironmentForTesting(ctrl)

		_, err := compute(e, aspect1, aspect2, aspect1)
		require.EqualError(t, err, "aspect \"@@rules+//:defs.bzl%aspect1\" is applied multiple times")
	})

	t.Run("RequiredAspectNotPreceding", func(t *testing.T) {
		e := NewMockAspectChainEnvironmentForTesting(ctrl)
		expectAspect(e, aspect1, (&model_starlark_pb.Aspect_DefinitionBuilder{}).
			SetRequires(protorecord.BuildRepeatedString(aspect2)))
		expectAspect(e, aspect2, &model_starlark_pb.Aspect_DefinitionBuilder{})

		_, err := compute(e, aspect1, aspect2)
		require.EqualError(t, err, "aspect \"@@rules+//:defs.bzl%aspect1\" requires aspect \"@@rules+//:defs.bzl%aspect2\", which is not applied before it")
	})
}
