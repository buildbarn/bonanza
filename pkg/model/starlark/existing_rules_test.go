package starlark_test

import (
	"math/big"
	"slices"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// fakeExistingRulesResolver is a simple implementation of
// ExistingRulesResolver that is backed by a map of target definitions.
type fakeExistingRulesResolver map[string]*model_starlark_pb.Target_DefinitionBuilder

func (r fakeExistingRulesResolver) definitionView(name string) model_core.Message[model_starlark_pb.Target_DefinitionView, object.LocalReference] {
	return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.Target_DefinitionView](r[name]))
}

func (r fakeExistingRulesResolver) LookupExistingRule(targetName label.TargetName) (model_core.Message[model_starlark_pb.Target_DefinitionView, object.LocalReference], error) {
	if _, ok := r[targetName.String()]; !ok {
		return model_core.Message[model_starlark_pb.Target_DefinitionView, object.LocalReference]{}, nil
	}
	return r.definitionView(targetName.String()), nil
}

func (fakeExistingRulesResolver) GetTestSuiteTestReader() model_parser.MessageObjectReader[object.LocalReference, protorecord.Repeated[model_starlark_pb.TestSuite_TestNodeView]] {
	// Tests of test_suite() targets are always stored inline.
	return nil
}

func (r fakeExistingRulesResolver) ForEachExistingRule(yield func(targetName label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, object.LocalReference]) error) error {
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range r {
			if !yield(name) {
				return
			}
		}
	}) {
		if err := yield(util.Must(label.NewTargetName(name)), r.definitionView(name)); err != nil {
			return err
		}
	}
	return nil
}

func TestExistingRules(t *testing.T) {
	bzlFileBuiltins, _ := model_starlark.GetBuiltins[object.LocalReference, model_core.CreatedObjectTree]()
	native := bzlFileBuiltins["native"].(eval.HasAttrs)
	nativeExistingRule := util.Must(native.Attr(newTestThread(t), "existing_rule"))
	nativeExistingRules := util.Must(native.Attr(newTestThread(t), "existing_rules"))

	value := func(kind any) *model_starlark_pb.ValueBuilder {
		switch v := kind.(type) {
		case string:
			return newStringValue(v)
		case label.CanonicalLabel:
			return (&model_starlark_pb.ValueBuilder{}).
				SetLabel(v.String())
		case []*model_starlark_pb.ValueBuilder:
			elements := make([]*model_starlark_pb.ValueListBuilder, 0, len(v))
			for _, element := range v {
				elements = append(elements, (&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(element.Build()))
			}
			return (&model_starlark_pb.ValueBuilder{}).
				SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
					SetElements(protorecord.BuildAll(elements)).Build())
		case nil:
			return (&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build())
		}
		panic("unknown value kind")
	}
	newLabel := func(l string) label.CanonicalLabel {
		return util.Must(label.NewCanonicalLabel(l))
	}
	valueParts := func(groups ...*model_starlark_pb.Select_GroupBuilder) []*model_starlark_pb.Select_GroupBuilder {
		return groups
	}
	noMatch := func(v *model_starlark_pb.ValueBuilder, conditions ...*model_starlark_pb.Select_ConditionBuilder) *model_starlark_pb.Select_GroupBuilder {
		return (&model_starlark_pb.Select_GroupBuilder{}).
			SetConditions(protorecord.BuildAll(conditions)).
			SetNoMatchValue(v.Build())
	}

	newThread := func(t *testing.T, resolver model_starlark.ExistingRulesResolver[object.LocalReference]) *eval.Thread {
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
			Readers: &model_starlark.ValueReaders[object.LocalReference]{},
			LabelCreator: func(l label.ResolvedLabel) (eval.Value, error) {
				return model_starlark.NewLabel[object.LocalReference, model_core.CreatedObjectTree](l), nil
			},
		})
		thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(identifier label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
			require.Equal(t, "@@rules+//:defs.bzl%my_rule", identifier.String())
			return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
				SetRule((&model_starlark_pb.RuleBuilder{}).
					SetDefinition((&model_starlark_pb.Rule_DefinitionBuilder{}).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("_private").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).
								SetDefault(value("private").Build()).Build()).Build()).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("computed").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).
								SetDefault((&model_starlark_pb.ValueBuilder{}).
									SetFunction((&model_starlark_pb.FunctionBuilder{}).
										AddNamePath((&model_starlark_pb.Function_NameBuilder{}).
											SetName("_computed").Build()).Build()).Build()).Build()).Build()).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("defaulted").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).
								SetDefault(value("default").Build()).Build()).Build()).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("env").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetStringDict((&model_starlark_pb.Attr_StringDictTypeBuilder{}).Build()).Build()).Build()).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("opts").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetStringList((&model_starlark_pb.Attr_StringListTypeBuilder{}).Build()).Build()).Build()).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("srcs").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetStringList((&model_starlark_pb.Attr_StringListTypeBuilder{}).Build()).Build()).Build()).Build()).Build()))), nil
		}))
		if resolver != nil {
			thread.SetLocal(model_starlark.ExistingRulesResolverKey, resolver)
		}
		return thread
	}

	resolver := fakeExistingRulesResolver{
		"alias": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetAlias((&model_starlark_pb.AliasBuilder{}).
				SetActual(noMatch(value(newLabel("@@main+//foo:actual"))).Build()).Build()),
		"flag": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetLabelSetting((&model_starlark_pb.LabelSettingBuilder{}).
				SetBuildSettingDefault("@@main+//bar:default").
				SetFlag(true).
				SetOnLeaveScope("@@main+//bar:host").
				SetScope((&model_starlark_pb.BuildSettingScopeBuilder{}).
					SetExec("@@main+//bar:host_flag").Build()).Build()),
		"rule": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
				SetRuleIdentifier("@@rules+//:defs.bzl%my_rule").
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value(nil))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value(nil))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch((&model_starlark_pb.ValueBuilder{}).
						SetDict((&model_starlark_pb.DictBuilder{}).
							AddEntries((&model_starlark_pb.Dict_EntryNodeBuilder{}).
								SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
									SetKey(value("FILES").Build()).
									SetValue(value([]*model_starlark_pb.ValueBuilder{value(newLabel("@@main+//foo:f"))}).Build()).Build()).Build()).Build()))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(
						noMatch(value([]*model_starlark_pb.ValueBuilder{value("-O0")})),
						noMatch(value(nil), (&model_starlark_pb.Select_ConditionBuilder{}).
							SetConditionIdentifier("@@main+//:opt").
							SetValue(value([]*model_starlark_pb.ValueBuilder{value("-O2"), value(newLabel("@@main+//foo:opt.txt"))}).Build())),
					))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value([]*model_starlark_pb.ValueBuilder{
						value(newLabel("@@main+//foo:a.c")),
						value(newLabel("@@main+//bar:b.c")),
						value(newLabel("@@other+//baz:c.c")),
					}))))).Build()).
				AddExecCompatibleWith("@@main+//foo:exec").
				AddTags("manual").
				SetInheritableAttrs((&model_starlark_pb.InheritableAttrsBuilder{}).
					SetDeprecation("Don't use this").
					SetTestonly(true).Build()).Build()),
		"rule_test": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
				SetRuleIdentifier("@@rules+//:defs.bzl%my_rule").
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value("explicit"))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value("explicit"))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value(nil))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value(nil))))).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					SetValueParts(protorecord.BuildAll(valueParts(noMatch(value(nil))))).Build()).
				SetTargetCompatibleWith(protorecord.BuildAll(valueParts(noMatch(value([]*model_starlark_pb.ValueBuilder{value(newLabel("@@main+//:linux"))}))))).
				SetBuildSetting((&model_starlark_pb.RuleTarget_BuildSettingBuilder{}).
					SetDefault(value("setting").Build()).
					SetScope((&model_starlark_pb.BuildSettingScopeBuilder{}).
						SetUniversal((&wellknown.EmptyBuilder{}).Build()).Build()).Build()).
				SetTest((&model_starlark_pb.RuleTarget_TestBuilder{}).
					SetSize(model_starlark_pb.TestSize_LARGE).
					SetTimeout(model_starlark_pb.TestTimeout_LONG).
					SetFlaky(true).
					SetShardCount(protorecord.BuildAll(valueParts(noMatch((&model_starlark_pb.ValueBuilder{}).
						SetInt(model_starlark.EncodeInt(big.NewInt(3))))))).
					SetArgs(protorecord.BuildAll(valueParts(noMatch(value([]*model_starlark_pb.ValueBuilder{value("--verbose")}))))).Build()).Build()),
		"setting": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetLabelSetting((&model_starlark_pb.LabelSettingBuilder{}).
				SetScope((&model_starlark_pb.BuildSettingScopeBuilder{}).
					SetTarget((&wellknown.EmptyBuilder{}).Build()).Build()).Build()),
		"source.txt": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()),
		"suite": (&model_starlark_pb.Target_DefinitionBuilder{}).
			SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).
				AddTests((&model_starlark_pb.TestSuite_TestNodeBuilder{}).
					SetLeaf(wellknown.NewStringValue("@@main+//foo:test")).Build()).
				AddPositiveTags("fast").
				AddNegativeTags("flaky").
				AddSizes(model_starlark_pb.TestSize_SMALL).
				SetManual(true).Build()),
	}

	t.Run("ExistingRule", func(t *testing.T) {
		thread := newThread(t, resolver)
		for name, expected := range map[string]string{
			"alias":      `{"name": "alias", "kind": "alias", "actual": ":actual"}`,
			"flag":       `{"name": "flag", "kind": "label_flag", "build_setting_default": "//bar:default", "on_leave_scope": "//bar:host", "scope": "exec:--@@main+//bar:host_flag"}`,
			"rule":       `{"name": "rule", "kind": "my_rule", "defaulted": "default", "env": {"FILES": (":f",)}, "opts": <select>, "srcs": (":a.c", "//bar:b.c", "@@other+//baz:c.c"), "deprecation": "Don't use this", "exec_compatible_with": (":exec",), "tags": ("manual",), "target_compatible_with": (), "testonly": True}`,
			"rule_test":  `{"name": "rule_test", "kind": "my_rule", "computed": "explicit", "defaulted": "explicit", "env": None, "opts": None, "srcs": None, "deprecation": None, "exec_compatible_with": (), "tags": (), "target_compatible_with": ("//:linux",), "testonly": False, "build_setting_default": "setting", "scope": "universal", "args": ("--verbose",), "flaky": True, "local": False, "shard_count": 3, "size": "large", "timeout": "long"}`,
			"setting":    `{"name": "setting", "kind": "label_setting", "build_setting_default": None, "scope": "target"}`,
			"source.txt": `None`,
			"suite":      `{"name": "suite", "kind": "test_suite", "tags": ("fast", "-flaky", "small", "manual"), "tests": (":test",)}`,
			"missing":    `None`,
		} {
			v, err := eval.Call(thread, nativeExistingRule, eval.Args{Positional: []eval.Value{eval.String(name)}})
			require.NoError(t, err, name)
			require.Equal(t, expected, util.Must(eval.Repr(thread, v)), name)
			if d, ok := v.(eval.Dict); ok {
				require.Error(t, d.SetKey(thread, eval.String("x"), eval.None), name)
			}
		}
	})

	t.Run("SelectContents", func(t *testing.T) {
		// Contents of select() expressions should be converted
		// as well.
		thread := newThread(t, resolver)
		existingRule, err := eval.Call(thread, nativeExistingRule, eval.Args{Positional: []eval.Value{eval.String("rule")}})
		require.NoError(t, err)
		opts, _, err := existingRule.(eval.Dict).Get(thread, eval.String("opts"))
		require.NoError(t, err)
		encodedOpts, err := encodeValueView(model_starlark.EncodeValue[object.LocalReference, model_core.CreatedObjectTree](
			thread,
			opts,
			nil,
			/* currentIdentifier = */ nil,
			&model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
				Context:                  t.Context(),
				ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
				ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
			},
		))
		require.NoError(t, err)
		tuple := func(elements ...*model_starlark_pb.ValueBuilder) *model_starlark_pb.ValueBuilder {
			tuple := &list_pb.ListBuilder[model_starlark_pb.ValueListView]{}
			for _, element := range elements {
				tuple.AddElements((&model_starlark_pb.ValueListBuilder{}).
					SetLeaf(element.Build()).Build())
			}
			return (&model_starlark_pb.ValueBuilder{}).SetTuple(tuple.Build())
		}
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ValueBuilder{}).
			SetSelect((&model_starlark_pb.SelectBuilder{}).
				SetGroups(protorecord.BuildAll(valueParts(
					noMatch(tuple(value("-O0"))),
					noMatch(value(nil), (&model_starlark_pb.Select_ConditionBuilder{}).
						SetConditionIdentifier("@@main+//:opt").
						SetValue(tuple(value("-O2"), value(":opt.txt")).Build())),
				))).
				SetConcatenationOperator(model_starlark_pb.Select_PLUS).Build()), encodedOpts.Message)
	})

	t.Run("ExistingRules", func(t *testing.T) {
		// Only rule targets should be returned.
		thread := newThread(t, resolver)
		v, err := eval.Call(thread, nativeExistingRules, eval.Args{})
		require.NoError(t, err)
		existingRules := v.(eval.Dict)
		var names []string
		for key := range existingRules.Iterate(thread, nil) {
			names = append(names, string(key.(eval.String)))
		}
		require.Equal(t, []string{"alias", "flag", "rule", "rule_test", "setting", "suite"}, names)

		// The results should be immutable.
		require.Error(t, existingRules.SetKey(thread, eval.String("x"), eval.None))
		alias, _, err := existingRules.Get(thread, eval.String("alias"))
		require.NoError(t, err)
		require.Error(t, alias.(eval.Dict).SetKey(thread, eval.String("x"), eval.None))
	})

	t.Run("OmitMacroInternals", func(t *testing.T) {
		thread := newThread(t, resolver)
		_, err := eval.Call(thread, nativeExistingRules, eval.Args{Named: []eval.NamedArg{{Name: "omit_macro_internals", Value: eval.True}}})
		require.EqualError(t, err, "omitting targets declared by symbolic macros is not supported")
	})

	t.Run("ModuleExtension", func(t *testing.T) {
		// Module extensions may call these functions, but they
		// act as if no repos have been declared.
		thread := newThread(t, nil)
		thread.SetLocal(model_starlark.RepoRegistrarKey, model_starlark.NewRepoRegistrar[model_core.NoopReferenceMetadata]())
		v, err := eval.Call(thread, nativeExistingRule, eval.Args{Positional: []eval.Value{eval.String("some_repo")}})
		require.NoError(t, err)
		require.Equal(t, eval.None, v)
		v, err = eval.Call(thread, nativeExistingRules, eval.Args{})
		require.NoError(t, err)
		n, err := v.(eval.Dict).Len(thread)
		require.NoError(t, err)
		require.Equal(t, 0, n)
	})

	t.Run("OutsideFinalizer", func(t *testing.T) {
		// Existing rules can only be obtained from within
		// finalizers.
		thread := newThread(t, nil)
		_, err := eval.Call(thread, nativeExistingRule, eval.Args{Positional: []eval.Value{eval.String("alias")}})
		require.EqualError(t, err, "existing rules can only be obtained from within finalizers and module extensions")
		_, err = eval.Call(thread, nativeExistingRules, eval.Args{})
		require.EqualError(t, err, "existing rules can only be obtained from within finalizers and module extensions")
	})
}
