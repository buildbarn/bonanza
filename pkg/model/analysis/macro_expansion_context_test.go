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

func TestMacroExpansionContext(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	expectPackage := func(e *MockMacroExpansionContextEnvironmentForTesting, packageValue model_core.Message[*model_analysis_pb.Package_ValueBuilder, model_core.CreatedObjectTree], macroInstanceNameSuffixes ...string) {
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceNameSuffixes...))),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](packageValue))
	}
	newPackageValue := func(d declarations) model_core.Message[*model_analysis_pb.Package_ValueBuilder, model_core.CreatedObjectTree] {
		return model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, d.targets, (*model_analysis_pb.Package_ValueBuilder).SetTargets), d.macroExpansionContexts, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts))
	}
	computeMacroExpansionContext := func(e *MockMacroExpansionContextEnvironmentForTesting, nameSuffixes ...string) (*model_analysis_pb.MacroExpansionContext_ValueBuilder, error) {
		value, err := bct.computer.ComputeMacroExpansionContextValue(ctx, testBuilderView[model_analysis_pb.MacroExpansionContext_KeyView]((&model_analysis_pb.MacroExpansionContext_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(nameSuffixes...))), e)
		if err != nil {
			return nil, err
		}
		return value.Message, nil
	}
	newMacroExpansionContextDefinition := func(nameSuffix string) *model_starlark_pb.MacroExpansionContext_DefinitionBuilder {
		return newTestMacroExpansionContextDefinition(model_starlark_pb.MacroInstance_NOT_A_FINALIZER)
	}

	t.Run("TopLevel", func(t *testing.T) {
		// Macro instances declared at the top level of a
		// package should be looked up in the package's
		// declarations.
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newPackageValue(newDeclarations().withMacroExpansionContexts("l", "m", "n")))

		value, err := computeMacroExpansionContext(e, "m")
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).
			SetDefinition(newMacroExpansionContextDefinition("m").Build()), value)
	})

	t.Run("MacroInstancesInOtherObjects", func(t *testing.T) {
		// Lists of macro instances that are too large to store
		// in a single object are stored as B-trees. As "_"
		// sorts before "0", "a_c" is stored in the first
		// object.
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
		expectPackage(e, newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Package_ValueBuilder {
			return setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, []*model_starlark_pb.MacroExpansionContextListBuilder{
				newMacroExpansionContextsParent(patcher, "a_b", "a_c"),
				newMacroExpansionContextsParent(patcher, "a0", "b"),
			}, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts)
		}))

		value, err := computeMacroExpansionContext(e, "a_c")
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).
			SetDefinition(newMacroExpansionContextDefinition("a_c").Build()), value)
	})

	t.Run("Nested", func(t *testing.T) {
		// Macro instances declared by other macro instances
		// should be looked up in the declarations of the last
		// macro instance in the chain.
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newPackageValue(newDeclarations().withMacroExpansionContexts("_n", "_o")), "m")

		value, err := computeMacroExpansionContext(e, "m", "_n")
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).
			SetDefinition(newMacroExpansionContextDefinition("_n").Build()), value)
	})

	t.Run("DoesNotExist", func(t *testing.T) {
		// Targets and macro instances have separate
		// namespaces, meaning that a target with the same name
		// is not a macro instance.
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newPackageValue(newDeclarations(
			newRuleTargetDeclaration("m", "@@rules+//:defs.bzl%my_rule"),
		)))

		_, err := computeMacroExpansionContext(e, "m")
		require.EqualError(t, err, "macro instance \"m\" does not exist")
	})

	t.Run("InvalidChain", func(t *testing.T) {
		// If the macro instance is not declared by the last
		// macro instance in the chain, it does not exist.
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newPackageValue(newDeclarations()), "m")

		_, err := computeMacroExpansionContext(e, "m", "_x")
		require.EqualError(t, err, "macro instance \"m_x\" does not exist")
	})

	t.Run("MissingDependency", func(t *testing.T) {
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, model_core.Message[*model_analysis_pb.Package_ValueBuilder, model_core.CreatedObjectTree]{}, "m")

		_, err := computeMacroExpansionContext(e, "m", "_n")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("NoMacroInstanceName", func(t *testing.T) {
		e := NewMockMacroExpansionContextEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		_, err := computeMacroExpansionContext(e)
		require.EqualError(t, err, "no macro instance name provided")
	})
}
