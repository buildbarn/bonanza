package analysis_test

import (
	"errors"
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

// newRuleTargetDeclaration creates an entry in the list of targets
// and macro instances of a package that corresponds to a rule target.
func newRuleTargetDeclaration(name, ruleIdentifier string) *model_analysis_pb.TargetListBuilder {
	return (&model_analysis_pb.TargetListBuilder{}).
		SetLeaf((&model_starlark_pb.TargetBuilder{}).
			SetName(name).
			SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
				SetRuleTarget((&model_starlark_pb.RuleTargetBuilder{}).
					SetRuleIdentifier(ruleIdentifier).Build()).Build()).Build())
}

// newSourceFileTargetDeclaration creates an entry in the list of
// targets and macro instances of a package that corresponds to a
// source file target.
func newSourceFileTargetDeclaration(name string) *model_analysis_pb.TargetListBuilder {
	return (&model_analysis_pb.TargetListBuilder{}).
		SetLeaf((&model_starlark_pb.TargetBuilder{}).
			SetName(name).
			SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
				SetSourceFileTarget((&model_starlark_pb.SourceFileTargetBuilder{}).Build()).Build()).Build())
}

// newMacroExpansionContextDeclaration creates an entry in the list of
// macro expansion contexts of a package or macro instance. For macro
// instances declared by other macro instances, the name suffix is
// relative to the name of the declaring macro instance.
func newMacroExpansionContextDeclaration(nameSuffix string) *model_starlark_pb.MacroExpansionContextListBuilder {
	return newMacroExpansionContextDeclarationWithDefinition(nameSuffix, newTestMacroExpansionContextDefinition(model_starlark_pb.MacroInstance_NOT_A_FINALIZER))
}

// newMacroExpansionContextDeclarationWithDefinition is identical to
// newMacroExpansionContextDeclaration(), except that the definition of
// the macro expansion context is provided.
func newMacroExpansionContextDeclarationWithDefinition(nameSuffix string, definition *model_starlark_pb.MacroExpansionContext_DefinitionBuilder) *model_starlark_pb.MacroExpansionContextListBuilder {
	return (&model_starlark_pb.MacroExpansionContextListBuilder{}).
		SetLeaf((&model_starlark_pb.MacroExpansionContextBuilder{}).
			SetNameSuffix(nameSuffix).
			SetDefinition(definition.Build()).Build())
}

// newTestMacroExpansionContextDefinition creates the definition of a
// macro expansion context, as used by
// newMacroExpansionContextDeclaration().
func newTestMacroExpansionContextDefinition(finalizer model_starlark_pb.MacroInstance_Finalizer) *model_starlark_pb.MacroExpansionContext_DefinitionBuilder {
	return (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
		SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
			SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").
			SetFinalizer(finalizer).Build())
}

// declarations is a helper type for constructing the targets and macro
// expansion contexts in Package values.
type declarations struct {
	targets                []*model_analysis_pb.TargetListBuilder
	macroExpansionContexts []*model_starlark_pb.MacroExpansionContextListBuilder
}

func newDeclarations(targets ...*model_analysis_pb.TargetListBuilder) declarations {
	return declarations{targets: targets}
}

func (d declarations) withMacroExpansionContexts(nameSuffixes ...string) declarations {
	for _, nameSuffix := range nameSuffixes {
		d.macroExpansionContexts = append(d.macroExpansionContexts, newMacroExpansionContextDeclaration(nameSuffix))
	}
	return d
}

func TestTarget(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	expectPackage := func(e *MockTargetEnvironmentForTesting, d declarations) {
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo")),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, d.targets, (*model_analysis_pb.Package_ValueBuilder).SetTargets), d.macroExpansionContexts, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts))))
	}
	expectMacroInstance := func(e *MockTargetEnvironmentForTesting, macroInstanceNameSuffixes []string, d declarations) {
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceNameSuffixes...))),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](setTestMessages(setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, d.targets, (*model_analysis_pb.Package_ValueBuilder).SetTargets), d.macroExpansionContexts, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts))))
	}
	// getRuleIdentifier returns the identifier of the rule of a
	// target. Targets that don't exist are reported as an error.
	getRuleIdentifier := func(t *testing.T, label string, e *MockTargetEnvironmentForTesting) (string, error) {
		value, err := bct.computer.ComputeTargetValue(ctx, testBuilderView[model_analysis_pb.Target_KeyView]((&model_analysis_pb.Target_KeyBuilder{}).SetLabel(label)), e)
		if err != nil {
			return "", err
		}
		definition := testBuilderView[model_analysis_pb.Target_ValueView](value.Message).GetDefinition()
		if !definition.IsSet() {
			return "", errors.New("target does not exist")
		}
		ruleTarget := definition.GetRuleTarget()
		require.True(t, ruleTarget.IsSet())
		return ruleTarget.GetRuleIdentifier(), nil
	}

	t.Run("TopLevel", func(t *testing.T) {
		// Targets declared at the top level of a package should
		// be returned without expanding any macro instances,
		// even if they are part of the namespace of a macro
		// instance.
		for _, name := range []string{"bar", "bar_baz", "barbaz"} {
			e := NewMockTargetEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			expectPackage(e, newDeclarations(
				newRuleTargetDeclaration(name, "@@rules+//:defs.bzl%top_level"),
			).withMacroExpansionContexts("bar"))

			ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:"+name, e)
			require.NoError(t, err, name)
			require.Equal(t, "@@rules+//:defs.bzl%top_level", ruleIdentifier, name)
		}
	})

	t.Run("DeclaredByMacro", func(t *testing.T) {
		// Targets whose name is equal to the name of a macro
		// instance, or prefixed by it followed by a separator,
		// should be looked up in the declarations of the macro
		// instance if not declared at the top level.
		for _, name := range []string{"bar", "bar_baz", "bar-baz", "bar.baz"} {
			e := NewMockTargetEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			expectPackage(e, newDeclarations().withMacroExpansionContexts("bar"))
			expectMacroInstance(e, []string{"bar"}, newDeclarations(
				newRuleTargetDeclaration(name, "@@rules+//:defs.bzl%in_macro"),
			))

			ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:"+name, e)
			require.NoError(t, err, name)
			require.Equal(t, "@@rules+//:defs.bzl%in_macro", ruleIdentifier, name)
		}
	})

	t.Run("MacroInstanceNameNotATargetName", func(t *testing.T) {
		// Names of macro instances don't need to be valid
		// target names.
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("bar/"))
		expectMacroInstance(e, []string{"bar/"}, newDeclarations(
			newRuleTargetDeclaration("bar/_baz", "@@rules+//:defs.bzl%in_macro"),
		))

		ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:bar/_baz", e)
		require.NoError(t, err)
		require.Equal(t, "@@rules+//:defs.bzl%in_macro", ruleIdentifier)
	})

	t.Run("MacroInstancesInOtherObjects", func(t *testing.T) {
		// Lists of macro instances that are too large to store
		// in a single object are stored as B-trees. As "_"
		// sorts before "0", the macro instance preceding
		// "bar_x" is stored in the first object.
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo")),
		).Return(testMessageBuilderView[model_analysis_pb.Package_ValueView](newMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Package_ValueBuilder {
			return setTestMessages(&model_analysis_pb.Package_ValueBuilder{}, []*model_starlark_pb.MacroExpansionContextListBuilder{
				newMacroExpansionContextsParent(patcher, "a", "bar"),
				newMacroExpansionContextsParent(patcher, "bar0", "qux"),
			}, (*model_analysis_pb.Package_ValueBuilder).SetMacroExpansionContexts)
		})))
		expectMacroInstance(e, []string{"bar"}, newDeclarations(
			newRuleTargetDeclaration("bar_x", "@@rules+//:defs.bzl%in_macro"),
		))

		ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:bar_x", e)
		require.NoError(t, err)
		require.Equal(t, "@@rules+//:defs.bzl%in_macro", ruleIdentifier)
	})

	t.Run("PrecedingMacroInstance", func(t *testing.T) {
		// Macro instances are sorted in such a way that the
		// namespace of a macro instance is a contiguous range
		// of names. As the namespaces of macro instances in a
		// list are disjoint, only the macro instance preceding
		// the target's name may own it.
		for targetName, owner := range map[string]string{
			"a":    "a",
			"a_b":  "a",
			"a-b":  "a",
			"a0_x": "a0",
			"a1x":  "a1x",
		} {
			e := NewMockTargetEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			expectPackage(e, newDeclarations().withMacroExpansionContexts("a", "a0", "a1x", "b"))
			expectMacroInstance(e, []string{owner}, newDeclarations(
				newRuleTargetDeclaration(targetName, "@@rules+//:defs.bzl%in_"+owner),
			))

			ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:"+targetName, e)
			require.NoError(t, err, targetName)
			require.Equal(t, "@@rules+//:defs.bzl%in_"+owner, ruleIdentifier, targetName)
		}

		// Names whose preceding macro instance does not own
		// them don't belong to any macro instance.
		for _, targetName := range []string{"0", "a1", "a1y", "c"} {
			e := NewMockTargetEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			expectPackage(e, newDeclarations().withMacroExpansionContexts("a", "a0", "a1x", "b"))

			_, err := getRuleIdentifier(t, "@@main+//foo:"+targetName, e)
			require.EqualError(t, err, "target does not exist", targetName)
		}
	})

	t.Run("NestedMacros", func(t *testing.T) {
		// Macro instances may declare other macro instances.
		// These should only be expanded if their namespace
		// contains the target's name.
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("a"))
		expectMacroInstance(e, []string{"a"}, newDeclarations().withMacroExpansionContexts("_b", "_c"))
		expectMacroInstance(e, []string{"a", "_b"}, newDeclarations(
			newRuleTargetDeclaration("a_b_c", "@@rules+//:defs.bzl%nested"),
		))

		ruleIdentifier, err := getRuleIdentifier(t, "@@main+//foo:a_b_c", e)
		require.NoError(t, err)
		require.Equal(t, "@@rules+//:defs.bzl%nested", ruleIdentifier)
	})

	t.Run("NestedMacroWithSameName", func(t *testing.T) {
		// Macro instances cannot declare macro instances with
		// the same name. Even if they did, lookups should
		// terminate, as every macro instance that is expanded
		// causes the macro instance name to become longer.
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("a"))
		expectMacroInstance(e, []string{"a"}, newDeclarations().withMacroExpansionContexts(""))
		expectMacroInstance(e, []string{"a", ""}, newDeclarations())

		_, err := getRuleIdentifier(t, "@@main+//foo:a", e)
		require.EqualError(t, err, "target does not exist")
	})

	t.Run("MissingDependencies", func(t *testing.T) {
		// Lookups should stop as soon as a macro instance
		// owning the name cannot be expanded.
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("a"))
		e.EXPECT().GetPackageValue(
			eqKey((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString("a"))),
		).Return(model_core.Message[model_analysis_pb.Package_ValueView, model_core.CreatedObjectTree]{})

		_, err := getRuleIdentifier(t, "@@main+//foo:a_b_c", e)
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})

	t.Run("DoesNotExist", func(t *testing.T) {
		e := NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("bar"))
		expectMacroInstance(e, []string{"bar"}, newDeclarations(
			newRuleTargetDeclaration("bar_other", "@@rules+//:defs.bzl%in_macro"),
		))

		// Targets that don't exist should yield a value
		// without a definition, as opposed to an error.
		value, err := bct.computer.ComputeTargetValue(ctx, testBuilderView[model_analysis_pb.Target_KeyView]((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:bar_out")), e)
		require.NoError(t, err)
		requireEqualBuilders(t, &model_analysis_pb.Target_ValueBuilder{}, value.Message)

		// Macro instances themselves are not targets.
		e = NewMockTargetEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		expectPackage(e, newDeclarations().withMacroExpansionContexts("bar"))
		expectMacroInstance(e, []string{"bar"}, newDeclarations().withMacroExpansionContexts("_nested"))
		expectMacroInstance(e, []string{"bar", "_nested"}, newDeclarations())

		_, err = getRuleIdentifier(t, "@@main+//foo:bar_nested", e)
		require.EqualError(t, err, "target does not exist")
	})
}

// newMacroExpansionContextsParent creates a parent node in a list of
// macro expansion contexts, whose children are stored in a separate
// object.
func newMacroExpansionContextsParent(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree], nameSuffixes ...string) *model_starlark_pb.MacroExpansionContextListBuilder {
	children := make([]*model_starlark_pb.MacroExpansionContextListBuilder, 0, len(nameSuffixes))
	for _, nameSuffix := range nameSuffixes {
		children = append(children, newMacroExpansionContextDeclaration(nameSuffix))
	}
	return (&model_starlark_pb.MacroExpansionContextListBuilder{}).
		SetParent((&model_starlark_pb.MacroExpansionContextList_ParentBuilder{}).
			SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
				return (&list_pb.ListBuilder[model_starlark_pb.MacroExpansionContextListView]{}).SetElements(protorecord.BuildAll[model_starlark_pb.MacroExpansionContextListView](children))
			})).Build()).
			SetSummary((&model_starlark_pb.MacroExpansionContextListSummaryBuilder{}).SetFirstNameSuffix(nameSuffixes[0]).Build()).Build())
}

// newMacroInstanceEntry creates an entry in a list of macro instances
// of macro "@@rules+//:defs.bzl%my_macro", as stored in macro
// expansion contexts.
func newMacroInstanceEntry(nameSuffix string) *model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder {
	return (&model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder{}).
		SetLeaf((&model_starlark_pb.MacroInstanceBuilder{}).
			SetNameSuffix(nameSuffix).
			SetDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
				SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").Build()).Build())
}

// newMacroInstancesParent creates a parent node in a list of macro
// instances, whose children are stored in a separate object.
func newMacroInstancesParent(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree], nameSuffixes ...string) *model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder {
	children := make([]*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder, 0, len(nameSuffixes))
	for _, nameSuffix := range nameSuffixes {
		children = append(children, newMacroInstanceEntry(nameSuffix))
	}
	return (&model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder{}).
		SetParent((&model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNode_ParentBuilder{}).
			SetReference(attachObject(patcher, newObject(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder {
				return (&list_pb.ListBuilder[model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeView]{}).SetElements(protorecord.BuildAll[model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeView](children))
			})).Build()).Build())
}
