package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestTargetIncomingEdgeTransition(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	newConfiguration := func(platform string) model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]] {
		return newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
			return (&list_pb.ListBuilder[model_starlark_pb.BuildSettingOverrideListView]{}).SetElements(protorecord.BuildAll[model_starlark_pb.BuildSettingOverrideListView]([]*model_starlark_pb.BuildSettingOverrideListBuilder{
				(&model_starlark_pb.BuildSettingOverrideListBuilder{}).
					SetLeaf((&model_starlark_pb.BuildSettingOverrideBuilder{}).
						SetLabel("@@bazel_tools+//command_line_option:platforms").
						SetValue(labelValue(platform).Build()).Build()),
			}))
		})
	}
	requestedConfiguration := newConfiguration("@@platforms+//requested")
	transitionedConfiguration := newConfiguration("@@platforms+//transitioned")

	newEnvironment := func() *MockTargetIncomingEdgeTransitionEnvironmentForTesting {
		e := NewMockTargetIncomingEdgeTransitionEnvironmentForTesting(ctrl)
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
		return e
	}
	expectTarget := func(e *MockTargetIncomingEdgeTransitionEnvironmentForTesting, label string, definition *model_starlark_pb.Target_DefinitionBuilder) {
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel(label)),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition(definition.Build()))))
	}
	expectRule := func(e *MockTargetIncomingEdgeTransitionEnvironmentForTesting, definition *model_starlark_pb.Rule_DefinitionBuilder) {
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier("@@rules+//:defs.bzl%my_rule")),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
			SetGlobal((&model_starlark_pb.ValueBuilder{}).
				SetRule((&model_starlark_pb.RuleBuilder{}).
					SetDefinition(definition.Build()).Build()).Build()))))
	}
	ruleTargetDefinition := (&model_starlark_pb.Target_DefinitionBuilder{}).
		SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
			SetRuleIdentifier("@@rules+//:defs.bzl%my_rule").
			SetPublicAttrValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
				// Left at its default value.
				SetValueParts(protorecord.BuildRepeatedMessage(valueSelectGroup((&model_starlark_pb.ValueBuilder{}).
					SetNone((&wellknown.EmptyBuilder{}).Build())).Build())).Build(), (&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
				// Explicitly set.
				SetValueParts(protorecord.BuildRepeatedMessage(valueSelectGroup(labelValue("@@main+//:dep")).Build())).Build())).Build())
	compute := func(e *MockTargetIncomingEdgeTransitionEnvironmentForTesting, label string) (model_core.PatchedMessage[*model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder, model_core.CreatedObjectTree], error) {
		return bct.computer.ComputeTargetIncomingEdgeTransitionValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.TargetIncomingEdgeTransition_KeyView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder {
				return (&model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder{}).
					SetLabel(label).
					SetConfigurationReference(attachObject(patcher, requestedConfiguration).Build())
			})),
			e,
		)
	}
	requireOutputConfiguration := func(t *testing.T, want model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]], got model_core.PatchedMessage[*model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder, model_core.CreatedObjectTree]) {
		requireEqualPatchedBuilders(t, func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder {
			return (&model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder{}).
				SetOutputConfigurationReference(attachObject(patcher, want).Build())
		}, got)
	}

	t.Run("MissingTarget", func(t *testing.T) {
		e := newEnvironment()
		e.EXPECT().GetTargetValue(gomock.Any()).
			Return(model_core.Message[model_analysis_pb.Target_ValueView, model_core.CreatedObjectTree]{})

		_, err := compute(e, "@@main+//:foo")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("SourceFile", func(t *testing.T) {
		// The properties of source files don't depend on the
		// configuration, so they should transition to the empty
		// configuration.
		e := newEnvironment()
		expectTarget(e, "@@main+//:foo.txt", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()))

		value, err := compute(e, "@@main+//:foo.txt")
		require.NoError(t, err)
		requireEqualBuilders(t, &model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder{}, value.Message)
	})

	t.Run("PackageGroup", func(t *testing.T) {
		e := newEnvironment()
		expectTarget(e, "@@main+//:group", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetPackageGroup((&model_starlark_pb.PackageGroupBuilder{}).Build()))

		value, err := compute(e, "@@main+//:group")
		require.NoError(t, err)
		requireEqualBuilders(t, &model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder{}, value.Message)
	})

	t.Run("TestSuite", func(t *testing.T) {
		// Test suites use an identity transition.
		e := newEnvironment()
		expectTarget(e, "@@main+//:tests", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).Build()))

		value, err := compute(e, "@@main+//:tests")
		require.NoError(t, err)
		requireOutputConfiguration(t, requestedConfiguration, value)
	})

	t.Run("PredeclaredOutputFile", func(t *testing.T) {
		// Predeclared output files should use the incoming edge
		// transition of the rule target that owns them.
		e := newEnvironment()
		expectTarget(e, "@@main+//:foo.out", (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetPredeclaredOutputFileTarget((&model_starlark_pb.PredeclaredOutputFileTargetBuilder{}).
				SetOwnerTargetName("foo").Build()))
		e.EXPECT().GetTargetIncomingEdgeTransitionValue(
			eqPatchedBuilder(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder {
				return (&model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder{}).
					SetLabel("@@main+//:foo").
					SetConfigurationReference(attachObject(patcher, requestedConfiguration).Build())
			}),
		).Return(testMessageBuilderView[model_analysis_pb.TargetIncomingEdgeTransition_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder {
			return (&model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder{}).
				SetOutputConfigurationReference(attachObject(patcher, transitionedConfiguration).Build())
		})))

		value, err := compute(e, "@@main+//:foo.out")
		require.NoError(t, err)
		requireOutputConfiguration(t, transitionedConfiguration, value)
	})

	t.Run("RuleTargetWithoutTransition", func(t *testing.T) {
		// Rules without an incoming edge transition use an
		// identity transition.
		e := newEnvironment()
		expectTarget(e, "@@main+//:foo", ruleTargetDefinition)
		expectRule(e, &model_starlark_pb.Rule_DefinitionBuilder{})

		value, err := compute(e, "@@main+//:foo")
		require.NoError(t, err)
		requireOutputConfiguration(t, requestedConfiguration, value)
	})

	t.Run("RuleTargetWithTransition", func(t *testing.T) {
		// Rules with an incoming edge transition should apply it
		// through RuleUsageIncomingEdgeTransition, providing the
		// indices of the public attrs that are explicitly set.
		e := newEnvironment()
		expectTarget(e, "@@main+//:foo", ruleTargetDefinition)
		expectRule(e, (&model_starlark_pb.Rule_DefinitionBuilder{}).
			SetCfgTransition((&model_starlark_pb.Transition_UserDefinedBuilder{}).
				SetIdentifier("@@rules+//:defs.bzl%my_transition").Build()))
		e.EXPECT().GetRuleUsageIncomingEdgeTransitionValue(
			eqPatchedBuilder(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.RuleUsageIncomingEdgeTransition_KeyBuilder {
				return setTestIntList((&model_analysis_pb.RuleUsageIncomingEdgeTransition_KeyBuilder{}).
					SetIdentifier("@@rules+//:defs.bzl%my_rule").
					SetConfigurationReference(attachObject(patcher, requestedConfiguration).Build()), []uint32{1}, (*model_analysis_pb.RuleUsageIncomingEdgeTransition_KeyBuilder).SetExplicitPublicAttrIndices)
			}),
		).Return(testMessageBuilderView[model_analysis_pb.RuleUsageIncomingEdgeTransition_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.RuleUsageIncomingEdgeTransition_ValueBuilder {
			return (&model_analysis_pb.RuleUsageIncomingEdgeTransition_ValueBuilder{}).
				SetOutputConfigurationReference(attachObject(patcher, transitionedConfiguration).Build())
		})))

		value, err := compute(e, "@@main+//:foo")
		require.NoError(t, err)
		requireOutputConfiguration(t, transitionedConfiguration, value)
	})

	t.Run("RuleTargetWithTransitionMissingDependency", func(t *testing.T) {
		e := newEnvironment()
		expectTarget(e, "@@main+//:foo", ruleTargetDefinition)
		expectRule(e, (&model_starlark_pb.Rule_DefinitionBuilder{}).
			SetCfgTransition((&model_starlark_pb.Transition_UserDefinedBuilder{}).
				SetIdentifier("@@rules+//:defs.bzl%my_transition").Build()))
		e.EXPECT().GetRuleUsageIncomingEdgeTransitionValue(gomock.Any()).
			Return(model_core.Message[model_analysis_pb.RuleUsageIncomingEdgeTransition_ValueView, model_core.CreatedObjectTree]{})

		_, err := compute(e, "@@main+//:foo")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})
}
