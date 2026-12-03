package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	model_format "bonanza.build/pkg/model/format"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestQueryTargets(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	newTargetLabelsObject := func(build func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder) model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]] {
		return newObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
			return model_format.MessageListMarshaler[*model_analysis_pb.TargetLabelListBuilder]{}.NewMarshaler(build(patcher))
		})
	}
	leafTargetLabel := func(l string) *model_analysis_pb.TargetLabelListBuilder {
		return (&model_analysis_pb.TargetLabelListBuilder{}).
			SetLeaf(wellknown.NewStringValue(l))
	}
	leafQueryTarget := func(l string, definition *model_starlark_pb.Target_DefinitionBuilder) *model_analysis_pb.QueryTargetListBuilder {
		return (&model_analysis_pb.QueryTargetListBuilder{}).
			SetLeaf((&model_analysis_pb.QueryTargetBuilder{}).
				SetLabel(l).
				SetDefinition(definition.Build()).Build())
	}
	ruleTargetDefinition := (&model_starlark_pb.Target_DefinitionBuilder{}).
		SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
			SetRuleIdentifier("@@rules_cc+//cc:defs.bzl%cc_library").
			SetTags(protorecord.BuildRepeatedString("manual")).Build())
	ruleTargetKindDefinition := (&model_starlark_pb.Target_DefinitionBuilder{}).
		SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
			SetRuleIdentifier("@@rules_cc+//cc:defs.bzl%cc_library").Build())
	expectTarget := func(e *MockQueryTargetsEnvironmentForTesting, l string, definition *model_starlark_pb.Target_DefinitionBuilder) {
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel(l)),
		).Return(testMessageBuilderView[model_analysis_pb.Target_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.Target_ValueBuilder{}).
			SetDefinition(definition.Build()))))
	}

	t.Run("NoDefinitions", func(t *testing.T) {
		// If no definitions are requested, there is no need to
		// load any targets.
		e := NewMockQueryTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()

		value, err := bct.computer.ComputeQueryTargetsValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.QueryTargets_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.QueryTargets_KeyBuilder {
				return (&model_analysis_pb.QueryTargets_KeyBuilder{}).
					SetTargetLabelsReference(attachObject(patcher, newTargetLabelsObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder {
						return []*model_analysis_pb.TargetLabelListBuilder{
							leafTargetLabel("@@main+//:a"),
							leafTargetLabel("@@main+//:b"),
						}
					})).Build()).
					SetDefinitionDetail(model_analysis_pb.QueryTarget_NONE)
			})),
			e,
		)
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.QueryTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(leafQueryTarget("@@main+//:a", nil).Build(), leafQueryTarget("@@main+//:b", nil).Build())), value.Message)
	})

	t.Run("FullDefinitions", func(t *testing.T) {
		// Full definitions should be returned as is. For rule
		// targets, the names of the public attributes of the
		// rule should be provided, so that clients can display
		// their values.
		e := NewMockQueryTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//:a", ruleTargetDefinition)
		expectTarget(e, "@@main+//:b", newSourceFileTargetDefinition())
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier("@@rules_cc+//cc:defs.bzl%cc_library")),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](newRuleDefinitionValue(
			model_starlark_pb.Rule_Definition_NON_EXECUTABLE,
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("_compiler").
				SetAttr((&model_starlark_pb.AttrBuilder{}).Build()),
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("deps").
				SetAttr((&model_starlark_pb.AttrBuilder{}).Build()),
			(&model_starlark_pb.NamedAttrBuilder{}).
				SetName("srcs").
				SetAttr((&model_starlark_pb.AttrBuilder{}).Build()),
		)))

		value, err := bct.computer.ComputeQueryTargetsValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.QueryTargets_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.QueryTargets_KeyBuilder {
				return (&model_analysis_pb.QueryTargets_KeyBuilder{}).
					SetTargetLabelsReference(attachObject(patcher, newTargetLabelsObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder {
						return []*model_analysis_pb.TargetLabelListBuilder{
							leafTargetLabel("@@main+//:a"),
							leafTargetLabel("@@main+//:b"),
						}
					})).Build()).
					SetDefinitionDetail(model_analysis_pb.QueryTarget_FULL)
			})),
			e,
		)
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.QueryTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage((&model_analysis_pb.QueryTargetListBuilder{}).
				SetLeaf(setTestStrings((&model_analysis_pb.QueryTargetBuilder{}).
					SetLabel("@@main+//:a").
					SetDefinition(ruleTargetDefinition.Build()), []string{"deps", "srcs"}, (*model_analysis_pb.QueryTargetBuilder).SetPublicAttrNames).Build()).Build(), leafQueryTarget("@@main+//:b", newSourceFileTargetDefinition()).Build())), value.Message)
	})

	t.Run("DoesNotExist", func(t *testing.T) {
		e := NewMockQueryTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectTarget(e, "@@main+//:missing", nil)

		_, err := bct.computer.ComputeQueryTargetsValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.QueryTargets_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.QueryTargets_KeyBuilder {
				return (&model_analysis_pb.QueryTargets_KeyBuilder{}).
					SetTargetLabelsReference(attachObject(patcher, newTargetLabelsObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder {
						return []*model_analysis_pb.TargetLabelListBuilder{
							leafTargetLabel("@@main+//:missing"),
						}
					})).Build()).
					SetDefinitionDetail(model_analysis_pb.QueryTarget_FULL)
			})),
			e,
		)
		require.ErrorContains(t, err, "target \"@@main+//:missing\" does not exist")
	})

	t.Run("KindsWithChildObject", func(t *testing.T) {
		// If only kinds are requested, definitions should be
		// pruned. Labels stored in child objects should be
		// processed by requesting QueryTargets for them. The top-level nodes
		// of their results should be inserted in place, so that
		// the order of the labels is preserved.
		e := NewMockQueryTargetsEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
		childObject := newTargetLabelsObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder {
			return []*model_analysis_pb.TargetLabelListBuilder{
				leafTargetLabel("@@main+//:b"),
				leafTargetLabel("@@main+//:c"),
			}
		})
		expectTarget(e, "@@main+//:a", ruleTargetDefinition)
		e.EXPECT().GetQueryTargetsValue(
			eqPatchedBuilder(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.QueryTargets_KeyBuilder {
				return (&model_analysis_pb.QueryTargets_KeyBuilder{}).
					SetTargetLabelsReference(attachObject(patcher, childObject).Build()).
					SetDefinitionDetail(model_analysis_pb.QueryTarget_KIND)
			}),
		).Return(testMessageBuilderView[model_analysis_pb.QueryTargets_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.QueryTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(leafQueryTarget("@@main+//:b", ruleTargetKindDefinition).Build(), leafQueryTarget("@@main+//:c", ruleTargetKindDefinition).Build())))))
		expectTarget(e, "@@main+//:d", newSourceFileTargetDefinition())

		value, err := bct.computer.ComputeQueryTargetsValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.QueryTargets_KeyView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.QueryTargets_KeyBuilder {
				return (&model_analysis_pb.QueryTargets_KeyBuilder{}).
					SetTargetLabelsReference(attachObject(patcher, newTargetLabelsObject(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_analysis_pb.TargetLabelListBuilder {
						return []*model_analysis_pb.TargetLabelListBuilder{
							leafTargetLabel("@@main+//:a"),
							(&model_analysis_pb.TargetLabelListBuilder{}).
								SetParent((&model_analysis_pb.TargetLabelList_ParentBuilder{}).
									SetReference(attachObject(patcher, childObject).Build()).Build()),
							leafTargetLabel("@@main+//:d"),
						}
					})).Build()).
					SetDefinitionDetail(model_analysis_pb.QueryTarget_KIND)
			})),
			e,
		)
		require.NoError(t, err)
		requireEqualBuilders(t, (&model_analysis_pb.QueryTargets_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage(leafQueryTarget("@@main+//:a", ruleTargetKindDefinition).Build(), leafQueryTarget("@@main+//:b", ruleTargetKindDefinition).Build(), leafQueryTarget("@@main+//:c", ruleTargetKindDefinition).Build(), leafQueryTarget("@@main+//:d", newSourceFileTargetDefinition()).Build())), value.Message)
	})
}
