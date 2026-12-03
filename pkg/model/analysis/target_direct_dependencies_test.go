package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func labelValue(l string) *model_starlark_pb.ValueBuilder {
	return (&model_starlark_pb.ValueBuilder{}).
		SetLabel(l)
}

func TestTargetDirectDependencies(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	t.Run("RuleTarget", func(t *testing.T) {
		// A rule with a public attribute using select(), an
		// output attribute, a public attribute that falls back
		// to its default value, and a private attribute.
		expectRule := func(e *MockTargetDirectDependenciesEnvironmentForTesting) {
			e.EXPECT().GetTargetValue(
				eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//:t")),
			).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
				SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
					SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
						SetRuleIdentifier("@@rules+//:defs.bzl%my_rule").
						SetPublicAttrValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
							// deps.
							SetValueParts(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_GroupBuilder{}).
								SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
									SetConditionIdentifier("@@main+//:linux").
									SetValue(labelListValue("@@main+//:a").Build()).Build())).
								SetNoMatchValue(labelListValue("@@main+//:b").Build()).Build())).Build(), (&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
							// out.
							SetValueParts(protorecord.BuildRepeatedMessage(valueSelectGroup(labelValue("@@main+//:out.txt")).Build())).Build(), (&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
							// srcs.
							SetValueParts(protorecord.BuildRepeatedMessage(valueSelectGroup((&model_starlark_pb.ValueBuilder{}).
								SetNone((&wellknown.EmptyBuilder{}).Build())).Build())).Build())).
						SetExecCompatibleWith(protorecord.BuildRepeatedString("@@platforms+//os:linux")).
						SetInheritableAttrs((&model_starlark_pb.InheritableAttrsBuilder{}).
							SetPackageMetadata(protorecord.BuildRepeatedString("@@main+//:license")).Build()).Build()).Build()))))
			e.EXPECT().GetCompiledBzlFileGlobalValue(
				eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier("@@rules+//:defs.bzl%my_rule")),
			).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
				SetGlobal((&model_starlark_pb.ValueBuilder{}).
					SetRule((&model_starlark_pb.RuleBuilder{}).
						SetDefinition((&model_starlark_pb.Rule_DefinitionBuilder{}).
							SetAttrs(protorecord.BuildRepeatedMessage((&model_starlark_pb.NamedAttrBuilder{}).
								SetName("_tool").
								SetAttr((&model_starlark_pb.AttrBuilder{}).
									SetDefault(labelValue("@@main+//:tool").Build()).
									SetLabel((&model_starlark_pb.Attr_LabelTypeBuilder{}).Build()).Build()).Build(), (&model_starlark_pb.NamedAttrBuilder{}).
								SetName("deps").
								SetAttr((&model_starlark_pb.AttrBuilder{}).
									SetDefault(labelListValue().Build()).
									SetLabelList((&model_starlark_pb.Attr_LabelListTypeBuilder{}).Build()).Build()).Build(), (&model_starlark_pb.NamedAttrBuilder{}).
								SetName("out").
								SetAttr((&model_starlark_pb.AttrBuilder{}).
									SetOutput((&model_starlark_pb.Attr_OutputTypeBuilder{}).Build()).Build()).Build(), (&model_starlark_pb.NamedAttrBuilder{}).
								SetName("srcs").
								SetAttr((&model_starlark_pb.AttrBuilder{}).
									SetDefault(labelListValue("@@main+//:default_src").Build()).
									SetLabelList((&model_starlark_pb.Attr_LabelListTypeBuilder{}).Build()).Build()).Build())).Build()).Build()).Build()))))
		}

		t.Run("ExplicitDepsOnly", func(t *testing.T) {
			// Both branches of select() and the condition
			// are dependencies. Outputs are not.
			e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
			expectRule(e)
			value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//:t")), e)
			require.NoError(t, err)
			require.Equal(t, []string{
				"@@main+//:a",
				"@@main+//:b",
				"@@main+//:linux",
				"@@platforms+//os:linux",
			}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
		})

		t.Run("ImplicitDeps", func(t *testing.T) {
			// Private attributes, default values and package
			// metadata are implicit dependencies.
			e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
			expectRule(e)
			value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//:t").SetIncludeImplicitDeps(true)), e)
			require.NoError(t, err)
			require.Equal(t, []string{
				"@@main+//:a",
				"@@main+//:b",
				"@@main+//:default_src",
				"@@main+//:license",
				"@@main+//:linux",
				"@@main+//:tool",
				"@@platforms+//os:linux",
			}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
		})
	})

	t.Run("Test", func(t *testing.T) {
		// Conditions of select() expressions in attributes that
		// are specific to tests are dependencies as well.
		e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//:t")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
				SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
					SetRuleIdentifier("@@rules+//:defs.bzl%my_test").
					SetTest((&model_starlark_pb.RuleTarget_TestBuilder{}).
						SetShardCount(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_GroupBuilder{}).
							SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
								SetConditionIdentifier("@@main+//:many_shards").
								SetValue((&model_starlark_pb.ValueBuilder{}).
									SetInt([]byte{8}).Build()).Build())).
							SetNoMatchValue((&model_starlark_pb.ValueBuilder{}).
								SetInt([]byte{1}).Build()).Build())).
						SetArgs(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_GroupBuilder{}).
							SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
								SetConditionIdentifier("@@main+//:verbose").
								SetValue((&model_starlark_pb.ValueBuilder{}).
									SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build()).Build()).Build())).
							SetNoMatchValue((&model_starlark_pb.ValueBuilder{}).
								SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build()).Build()).Build())).Build()).Build()).Build()))))
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier("@@rules+//:defs.bzl%my_test")),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](newRuleDefinitionValue(model_starlark_pb.Rule_Definition_TEST)))

		value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//:t")), e)
		require.NoError(t, err)
		require.Equal(t, []string{
			"@@main+//:many_shards",
			"@@main+//:verbose",
		}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
	})

	t.Run("PredeclaredOutputFileTarget", func(t *testing.T) {
		// Output files depend on the rule that generates them.
		e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:out.txt")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
				SetPredeclaredOutputFileTarget((&model_starlark_pb.PredeclaredOutputFileTargetBuilder{}).
					SetOwnerTargetName("gen").Build()).Build()))))
		value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//foo:out.txt")), e)
		require.NoError(t, err)
		require.Equal(t, []string{"@@main+//foo:gen"}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
	})

	t.Run("Alias", func(t *testing.T) {
		e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//:alias")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
				SetAlias((&model_starlark_pb.AliasBuilder{}).
					SetActual(valueSelectGroup(labelValue("@@main+//:actual")).Build()).Build()).Build()))))
		value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//:alias")), e)
		require.NoError(t, err)
		require.Equal(t, []string{"@@main+//:actual"}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
	})

	t.Run("DoesNotExist", func(t *testing.T) {
		e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//:missing")),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](&model_analysis_pb.Target_ValueBuilder{})))
		_, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//:missing")), e)
		require.EqualError(t, err, "target does not exist")
	})

	t.Run("TestSuite", func(t *testing.T) {
		// Tests listed by a test suite are explicit
		// dependencies, regardless of the test suite's filters.
		for _, includeImplicitDeps := range []bool{false, true} {
			e := NewMockTargetDirectDependenciesEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
			e.EXPECT().GetTargetValue(
				eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:suite")),
			).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
				SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
					SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).
						SetTests(protorecord.BuildAll(newTestSuiteTests("@@main+//bar:nested_suite", "@@main+//foo:test"))).
						SetPositiveTags(protorecord.BuildRepeatedString("integration")).
						SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](model_starlark_pb.TestSize_SMALL)).Build()).Build()))))
			value, err := bct.computer.ComputeTargetDirectDependenciesValue(ctx, testBuilderView[model_analysis_pb.TargetDirectDependencies_KeyView]((&model_analysis_pb.TargetDirectDependencies_KeyBuilder{}).SetLabel("@@main+//foo:suite").SetIncludeImplicitDeps(includeImplicitDeps)), e)
			require.NoError(t, err)
			require.Equal(t, []string{"@@main+//bar:nested_suite", "@@main+//foo:test"}, getTargetLabels(t, testBuilderView[model_analysis_pb.TargetDirectDependencies_ValueView](value.Message).GetTargetLabels()))
		}
	})
}
