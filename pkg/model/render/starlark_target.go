package render

import (
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/storage/object"
)

// starlarkTargetArgument is a keyword argument of a call to a rule or
// macro in a BUILD file.
type starlarkTargetArgument struct {
	name  string
	value Doc
}

// starlarkTargetCall renders a call to a rule or macro in a BUILD file.
// As opposed to other function calls, each argument is always placed on
// a separate line, followed by a comma. The name of the target is
// placed first, followed by all other arguments in alphabetical order.
func starlarkTargetCall(callee Doc, name string, arguments []starlarkTargetArgument) Doc {
	slices.SortFunc(arguments, func(a, b starlarkTargetArgument) int {
		return strings.Compare(a.name, b.name)
	})
	parts := make([]Doc, 0, 3*len(arguments)+3)
	parts = append(parts, Line(), starlarkKeywordArgument("name", starlarkString(name)), Text(","))
	for _, argument := range arguments {
		parts = append(parts, Line(), starlarkKeywordArgument(argument.name, argument.value), Text(","))
	}
	return Concat(
		callee,
		Text("("),
		Nest(Concat(parts...)),
		Line(),
		Text(")"),
	)
}

func (sr *StarlarkRenderer) renderSelectGroupViews(groups model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.Select_GroupView], object.LocalReference], operator string) Doc {
	docs := make([]Doc, 0, groups.Message.Len())
	for group := range groups.Message.Values() {
		docs = append(docs, sr.renderSelectGroup(model_core.Nested(groups, group)))
	}
	return joinStarlarkSelectGroups(docs, operator)
}

// isEmptyListAttrValue returns true if the value of an attribute
// consists exclusively of empty lists that are not wrapped in a
// select() expression. This is used to omit attributes like
// target_compatible_with, which are always set, but are empty in the
// common case.
func isEmptyListAttrValue(groups protorecord.RepeatedMessage[model_starlark_pb.Select_GroupView]) bool {
	for group := range groups.Values() {
		if !group.GetConditions().IsEmpty() {
			return false
		}
		noMatch := group.GetNoMatchValue()
		if !noMatch.IsSet() {
			return false
		}
		list := noMatch.GetList()
		if !list.IsSet() || !list.GetElements().IsEmpty() {
			return false
		}
	}
	return true
}

// isIntAttrValue returns true if the value of an attribute consists of
// a single int that is not wrapped in a select() expression, having a
// given value. This is used to omit attributes like shard_count, which
// are always set, but have a default value in the common case.
func isIntAttrValue(groups protorecord.RepeatedMessage[model_starlark_pb.Select_GroupView], expected int64) bool {
	if groups.Len() != 1 || !groups.At(0).GetConditions().IsEmpty() {
		return false
	}
	defaultValue := groups.At(0).GetNoMatchValue()
	if defaultValue.WhichKind() != model_starlark_pb.Value_Int_case {
		return false
	}
	value := model_starlark.DecodeInt(defaultValue.GetInt())
	return value.IsInt64() && value.Int64() == expected
}

// renderRuleTargetArguments renders the arguments of a call to a rule
// whose values have been provided explicitly. As rule targets only
// store the values of public attributes, their names need to be
// provided separately, in the order in which they are declared by the
// rule.
func (sr *StarlarkRenderer) renderRuleTargetArguments(ruleTarget model_core.Message[model_starlark_pb.RuleTargetView, object.LocalReference], publicAttrNames []string) []starlarkTargetArgument {
	publicAttrValues := ruleTarget.Message.GetPublicAttrValues()
	if publicAttrValues.Len() != len(publicAttrNames) {
		return []starlarkTargetArgument{{
			name:  "public_attrs",
			value: starlarkErrorf("Rule target has %d public attr values, while %d public attr names were provided", publicAttrValues.Len(), len(publicAttrNames)),
		}}
	}

	var arguments []starlarkTargetArgument
	for i, publicAttrValue := range publicAttrValues.All() {
		valueParts := publicAttrValue.GetValueParts()
		if valueParts.Len() == 1 && valueParts.At(0).GetConditions().IsEmpty() &&
			valueParts.At(0).GetNoMatchValue().WhichKind() == model_starlark_pb.Value_None_case {
			continue
		}
		arguments = append(arguments, starlarkTargetArgument{
			name:  publicAttrNames[i],
			value: sr.renderSelectGroupViews(model_core.Nested(ruleTarget, valueParts), "+"),
		})
	}

	// Attributes that are common to all rules.
	if l := ruleTarget.Message.GetExecCompatibleWith(); l.Len() > 0 {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "exec_compatible_with",
			value: starlarkStringList(l.ToSlice()),
		})
	}
	if l := ruleTarget.Message.GetTags(); l.Len() > 0 {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "tags",
			value: starlarkStringList(l.ToSlice()),
		})
	}
	if l := ruleTarget.Message.GetTargetCompatibleWith(); !isEmptyListAttrValue(l) {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "target_compatible_with",
			value: sr.renderSelectGroupViews(model_core.Nested(ruleTarget, l), "+"),
		})
	}
	if v := ruleTarget.Message.GetBuildSetting().GetDefault(); v.IsSet() {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "build_setting_default",
			value: sr.ValueView(model_core.Nested(ruleTarget, v)),
		})
	}
	if v := ruleTarget.Message.GetBuildSetting().GetOnLeaveScope(); v.IsSet() {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "on_leave_scope",
			value: sr.ValueView(model_core.Nested(ruleTarget, v)),
		})
	}
	if v := ruleTarget.Message.GetBuildSetting(); v.IsSet() && !isDefaultBuildSettingScope(v.GetScope()) {
		arguments = append(arguments, starlarkTargetArgument{
			name:  "scope",
			value: renderBuildSettingScope(v.GetScope()),
		})
	}

	// Attributes that are common to all tests. Only render the ones
	// whose values differ from the defaults.
	if test := ruleTarget.Message.GetTest(); test.IsSet() {
		if l := test.GetArgs(); !isEmptyListAttrValue(l) {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "args",
				value: sr.renderSelectGroupViews(model_core.Nested(ruleTarget, l), "+"),
			})
		}
		if test.GetFlaky() {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "flaky",
				value: starlarkBool(true),
			})
		}
		if test.GetLocal() {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "local",
				value: starlarkBool(true),
			})
		}
		if l := test.GetShardCount(); !isIntAttrValue(l, 1) {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "shard_count",
				value: sr.renderSelectGroupViews(model_core.Nested(ruleTarget, l), "+"),
			})
		}
		if test.GetSize() != model_starlark_pb.TestSize_MEDIUM {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "size",
				value: starlarkString(model_starlark.FormatTestSize(test.GetSize())),
			})
		}
		if test.GetTimeout() != model_starlark.GetDefaultTestTimeout(test.GetSize()) {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "timeout",
				value: starlarkString(model_starlark.FormatTestTimeout(test.GetTimeout())),
			})
		}
	}
	return arguments
}

// TargetView renders the definition of a target in the form in which
// it would be declared in a BUILD file, as done by "bazel query
// --output=build". Only attributes whose values have been provided
// explicitly are rendered. Targets that are not declared by calling a
// function, such as source files, are rendered as comments.
//
// For rule targets, the names of the public attributes of the rule
// need to be provided, in the order in which they are declared by the
// rule.
func (sr *StarlarkRenderer) TargetView(targetLabel label.CanonicalLabel, definition model_core.Message[model_starlark_pb.Target_DefinitionView, object.LocalReference], publicAttrNames []string) Doc {
	name := targetLabel.GetTargetName().String()
	switch definition.Message.WhichKind() {
	case model_starlark_pb.Target_Definition_Alias_case:
		return starlarkTargetCall(
			starlarkCallee("alias", ""),
			name,
			[]starlarkTargetArgument{{
				name:  "actual",
				value: sr.renderSelectGroup(model_core.Nested(definition, definition.Message.GetAlias().GetActual())),
			}},
		)
	case model_starlark_pb.Target_Definition_LabelSetting_case:
		callee := "label_setting"
		if definition.Message.GetLabelSetting().GetFlag() {
			callee = "label_flag"
		}
		var arguments []starlarkTargetArgument
		if l := definition.Message.GetLabelSetting().GetBuildSettingDefault(); l != "" {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "build_setting_default",
				value: starlarkString(l),
			})
		}
		if l := definition.Message.GetLabelSetting().GetOnLeaveScope(); l != "" {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "on_leave_scope",
				value: starlarkString(l),
			})
		}
		if v := definition.Message.GetLabelSetting().GetScope(); !isDefaultBuildSettingScope(v) {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "scope",
				value: renderBuildSettingScope(v),
			})
		}
		return starlarkTargetCall(starlarkCallee(callee, ""), name, arguments)
	case model_starlark_pb.Target_Definition_PackageGroup_case:
		var arguments []starlarkTargetArgument
		if l := definition.Message.GetPackageGroup().GetIncludePackageGroups(); l.Len() > 0 {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "includes",
				value: starlarkStringList(l.ToSlice()),
			})
		}
		return starlarkTargetCall(starlarkCallee("package_group", ""), name, arguments)
	case model_starlark_pb.Target_Definition_PredeclaredOutputFileTarget_case:
		return Styled(RoleDim, "# "+targetLabel.String()+" (generated file)")
	case model_starlark_pb.Target_Definition_RuleTarget_case:
		ruleIdentifier := definition.Message.GetRuleTarget().GetRuleIdentifier()
		return starlarkTargetCall(
			starlarkCallee(starlarkIdentifierName(ruleIdentifier), ruleIdentifier),
			name,
			sr.renderRuleTargetArguments(model_core.Nested(definition, definition.Message.GetRuleTarget()), publicAttrNames),
		)
	case model_starlark_pb.Target_Definition_SourceFileTarget_case:
		return Styled(RoleDim, "# "+targetLabel.String()+" (source file)")
	case model_starlark_pb.Target_Definition_TestSuite_case:
		var arguments []starlarkTargetArgument
		if l := model_starlark.GetTestSuiteTags(definition.Message.GetTestSuite()); len(l) > 0 {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "tags",
				value: starlarkStringList(l),
			})
		}
		if l := definition.Message.GetTestSuite().GetTests(); !l.IsEmpty() {
			arguments = append(arguments, starlarkTargetArgument{
				name:  "tests",
				value: sr.renderTestSuiteTestViews(model_core.Nested(definition, l)),
			})
		}
		return starlarkTargetCall(starlarkCallee("test_suite", ""), name, arguments)
	default:
		return starlarkErrorf("Unknown target kind")
	}
}

// renderBuildSettingScope renders the value of the "scope" attribute
// of a build setting.
func renderBuildSettingScope(scope model_starlark_pb.BuildSettingScopeView) Doc {
	scopeStr, err := model_starlark.FormatBuildSettingScope(scope)
	if err != nil {
		return starlarkErrorf("%s", err)
	}
	return starlarkString(scopeStr)
}

// isDefaultBuildSettingScope returns true if the scope of a build
// setting is equal to the default value of the "scope" attribute, and
// can therefore be omitted.
func isDefaultBuildSettingScope(scope model_starlark_pb.BuildSettingScopeView) bool {
	return scope.WhichKind() == model_starlark_pb.BuildSettingScope_Target_case
}
