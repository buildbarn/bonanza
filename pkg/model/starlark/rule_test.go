package starlark_test

import (
	"math/big"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func TestRuleCallTest(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)

	// callRule invokes a rule from within a BUILD file, returning
	// the rule target that is registered.
	callRule := func(t *testing.T, ruleType model_starlark_pb.Rule_Definition_Type, kwargs ...eval.NamedArg) (model_starlark_pb.RuleTargetView, error) {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		targetRegistrar := model_starlark.NewTargetRegistrar[object.LocalReference, model_core.CreatedObjectTree](
			ctx,
			encoder,
			util.Must(chunking.NewParameters(16*1024, 8*(16*1024), referenceFormat)),
			objectManager,
			model_core.NewSimpleMessage[object.LocalReference](model_starlark_pb.InheritableAttrsView{}),
		)
		defer targetRegistrar.Discard()

		thread := newTestThread(t)
		thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)
		thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
			Context:                  ctx,
			ObjectEncoder:            encoder,
			ObjectCapturer:           objectManager,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
		})

		identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%my_rule"))
		rule := model_starlark.NewRule(
			&identifier,
			model_starlark.NewStarlarkRuleDefinition[object.LocalReference, model_core.CreatedObjectTree](
				/* attrs = */ nil,
				/* buildSetting = */ nil,
				/* cfg = */ nil,
				/* execGroups = */ nil,
				/* implementation = */ nil,
				/* initializer = */ nil,
				/* provides = */ nil,
				ruleType,
				/* subrules = */ nil,
			),
		)
		if _, err := eval.Call(thread, rule, eval.Args{Named: append([]eval.NamedArg{{Name: "name", Value: eval.String("t")}}, kwargs...)}); err != nil {
			return model_starlark_pb.RuleTargetView{}, err
		}
		return targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("t")).GetRuleTarget(), nil
	}
	intValue := func(i int64) *model_starlark_pb.ValueBuilder {
		return (&model_starlark_pb.ValueBuilder{}).
			SetInt(model_starlark.EncodeInt(big.NewInt(i)))
	}
	noMatchGroup := func(v *model_starlark_pb.ValueBuilder) *model_starlark_pb.Select_GroupBuilder {
		return (&model_starlark_pb.Select_GroupBuilder{}).
			SetNoMatchValue(v.Build())
	}

	t.Run("NotATest", func(t *testing.T) {
		// Attributes specific to tests should not be accepted
		// by other rules.
		ruleTarget, err := callRule(t, model_starlark_pb.Rule_Definition_NON_EXECUTABLE)
		require.NoError(t, err)
		require.False(t, ruleTarget.GetTest().IsSet())

		_, err = callRule(t, model_starlark_pb.Rule_Definition_NON_EXECUTABLE, eval.NamedArg{Name: "size", Value: eval.String("small")})
		require.ErrorContains(t, err, "unexpected keyword argument 'size'")
	})

	t.Run("Defaults", func(t *testing.T) {
		ruleTarget, err := callRule(t, model_starlark_pb.Rule_Definition_TEST)
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(model_starlark_pb.TestSize_MEDIUM).
			SetTimeout(model_starlark_pb.TestTimeout_MODERATE).
			SetShardCount(protorecord.BuildRepeatedMessage(noMatchGroup(intValue(1)).Build())).
			SetArgs(protorecord.BuildRepeatedMessage(noMatchGroup((&model_starlark_pb.ValueBuilder{}).
				SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build())).Build())), ruleTarget.GetTest())
	})

	t.Run("TimeoutDerivedFromSize", func(t *testing.T) {
		ruleTarget, err := callRule(t, model_starlark_pb.Rule_Definition_TEST, eval.NamedArg{Name: "size", Value: eval.String("enormous")})
		require.NoError(t, err)
		require.Equal(t, model_starlark_pb.TestSize_ENORMOUS, ruleTarget.GetTest().GetSize())
		require.Equal(t, model_starlark_pb.TestTimeout_ETERNAL, ruleTarget.GetTest().GetTimeout())
	})

	t.Run("Explicit", func(t *testing.T) {
		// shard_count and args are configurable.
		condition := util.Must(label.NewResolvedLabel("@@main+//:cond"))
		ruleTarget, err := callRule(
			t,
			model_starlark_pb.Rule_Definition_TEST,
			eval.NamedArg{Name: "size", Value: eval.String("small")},
			eval.NamedArg{Name: "timeout", Value: eval.String("long")},
			eval.NamedArg{Name: "flaky", Value: eval.True},
			eval.NamedArg{Name: "local", Value: eval.True},
			eval.NamedArg{Name: "shard_count", Value: model_starlark.NewSelect[object.LocalReference, model_core.CreatedObjectTree](
				[]model_starlark.SelectGroup{
					model_starlark.NewSelectGroup(
						map[label.ResolvedLabel]eval.Value{condition: eval.MakeInt(4)},
						eval.MakeInt(2),
						"",
					),
				},
				/* concatenationOperator = */ 0,
			)},
			eval.NamedArg{Name: "args", Value: eval.NewList([]eval.Value{eval.String("--foo")})},
		)
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.RuleTarget_TestBuilder{}).
			SetSize(model_starlark_pb.TestSize_SMALL).
			SetTimeout(model_starlark_pb.TestTimeout_LONG).
			SetFlaky(true).
			SetLocal(true).
			SetShardCount(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_GroupBuilder{}).
				SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
					SetConditionIdentifier("@@main+//:cond").
					SetValue(intValue(4).Build()).Build())).
				SetNoMatchValue(intValue(2).Build()).Build())).
			SetArgs(protorecord.BuildRepeatedMessage(noMatchGroup((&model_starlark_pb.ValueBuilder{}).
				SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
					SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
						SetLeaf(newStringValue("--foo").Build()).Build())).Build())).Build())), ruleTarget.GetTest())
	})

	t.Run("InvalidValues", func(t *testing.T) {
		for name, testCase := range map[string]struct {
			kwarg         eval.NamedArg
			expectedError string
		}{
			"Size":     {eval.NamedArg{Name: "size", Value: eval.String("huge")}, "attribute \"size\": invalid test size \"huge\""},
			"SizeCase": {eval.NamedArg{Name: "size", Value: eval.String("SMALL")}, "attribute \"size\": invalid test size \"SMALL\""},
			"Timeout":  {eval.NamedArg{Name: "timeout", Value: eval.String("forever")}, "attribute \"timeout\": invalid test timeout \"forever\""},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := callRule(t, model_starlark_pb.Rule_Definition_TEST, testCase.kwarg)
				require.ErrorContains(t, err, testCase.expectedError)
			})
		}
	})
}

func TestRuleCallOutputAttr(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	valueEncodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
		Context:                  ctx,
		ObjectEncoder:            encoder,
		ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
	}
	attr := model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
		model_starlark.NewOutputAttrType[object.LocalReference, model_core.CreatedObjectTree](""),
		/* defaultValue = */ nil,
		/* configurable = */ false,
	)

	// Outputs are never configurable, meaning they cannot be
	// provided using select().
	callRule := func(out eval.Value) error {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		targetRegistrar := model_starlark.NewTargetRegistrar[object.LocalReference, model_core.CreatedObjectTree](
			ctx,
			encoder,
			util.Must(chunking.NewParameters(16*1024, 8*(16*1024), referenceFormat)),
			objectManager,
			model_core.NewSimpleMessage[object.LocalReference](model_starlark_pb.InheritableAttrsView{}),
		)
		defer targetRegistrar.Discard()

		thread := newTestThread(t)
		thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)
		thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, valueEncodingOptions)

		identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%my_rule"))
		rule := model_starlark.NewRule(
			&identifier,
			model_starlark.NewStarlarkRuleDefinition[object.LocalReference, model_core.CreatedObjectTree](
				/* attrs = */ map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
					util.Must(label.NewStarlarkIdentifier("out")): attr,
				},
				/* buildSetting = */ nil,
				/* cfg = */ nil,
				/* execGroups = */ nil,
				/* implementation = */ nil,
				/* initializer = */ nil,
				/* provides = */ nil,
				model_starlark_pb.Rule_Definition_NON_EXECUTABLE,
				/* subrules = */ nil,
			),
		)
		_, err := eval.Call(thread, rule, eval.Args{Named: []eval.NamedArg{
			{Name: "name", Value: eval.String("t")},
			{Name: "out", Value: out},
		}})
		return err
	}

	outLabel := model_starlark.NewLabel[object.LocalReference, model_core.CreatedObjectTree](util.Must(label.NewResolvedLabel("@@main+//foo:a.txt")))
	require.NoError(t, callRule(outLabel))
	require.EqualError(t, callRule(model_starlark.NewSelect[object.LocalReference, model_core.CreatedObjectTree](
		[]model_starlark.SelectGroup{model_starlark.NewSelectGroup(nil, outLabel, "")},
		0,
	)), "invalid argument \"out\": attribute is not configurable, meaning select() cannot be used")
}

func TestRuleCallBuildSetting(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)

	// callRule invokes a bool build setting rule having the
	// provided attrs from within a BUILD file, returning the build
	// setting properties of the rule target that is registered.
	callRule := func(t *testing.T, attrs map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree], kwargs ...eval.NamedArg) (model_starlark_pb.RuleTarget_BuildSettingView, error) {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		targetRegistrar := model_starlark.NewTargetRegistrar[object.LocalReference, model_core.CreatedObjectTree](
			ctx,
			encoder,
			util.Must(chunking.NewParameters(16*1024, 8*(16*1024), referenceFormat)),
			objectManager,
			model_core.NewSimpleMessage[object.LocalReference](model_starlark_pb.InheritableAttrsView{}),
		)
		defer targetRegistrar.Discard()

		thread := newTestThread(t)
		thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)
		thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
		thread.SetLocal(model_starlark.LabelResolverKey, NewMockLabelResolver(ctrl))
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
			Context:                  ctx,
			ObjectEncoder:            encoder,
			ObjectCapturer:           objectManager,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
		})

		identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%my_flag"))
		rule := model_starlark.NewRule(
			&identifier,
			model_starlark.NewStarlarkRuleDefinition[object.LocalReference, model_core.CreatedObjectTree](
				attrs,
				model_starlark.NewBuildSetting(model_starlark.NewBoolBuildSettingType[object.LocalReference, model_core.CreatedObjectTree](), true),
				/* cfg = */ nil,
				/* execGroups = */ nil,
				/* implementation = */ nil,
				/* initializer = */ nil,
				/* provides = */ nil,
				model_starlark_pb.Rule_Definition_NON_EXECUTABLE,
				/* subrules = */ nil,
			),
		)
		if _, err := eval.Call(thread, rule, eval.Args{Named: append(
			[]eval.NamedArg{
				{Name: "name", Value: eval.String("t")},
				{Name: "build_setting_default", Value: eval.True},
			},
			kwargs...,
		)}); err != nil {
			return model_starlark_pb.RuleTarget_BuildSettingView{}, err
		}
		return targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("t")).GetRuleTarget().GetBuildSetting(), nil
	}
	targetScope := (&model_starlark_pb.BuildSettingScopeBuilder{}).
		SetTarget((&wellknown.EmptyBuilder{}).Build())

	t.Run("Defaults", func(t *testing.T) {
		buildSetting, err := callRule(t, nil)
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, targetScope, buildSetting.GetScope())
		require.False(t, buildSetting.GetOnLeaveScope().IsSet())
	})

	t.Run("Explicit", func(t *testing.T) {
		buildSetting, err := callRule(
			t,
			nil,
			eval.NamedArg{Name: "scope", Value: eval.String("exec:--:host_flag")},
			eval.NamedArg{Name: "on_leave_scope", Value: eval.False},
		)
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.BuildSettingScopeBuilder{}).
			SetExec("@@main+//foo:host_flag"), buildSetting.GetScope())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ValueBuilder{}).
			SetBool(false), buildSetting.GetOnLeaveScope())
	})

	t.Run("InvalidScope", func(t *testing.T) {
		_, err := callRule(t, nil, eval.NamedArg{Name: "scope", Value: eval.String("everywhere")})
		require.ErrorContains(t, err, "invalid build setting scope \"everywhere\"")
	})

	t.Run("InvalidOnLeaveScope", func(t *testing.T) {
		// on_leave_scope must match the type of the build
		// setting.
		_, err := callRule(t, nil, eval.NamedArg{Name: "on_leave_scope", Value: eval.String("false")})
		require.Error(t, err)
	})

	t.Run("SelectScope", func(t *testing.T) {
		// The scope needs to be known prior to configuration,
		// so it cannot be configurable.
		_, err := callRule(t, nil, eval.NamedArg{Name: "scope", Value: model_starlark.NewSelect[object.LocalReference, model_core.CreatedObjectTree](
			[]model_starlark.SelectGroup{
				model_starlark.NewSelectGroup(nil, eval.String("universal"), ""),
			},
			/* concatenationOperator = */ 0,
		)})
		require.Error(t, err)
	})
}

func TestRuleOutputToGenfiles(t *testing.T) {
	// Rules such as gRPC's generate_cc set output_to_genfiles,
	// which needs to be accepted.
	_, err := execBzlFile(
		newTestThread(t),
		util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl")),
		"def _impl(ctx):\n    pass\nmy_rule = rule(implementation = _impl, output_to_genfiles = True)\n",
		nil,
	)
	require.NoError(t, err)
}
