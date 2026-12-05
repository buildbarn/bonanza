package analysis_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/evaluation"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"

	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestTargetProviders(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	const (
		defaultInfo     = "@@builtins_core+//:exports.bzl%DefaultInfo"
		outputGroupInfo = "@@builtins_core+//:exports.bzl%OutputGroupInfo"
		aInfo           = "@@rules+//:defs.bzl%AInfo"
		bInfo           = "@@rules+//:defs.bzl%BInfo"
		cInfo           = "@@rules+//:defs.bzl%CInfo"
	)

	newEnvironment := func() *MockTargetProvidersEnvironmentForTesting {
		e := NewMockTargetProvidersEnvironmentForTesting(ctrl)
		e.EXPECT().CaptureExistingObject(gomock.Any()).
			DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
				return reference
			}).
			AnyTimes()
		return e
	}
	// Only request the Starlark value encoders when aspects need
	// to be applied.
	newEnvironmentWithEncoders := func() *MockTargetProvidersEnvironmentForTesting {
		e := newEnvironment()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		return e
	}
	newStruct := func(providerIdentifier string, fields map[string]*model_starlark_pb.ValueBuilder) *model_starlark_pb.StructBuilder {
		var keys []string
		var values []protorecord.Built[model_starlark_pb.ValueListView]
		for _, key := range []string{"files", "x", "y", "z"} {
			if value, ok := fields[key]; ok {
				keys = append(keys, key)
				values = append(values, (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(value.Build()).Build())
			}
		}
		return (&model_starlark_pb.StructBuilder{}).
			SetFields((&model_starlark_pb.Struct_FieldsBuilder{}).
				SetKeys(protorecord.BuildRepeatedString(keys...)).
				SetValues(protorecord.BuildRepeatedMessage(values...)).Build()).
			SetProviderInstanceProperties((&model_starlark_pb.Provider_InstancePropertiesBuilder{}).
				SetProviderIdentifier(providerIdentifier).Build())
	}
	boolValue := func(b bool) *model_starlark_pb.ValueBuilder {
		return (&model_starlark_pb.ValueBuilder{}).
			SetBool(b)
	}
	newAspect := func(identifier string) *model_starlark_pb.AppliedAspectBuilder {
		return (&model_starlark_pb.AppliedAspectBuilder{}).
			SetIdentifier(identifier)
	}
	aspect1 := newAspect("@@rules+//:defs.bzl%aspect1")
	aspect2 := newAspect("@@rules+//:defs.bzl%aspect2")

	expectIncomingEdgeTransition := func(e *MockTargetProvidersEnvironmentForTesting, label string) {
		e.EXPECT().GetTargetIncomingEdgeTransitionValue(
			eqPatchedBuilder(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder {
				return (&model_analysis_pb.TargetIncomingEdgeTransition_KeyBuilder{}).
					SetLabel(label)
			}),
		).Return(testMessageBuilderView[model_analysis_pb.TargetIncomingEdgeTransition_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](&model_analysis_pb.TargetIncomingEdgeTransition_ValueBuilder{})))
	}
	expectConfiguredTarget := func(e *MockTargetProvidersEnvironmentForTesting, label string, aspects []*model_starlark_pb.AppliedAspectBuilder, value *model_analysis_pb.ConfiguredTarget_ValueBuilder) {
		e.EXPECT().GetConfiguredTargetValue(
			eqPatchedBuilder(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.ConfiguredTarget_KeyBuilder {
				return (&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
					SetLabel(label).
					SetVariant(newTestTargetVariant(aspects).Build())
			}),
		).Return(testMessageBuilderView[model_analysis_pb.ConfiguredTarget_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](value)))
	}
	compute := func(e *MockTargetProvidersEnvironmentForTesting, label string, aspects ...*model_starlark_pb.AppliedAspectBuilder) (model_core.PatchedMessage[*model_analysis_pb.TargetProviders_ValueBuilder, model_core.CreatedObjectTree], error) {
		return bct.computer.ComputeTargetProvidersValue(
			ctx,
			testMessageBuilderView[model_analysis_pb.TargetProviders_KeyView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.TargetProviders_KeyBuilder{}).
				SetLabel(label).
				SetVariant(newTestTargetVariant(aspects).Build()))),
			e,
		)
	}
	t.Run("MissingIncomingEdgeTransition", func(t *testing.T) {
		e := newEnvironment()
		e.EXPECT().GetTargetIncomingEdgeTransitionValue(gomock.Any()).
			Return(model_core.Message[model_analysis_pb.TargetIncomingEdgeTransition_ValueView, model_core.CreatedObjectTree]{})

		_, err := compute(e, "@@main+//:foo")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("NoAspects", func(t *testing.T) {
		e := newEnvironment()
		expectIncomingEdgeTransition(e, "@@main+//:foo")
		expectConfiguredTarget(e, "@@main+//:foo", nil, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(defaultInfo, nil),
			newStruct(aInfo, nil),
		}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))

		value, err := compute(e, "@@main+//:foo")
		require.NoError(t, err)
		requireEqualBuilders(t, setTestMessages(&model_analysis_pb.TargetProviders_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(defaultInfo, nil),
			newStruct(aInfo, nil),
		}, (*model_analysis_pb.TargetProviders_ValueBuilder).SetProviderInstances), value.Message)
	})

	t.Run("MergeAspects", func(t *testing.T) {
		// Aspects are applied to every prefix of the list of
		// aspects. Their provider instances are merged with
		// those of the target, and instances of OutputGroupInfo
		// are combined.
		e := newEnvironmentWithEncoders()
		expectIncomingEdgeTransition(e, "@@main+//:foo")
		expectConfiguredTarget(e, "@@main+//:foo", nil, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(defaultInfo, nil),
			newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"y": boolValue(true)}),
			newStruct(aInfo, nil),
		}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))
		expectConfiguredTarget(e, "@@main+//:foo", []*model_starlark_pb.AppliedAspectBuilder{aspect1}, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(cInfo, nil),
			newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"x": boolValue(false), "z": boolValue(true)}),
		}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))
		expectConfiguredTarget(e, "@@main+//:foo", []*model_starlark_pb.AppliedAspectBuilder{aspect1, aspect2}, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(bInfo, nil),
		}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))

		value, err := compute(e, "@@main+//:foo", aspect1, aspect2)
		require.NoError(t, err)
		requireEqualBuilders(t, setTestMessages(&model_analysis_pb.TargetProviders_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(defaultInfo, nil),
			newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"x": boolValue(false), "y": boolValue(true), "z": boolValue(true)}),
			newStruct(aInfo, nil),
			newStruct(bInfo, nil),
			newStruct(cInfo, nil),
		}, (*model_analysis_pb.TargetProviders_ValueBuilder).SetProviderInstances), value.Message)
	})

	t.Run("MergeOutputGroupsInParentNodes", func(t *testing.T) {
		// The values of struct fields are stored in B-trees,
		// meaning they may not be stored inline. Merging
		// instances of OutputGroupInfo should still work.
		valuesObject := newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
			return (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).SetElements(protorecord.BuildAll[model_starlark_pb.ValueListView]([]*model_starlark_pb.ValueListBuilder{
				(&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(boolValue(false).Build()),
				(&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(boolValue(true).Build()),
			}))
		})
		e := newEnvironmentWithEncoders()
		expectIncomingEdgeTransition(e, "@@main+//:foo")
		expectConfiguredTarget(e, "@@main+//:foo", nil, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"y": boolValue(true)}),
		}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))
		e.EXPECT().GetConfiguredTargetValue(
			eqPatchedBuilder(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.ConfiguredTarget_KeyBuilder {
				return (&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).
					SetLabel("@@main+//:foo").
					SetVariant(newTestTargetVariant([]*model_starlark_pb.AppliedAspectBuilder{aspect1}).Build())
			}),
		).Return(testMessageBuilderView[model_analysis_pb.ConfiguredTarget_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.ConfiguredTarget_ValueBuilder {
			return setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{(&model_starlark_pb.StructBuilder{}).
				SetFields((&model_starlark_pb.Struct_FieldsBuilder{}).
					SetKeys(protorecord.BuildRepeatedString("x", "z")).
					SetValues(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
						SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
							SetReference(attachObject(patcher, valuesObject).Build()).
							SetSummary((&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(2).Build()).Build()).Build())).Build()).
				SetProviderInstanceProperties((&model_starlark_pb.Provider_InstancePropertiesBuilder{}).
					SetProviderIdentifier(outputGroupInfo).Build())}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances)
		})))

		value, err := compute(e, "@@main+//:foo", aspect1)
		require.NoError(t, err)
		requireEqualBuilders(t, setTestMessages(&model_analysis_pb.TargetProviders_ValueBuilder{}, []*model_starlark_pb.StructBuilder{
			newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"x": boolValue(false), "y": boolValue(true), "z": boolValue(true)}),
		}, (*model_analysis_pb.TargetProviders_ValueBuilder).SetProviderInstances), value.Message)
	})

	t.Run("DuplicateProvider", func(t *testing.T) {
		e := newEnvironmentWithEncoders()
		expectIncomingEdgeTransition(e, "@@main+//:foo")
		expectConfiguredTarget(e, "@@main+//:foo", nil, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{newStruct(aInfo, nil)}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))
		expectConfiguredTarget(e, "@@main+//:foo", []*model_starlark_pb.AppliedAspectBuilder{aspect1}, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{newStruct(aInfo, nil)}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))

		_, err := compute(e, "@@main+//:foo", aspect1)
		require.EqualError(t, err, "both target \"@@main+//:foo\" and aspect \"@@rules+//:defs.bzl%aspect1\" provide an instance of provider \"@@rules+//:defs.bzl%AInfo\"")
	})

	t.Run("DuplicateOutputGroup", func(t *testing.T) {
		e := newEnvironmentWithEncoders()
		expectIncomingEdgeTransition(e, "@@main+//:foo")
		expectConfiguredTarget(e, "@@main+//:foo", nil, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"x": boolValue(true)})}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))
		expectConfiguredTarget(e, "@@main+//:foo", []*model_starlark_pb.AppliedAspectBuilder{aspect1}, setTestMessages(&model_analysis_pb.ConfiguredTarget_ValueBuilder{}, []*model_starlark_pb.StructBuilder{newStruct(outputGroupInfo, map[string]*model_starlark_pb.ValueBuilder{"x": boolValue(false)})}, (*model_analysis_pb.ConfiguredTarget_ValueBuilder).SetProviderInstances))

		_, err := compute(e, "@@main+//:foo", aspect1)
		require.EqualError(t, err, "both target \"@@main+//:foo\" and aspect \"@@rules+//:defs.bzl%aspect1\" provide output group \"x\"")
	})
}
