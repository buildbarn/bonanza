package starlark

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// ExistingRulesResolverKey is the key under which an instance of
// ExistingRulesResolver is stored in the thread local variables of a
// Starlark thread that is expanding a finalizer. It is used by
// native.existing_rule() and native.existing_rules().
const ExistingRulesResolverKey = "existing_rules_resolver"

// ExistingRulesResolver is used by native.existing_rule() and
// native.existing_rules() to obtain the targets in the current package
// that finalizers may observe.
type ExistingRulesResolver[TReference any] interface {
	// LookupExistingRule returns the definition of a target in the
	// current package. If no such target exists, an unset message
	// is returned.
	//
	// Unlike Bazel, targets declared by other finalizers may be
	// returned. Looking up names in the namespace of the finalizer
	// that is being expanded fails due to cyclic dependencies.
	LookupExistingRule(targetName pg_label.TargetName) (model_core.Message[model_starlark_pb.Target_DefinitionView, TReference], error)

	// ForEachExistingRule calls a function for each target that
	// finalizers may observe, in alphabetical order.
	ForEachExistingRule(yield func(targetName pg_label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) error) error

	// GetTestSuiteTestReader returns a reader for objects containing
	// the tests of test_suite() targets, which are needed to report
	// the value of their "tests" attribute.
	GetTestSuiteTestReader() model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_starlark_pb.TestSuite_TestNodeView]]
}

var errExistingRulesUnavailable = errors.New("existing rules can only be obtained from within finalizers and module extensions")

func getExistingRulesResolver[TReference any](thread *eval.Thread) (ExistingRulesResolver[TReference], bool) {
	existingRulesResolver := thread.Local(ExistingRulesResolverKey)
	if existingRulesResolver == nil {
		return nil, false
	}
	return existingRulesResolver.(ExistingRulesResolver[TReference]), true
}

// getModuleExtensionRepoRegistrar returns the RepoRegistrar of the
// module extension that is being evaluated, if any. Like Bazel,
// native.existing_rule() and native.existing_rules() can be called
// from within module extensions, in which case they return the repos
// that the module extension declared so far. This is commonly used to
// declare repos conditionally (e.g., "if not
// native.existing_rule(name): http_archive(name = name, ...)").
func getModuleExtensionRepoRegistrar[TMetadata model_core.ReferenceMetadata](thread *eval.Thread) (*RepoRegistrar[TMetadata], bool) {
	repoRegistrar, ok := thread.Local(RepoRegistrarKey).(*RepoRegistrar[TMetadata])
	return repoRegistrar, ok
}

// newExistingRepo returns the value that native.existing_rule() and
// native.existing_rules() return for a repo declared by a module
// extension. Unlike Bazel, it only contains the name of the repo and
// the name of its repository rule, as opposed to all attributes.
func newExistingRepo(thread *eval.Thread, name, repositoryRuleIdentifier string) (eval.Value, error) {
	kind := repositoryRuleIdentifier[strings.LastIndexByte(repositoryRuleIdentifier, '%')+1:]
	return eval.NewImmutableDict(thread, [][2]eval.Value{
		{eval.String("kind"), eval.String(kind)},
		{eval.String("name"), eval.String(name)},
	})
}

func nativeExistingRule[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	existingRulesResolver, ok := getExistingRulesResolver[TReference](thread)
	if !ok {
		repoRegistrar, ok := getModuleExtensionRepoRegistrar[TMetadata](thread)
		if !ok {
			return nil, errExistingRulesUnavailable
		}
		var name string
		if err := eval.UnpackArgs(
			thread, b.Name(), args,
			"name", unpack.Bind(&name, unpack.String),
		); err != nil {
			return nil, err
		}
		repositoryRuleIdentifier, ok := repoRegistrar.repositoryRuleIdentifiers[name]
		if !ok {
			return eval.None, nil
		}
		return newExistingRepo(thread, name, repositoryRuleIdentifier)
	}
	var name pg_label.TargetName
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"name", unpack.Bind(&name, unpack.TargetName),
	); err != nil {
		return nil, err
	}

	definition, err := existingRulesResolver.LookupExistingRule(name)
	if err != nil {
		return nil, err
	}
	if !definition.IsSet() {
		return eval.None, nil
	}
	existingRule, err := newExistingRule[TReference, TMetadata](thread, existingRulesResolver, name, definition)
	if err != nil {
		return nil, fmt.Errorf("target %#v: %w", name.String(), err)
	}
	if existingRule == nil {
		return eval.None, nil
	}
	return existingRule, nil
}

func nativeExistingRules[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, b *eval.Builtin, args eval.Args) (eval.Value, error) {
	existingRulesResolver, gotExistingRulesResolver := getExistingRulesResolver[TReference](thread)
	repoRegistrar, gotRepoRegistrar := getModuleExtensionRepoRegistrar[TMetadata](thread)
	if !gotExistingRulesResolver && !gotRepoRegistrar {
		return nil, errExistingRulesUnavailable
	}
	omitMacroInternals := false
	if err := eval.UnpackArgs(
		thread, b.Name(), args,
		"omit_macro_internals?", unpack.Bind(&omitMacroInternals, unpack.Bool),
	); err != nil {
		return nil, err
	}
	if !gotExistingRulesResolver {
		// Called from within a module extension.
		existingRepos := make([][2]eval.Value, 0, len(repoRegistrar.repos))
		for _, name := range slices.Sorted(maps.Keys(repoRegistrar.repos)) {
			existingRepo, err := newExistingRepo(thread, name, repoRegistrar.repositoryRuleIdentifiers[name])
			if err != nil {
				return nil, err
			}
			existingRepos = append(existingRepos, [2]eval.Value{eval.String(name), existingRepo})
		}
		return eval.NewImmutableDict(thread, existingRepos)
	}
	if omitMacroInternals {
		return nil, errors.New("omitting targets declared by symbolic macros is not supported")
	}

	var existingRules [][2]eval.Value
	if err := existingRulesResolver.ForEachExistingRule(func(targetName pg_label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) error {
		existingRule, err := newExistingRule[TReference, TMetadata](thread, existingRulesResolver, targetName, definition)
		if err != nil {
			return fmt.Errorf("target %#v: %w", targetName.String(), err)
		}
		if existingRule != nil {
			existingRules = append(existingRules, [2]eval.Value{eval.String(targetName.String()), existingRule})
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return eval.NewImmutableDict(thread, existingRules)
}

// existingRuleBuilder is used to construct the dict that is returned
// by native.existing_rule() and native.existing_rules().
type existingRuleBuilder[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	thread              *eval.Thread
	currentPackage      pg_label.CanonicalPackage
	options             *ValueDecodingOptions[TReference]
	testSuiteTestReader model_parser.MessageObjectReader[TReference, protorecord.Repeated[model_starlark_pb.TestSuite_TestNodeView]]
	attrs               [][2]eval.Value
}

func (b *existingRuleBuilder[TReference, TMetadata]) set(name string, value eval.Value) error {
	b.attrs = append(b.attrs, [2]eval.Value{eval.String(name), value})
	return nil
}

// setValue sets an attribute to a value that is decoded from storage.
// Like Bazel, labels are converted to strings, and lists are converted
// to tuples.
func (b *existingRuleBuilder[TReference, TMetadata]) setValue(name string, value eval.Value) error {
	convertedValue, err := b.convertValue(value)
	if err != nil {
		return fmt.Errorf("attr %#v: %w", name, err)
	}
	return b.set(name, convertedValue)
}

func (b *existingRuleBuilder[TReference, TMetadata]) setValueParts(name string, valueParts model_core.Message[protorecord.Repeated[model_starlark_pb.Select_GroupView], TReference], concatenationOperator syntax.Token) error {
	value, err := b.decodeValueParts(valueParts, concatenationOperator)
	if err != nil {
		return fmt.Errorf("attr %#v: %w", name, err)
	}
	return b.setValue(name, value)
}

// decodeValueParts decodes the value of an attribute that may be
// configurable. Values that don't depend on any conditions are
// returned as is. All other values are returned as select() objects.
func (b *existingRuleBuilder[TReference, TMetadata]) decodeValueParts(valueParts model_core.Message[protorecord.Repeated[model_starlark_pb.Select_GroupView], TReference], concatenationOperator syntax.Token) (eval.Value, error) {
	if groups := valueParts.Message; groups.Len() == 1 && groups.At(0).GetConditions().IsEmpty() {
		if groups.At(0).WhichNoMatch() == model_starlark_pb.Select_Group_NoMatchValue_case {
			return DecodeValue[TReference, TMetadata](b.thread, model_core.Nested(valueParts, groups.At(0).GetNoMatchValue()), nil)
		}
	}
	return DecodeSelectGroups[TReference, TMetadata](b.thread, valueParts, concatenationOperator)
}

func (b *existingRuleBuilder[TReference, TMetadata]) labelToString(l pg_label.ResolvedLabel) string {
	canonicalLabel, err := l.AsCanonical()
	if err != nil {
		return l.String()
	}
	canonicalPackage := canonicalLabel.GetCanonicalPackage()
	if canonicalPackage == b.currentPackage {
		return ":" + canonicalLabel.GetTargetName().String()
	}
	if canonicalPackage.GetCanonicalRepo() == b.currentPackage.GetCanonicalRepo() {
		return "//" + canonicalPackage.GetPackagePath() + ":" + canonicalLabel.GetTargetName().String()
	}
	return canonicalLabel.String()
}

func (b *existingRuleBuilder[TReference, TMetadata]) labelStringsToTuple(labels []string) ([]eval.Value, error) {
	tuple := make([]eval.Value, 0, len(labels))
	for _, l := range labels {
		resolvedLabel, err := pg_label.NewResolvedLabel(l)
		if err != nil {
			return nil, fmt.Errorf("invalid label %#v: %w", l, err)
		}
		tuple = append(tuple, eval.String(b.labelToString(resolvedLabel)))
	}
	return tuple, nil
}

// convertValue converts a value that is decoded from storage to the
// form in which native.existing_rule() returns it.
func (b *existingRuleBuilder[TReference, TMetadata]) convertValue(value eval.Value) (eval.Value, error) {
	switch v := value.(type) {
	case Label[TReference, TMetadata]:
		return eval.String(b.labelToString(v.value)), nil
	case eval.List, eval.Tuple:
		var tuple []eval.Value
		var errIter error
		for element := range v.(eval.Iterable).Iterate(b.thread, &errIter) {
			convertedElement, err := b.convertValue(element)
			if err != nil {
				return nil, err
			}
			tuple = append(tuple, convertedElement)
		}
		if errIter != nil {
			return nil, errIter
		}
		return eval.NewTuple(tuple), nil
	case eval.Dict:
		var entries [][2]eval.Value
		var errIter error
		for key, value := range v.Items(b.thread, &errIter) {
			convertedKey, err := b.convertValue(key)
			if err != nil {
				return nil, err
			}
			convertedValue, err := b.convertValue(value)
			if err != nil {
				return nil, err
			}
			entries = append(entries, [2]eval.Value{convertedKey, convertedValue})
		}
		if errIter != nil {
			return nil, errIter
		}
		return eval.NewImmutableDict(b.thread, entries)
	case *Select[TReference, TMetadata]:
		groups := make([]SelectGroup, 0, len(v.groups))
		for _, group := range v.groups {
			conditions := make(map[pg_label.ResolvedLabel]eval.Value, len(group.conditions))
			for condition, conditionValue := range group.conditions {
				convertedConditionValue, err := b.convertValue(conditionValue)
				if err != nil {
					return nil, err
				}
				conditions[condition] = convertedConditionValue
			}
			var defaultValue eval.Value
			if group.defaultValue != nil {
				var err error
				defaultValue, err = b.convertValue(group.defaultValue)
				if err != nil {
					return nil, err
				}
			}
			groups = append(groups, NewSelectGroup(conditions, defaultValue, group.noMatchError))
		}
		return NewSelect[TReference, TMetadata](groups, v.concatenationOperator), nil
	default:
		return value, nil
	}
}

var (
	testSizeNames = map[model_starlark_pb.TestSize]string{
		model_starlark_pb.TestSize_SMALL:    "small",
		model_starlark_pb.TestSize_MEDIUM:   "medium",
		model_starlark_pb.TestSize_LARGE:    "large",
		model_starlark_pb.TestSize_ENORMOUS: "enormous",
	}
	testTimeoutNames = map[model_starlark_pb.TestTimeout]string{
		model_starlark_pb.TestTimeout_SHORT:    "short",
		model_starlark_pb.TestTimeout_MODERATE: "moderate",
		model_starlark_pb.TestTimeout_LONG:     "long",
		model_starlark_pb.TestTimeout_ETERNAL:  "eternal",
	}
)

// newExistingRule creates the dict that is returned by
// native.existing_rule() for a given target. Like Bazel, the dict
// contains the name and the kind of the target, and the values of its
// public attributes. Unset attributes having computed defaults are
// omitted. If the target is not a rule target, nil is returned.
func newExistingRule[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, existingRulesResolver ExistingRulesResolver[TReference], targetName pg_label.TargetName, definition model_core.Message[model_starlark_pb.Target_DefinitionView, TReference]) (eval.Value, error) {
	options, err := getValueDecodingOptions[TReference](thread)
	if err != nil {
		return nil, err
	}
	b := existingRuleBuilder[TReference, TMetadata]{
		thread:              thread,
		currentPackage:      thread.Local(CanonicalPackageKey).(pg_label.CanonicalPackage),
		options:             options,
		testSuiteTestReader: existingRulesResolver.GetTestSuiteTestReader(),
	}
	if err := b.set("name", eval.String(targetName.String())); err != nil {
		return nil, err
	}

	switch definition.Message.WhichKind() {
	case model_starlark_pb.Target_Definition_Alias_case:
		if err := b.set("kind", eval.String("alias")); err != nil {
			return nil, err
		}
		if err := b.setValueParts(
			"actual",
			model_core.Nested(definition, protorecord.NewRepeatedFromSlice([]model_starlark_pb.Select_GroupView{definition.Message.GetAlias().GetActual()})),
			0,
		); err != nil {
			return nil, err
		}
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		labelSetting := definition.Message.GetLabelSetting()
		ruleKind := "label_setting"
		if labelSetting.GetFlag() {
			ruleKind = "label_flag"
		}
		if err := b.set("kind", eval.String(ruleKind)); err != nil {
			return nil, err
		}
		var buildSettingDefault eval.Value = eval.None
		if d := labelSetting.GetBuildSettingDefault(); d != "" {
			buildSettingDefaults, err := b.labelStringsToTuple([]string{d})
			if err != nil {
				return nil, err
			}
			buildSettingDefault = buildSettingDefaults[0]
		}
		if err := b.set("build_setting_default", buildSettingDefault); err != nil {
			return nil, err
		}
		if l := labelSetting.GetOnLeaveScope(); l != "" {
			onLeaveScopes, err := b.labelStringsToTuple([]string{l})
			if err != nil {
				return nil, err
			}
			if err := b.set("on_leave_scope", onLeaveScopes[0]); err != nil {
				return nil, err
			}
		}
		scope, err := FormatBuildSettingScope(labelSetting.GetScope())
		if err != nil {
			return nil, err
		}
		if err := b.set("scope", eval.String(scope)); err != nil {
			return nil, err
		}
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		if err := b.addRuleTargetAttrs(model_core.Nested(definition, definition.Message.GetRuleTarget())); err != nil {
			return nil, err
		}
	case model_starlark_pb.Target_Definition_TestSuite_case:
		if err := b.addTestSuiteAttrs(model_core.Nested(definition, definition.Message.GetTestSuite())); err != nil {
			return nil, err
		}
	default:
		// Not a rule target.
		return nil, nil
	}

	return eval.NewImmutableDict(thread, b.attrs)
}

func (b *existingRuleBuilder[TReference, TMetadata]) addRuleTargetAttrs(ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, TReference]) error {
	ruleIdentifierStr := ruleTarget.Message.GetRuleIdentifier()
	ruleIdentifier, err := pg_label.NewCanonicalStarlarkIdentifier(ruleIdentifierStr)
	if err != nil {
		return fmt.Errorf("invalid rule identifier %#v: %w", ruleIdentifierStr, err)
	}
	if err := b.set("kind", eval.String(ruleIdentifier.GetStarlarkIdentifier().String())); err != nil {
		return err
	}

	// Obtain the definition of the rule, so that the values of
	// public attributes can be matched with their names and
	// default values.
	ruleValue, err := b.thread.Local(GlobalResolverKey).(GlobalResolver[TReference])(ruleIdentifier)
	if err != nil {
		return err
	}
	ruleDefinition, err := getRuleDefinitionFromProto(ruleValue)
	if err != nil {
		return fmt.Errorf("identifier %#v: %w", ruleIdentifier.String(), err)
	}

	publicAttrValues := ruleTarget.Message.GetPublicAttrValues()
	publicAttrValuesIndex := 0
	for namedAttr := range ruleDefinition.Message.GetAttrs().Values() {
		name := namedAttr.GetName()
		if strings.HasPrefix(name, "_") {
			continue
		}
		attr := namedAttr.GetAttr()
		if publicAttrValuesIndex >= publicAttrValues.Len() {
			return errors.New("rule target has fewer public attr values than the rule definition has public attrs")
		}
		valueParts := model_core.Nested(ruleTarget, publicAttrValues.At(publicAttrValuesIndex).GetValueParts())
		publicAttrValuesIndex++

		if groups := valueParts.Message; groups.Len() == 1 && groups.At(0).GetConditions().IsEmpty() &&
			groups.At(0).WhichNoMatch() == model_starlark_pb.Select_Group_NoMatchValue_case &&
			groups.At(0).GetNoMatchValue().WhichKind() == model_starlark_pb.Value_None_case {
			// No value provided. Use the
			// default value of the attribute,
			// unless it is computed.
			defaultValue := attr.GetDefault()
			if defaultValue.WhichKind() == model_starlark_pb.Value_Function_case {
				continue
			}
			var value eval.Value = eval.None
			if defaultValue.IsSet() {
				value, err = DecodeValue[TReference, TMetadata](b.thread, model_core.Nested(ruleDefinition, defaultValue), nil)
				if err != nil {
					return fmt.Errorf("attr %#v: %w", name, err)
				}
			}
			if err := b.setValue(name, value); err != nil {
				return err
			}
			continue
		}

		attrType, err := DecodeAttrType[TReference, TMetadata](model_core.Nested(ruleDefinition, attr))
		if err != nil {
			return fmt.Errorf("attr %#v: %w", name, err)
		}
		if err := b.setValueParts(name, valueParts, attrType.GetCanonicalizer(b.currentPackage).GetConcatenationOperator()); err != nil {
			return err
		}
	}
	if publicAttrValuesIndex < publicAttrValues.Len() {
		return errors.New("rule target has more public attr values than the rule definition has public attrs")
	}

	// Attributes that are common to all rule targets.
	inheritableAttrs := ruleTarget.Message.GetInheritableAttrs()
	var deprecation eval.Value = eval.None
	if d := inheritableAttrs.GetDeprecation(); d != "" {
		deprecation = eval.String(d)
	}
	if err := b.set("deprecation", deprecation); err != nil {
		return err
	}
	execCompatibleWith, err := b.labelStringsToTuple(ruleTarget.Message.GetExecCompatibleWith())
	if err != nil {
		return fmt.Errorf("attr \"exec_compatible_with\": %w", err)
	}
	if err := b.set("exec_compatible_with", eval.NewTuple(execCompatibleWith)); err != nil {
		return err
	}
	ruleTags := ruleTarget.Message.GetTags()
	tags := make([]eval.Value, 0, len(ruleTags))
	for _, tag := range ruleTags {
		tags = append(tags, eval.String(tag))
	}
	if err := b.set("tags", eval.NewTuple(tags)); err != nil {
		return err
	}
	if targetCompatibleWith := ruleTarget.Message.GetTargetCompatibleWith(); !targetCompatibleWith.IsEmpty() {
		if err := b.setValueParts("target_compatible_with", model_core.Nested(ruleTarget, targetCompatibleWith), syntax.PLUS); err != nil {
			return err
		}
	} else if err := b.set("target_compatible_with", eval.NewTuple(nil)); err != nil {
		return err
	}
	if err := b.set("testonly", eval.Bool(inheritableAttrs.GetTestonly())); err != nil {
		return err
	}

	if buildSetting := ruleTarget.Message.GetBuildSetting(); buildSetting.IsSet() {
		if buildSettingDefault := buildSetting.GetDefault(); buildSettingDefault.IsSet() {
			value, err := DecodeValue[TReference, TMetadata](b.thread, model_core.Nested(ruleTarget, buildSettingDefault), nil)
			if err != nil {
				return fmt.Errorf("attr \"build_setting_default\": %w", err)
			}
			if err := b.setValue("build_setting_default", value); err != nil {
				return err
			}
		}
		if onLeaveScope := buildSetting.GetOnLeaveScope(); onLeaveScope.IsSet() {
			value, err := DecodeValue[TReference, TMetadata](b.thread, model_core.Nested(ruleTarget, onLeaveScope), nil)
			if err != nil {
				return fmt.Errorf("attr \"on_leave_scope\": %w", err)
			}
			if err := b.setValue("on_leave_scope", value); err != nil {
				return err
			}
		}
		scopeStr, err := FormatBuildSettingScope(buildSetting.GetScope())
		if err != nil {
			return fmt.Errorf("attr \"scope\": %w", err)
		}
		if err := b.set("scope", eval.String(scopeStr)); err != nil {
			return err
		}
	}

	if test := ruleTarget.Message.GetTest(); test.IsSet() {
		if args := test.GetArgs(); !args.IsEmpty() {
			if err := b.setValueParts("args", model_core.Nested(ruleTarget, args), syntax.PLUS); err != nil {
				return err
			}
		} else if err := b.set("args", eval.NewTuple(nil)); err != nil {
			return err
		}
		if err := b.set("flaky", eval.Bool(test.GetFlaky())); err != nil {
			return err
		}
		if err := b.set("local", eval.Bool(test.GetLocal())); err != nil {
			return err
		}
		if shardCount := test.GetShardCount(); !shardCount.IsEmpty() {
			if err := b.setValueParts("shard_count", model_core.Nested(ruleTarget, shardCount), 0); err != nil {
				return err
			}
		} else if err := b.set("shard_count", eval.None); err != nil {
			return err
		}
		if err := b.set("size", eval.String(testSizeNames[test.GetSize()])); err != nil {
			return err
		}
		if err := b.set("timeout", eval.String(testTimeoutNames[test.GetTimeout()])); err != nil {
			return err
		}
	}
	return nil
}

func (b *existingRuleBuilder[TReference, TMetadata]) addTestSuiteAttrs(testSuite model_core.Message[model_starlark_pb.TestSuiteView, TReference]) error {
	if err := b.set("kind", eval.String("test_suite")); err != nil {
		return err
	}

	// Test suites store their tags in a decomposed form.
	// Reconstruct them.
	var tags []eval.Value
	for _, tag := range testSuite.Message.GetPositiveTags() {
		tags = append(tags, eval.String(tag))
	}
	for _, tag := range testSuite.Message.GetNegativeTags() {
		tags = append(tags, eval.String("-"+tag))
	}
	if sizes := testSuite.Message.GetSizes(); len(sizes) < len(testSizeNames) {
		for _, size := range sizes {
			tags = append(tags, eval.String(testSizeNames[size]))
		}
	}
	if testSuite.Message.GetManual() {
		tags = append(tags, eval.String("manual"))
	}
	if err := b.set("tags", eval.NewTuple(tags)); err != nil {
		return err
	}

	var tests []string
	var errIter error
	for test := range btree.AllLeaves(
		b.thread.Context(),
		b.testSuiteTestReader,
		model_core.Nested(testSuite, testSuite.Message.GetTests()),
		&errIter,
	) {
		tests = append(tests, test.Message.GetValue())
	}
	if errIter != nil {
		return errIter
	}
	testsTuple, err := b.labelStringsToTuple(tests)
	if err != nil {
		return fmt.Errorf("attr \"tests\": %w", err)
	}
	return b.set("tests", eval.NewTuple(testsTuple))
}
