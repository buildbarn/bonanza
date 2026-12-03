package analysis_test

import (
	"context"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	"bonanza.build/pkg/model/evaluation"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/compile"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/resolve"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

// testMacroInstanceOptions contains the properties of the macro
// instance for which a macro expansion context is created by
// TestPackage.
type testMacroInstanceOptions struct {
	publicAttrValues  []*model_starlark_pb.RuleTarget_PublicAttrValueBuilder
	finalizer         model_starlark_pb.MacroInstance_Finalizer
	withoutVisibility bool
}

func TestPackage(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	bct := newBaseComputerTester(ctrl)

	// newImplementation compiles a .bzl file containing the
	// implementation function of a macro, and returns the encoded
	// function named "_impl".
	newImplementation := func(t *testing.T, source string) (model_core.Message[model_starlark_pb.FunctionView, model_core.CreatedObjectTree], model_core.Message[model_starlark_pb.CompiledProgramView, model_core.CreatedObjectTree]) {
		filename := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))
		bzlFileBuiltins, _ := model_starlark.GetBuiltins[model_core.CreatedObjectTree, model_core.CreatedObjectTree]()
		f, err := syntax.Parse(filename.String(), []byte(source), syntax.Options{})
		require.NoError(t, err)
		universe := eval.Universe()
		m, err := resolve.File(
			f,
			&resolve.BzlDialect,
			func(name string) bool { _, ok := bzlFileBuiltins[name]; return ok },
			func(name string) bool { _, ok := universe[name]; return ok },
		)
		require.NoError(t, err)
		thread := eval.NewThread(ctx, universe)
		module := eval.NewInMemoryModule(filename.String(), bzlFileBuiltins, nil)
		program := compile.File(f, m)
		require.NoError(t, eval.ExecFile(thread, program, module))

		capturer := createdObjectTreeCapturer{}
		encodingOptions := &model_starlark.ValueEncodingOptions[model_core.CreatedObjectTree, model_core.CreatedObjectTree]{
			CurrentFilename:          &filename,
			Context:                  ctx,
			ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
			ObjectCapturer:           capturer,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, object.SHA256V1ReferenceFormat)),
		}
		encodedFunctionBuilder, err := model_starlark.EncodeFunction(
			thread,
			module.Globals()["_impl"].(eval.Function),
			nil,
			encodingOptions,
		)
		require.NoError(t, err)
		encodedProgramBuilder, err := model_starlark.EncodeCompiledProgram(thread, program, module.Globals(), encodingOptions)
		require.NoError(t, err)
		return model_core.Unpatch(capturer, encodedFunctionBuilder).Decay(), model_core.Unpatch(capturer, model_core.BuildPatched(encodedProgramBuilder)).Decay()
	}
	configurableStringAttr := func(name string, defaultValue *model_starlark_pb.ValueBuilder, configurable bool) *model_starlark_pb.NamedAttrBuilder {
		return (&model_starlark_pb.NamedAttrBuilder{}).
			SetName(name).
			SetAttr((&model_starlark_pb.AttrBuilder{}).
				SetDefault(defaultValue.Build()).
				SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).
				SetConfigurable(configurable).Build())
	}
	stringAttr := func(name string, defaultValue *model_starlark_pb.ValueBuilder) *model_starlark_pb.NamedAttrBuilder {
		return configurableStringAttr(name, defaultValue, true)
	}
	// newVisibility constructs the package group that is expected
	// to be used as the visibility of a target.
	newVisibility := func(labels ...string) *model_starlark_pb.PackageGroupBuilder {
		resolvedLabels := make([]label.ResolvedLabel, 0, len(labels))
		for _, l := range labels {
			resolvedLabels = append(resolvedLabels, util.Must(label.NewResolvedLabel(l)))
		}
		packageGroup, err := model_starlark.NewPackageGroupFromVisibility[model_core.CreatedObjectTree](
			ctx,
			resolvedLabels,
			model_encoding.NewChainedDeterministicBinaryEncoder(nil),
			util.Must(chunking.NewParameters(16*1024, 8*(16*1024), object.SHA256V1ReferenceFormat)),
			NewMockPackageEnvironmentForTesting(ctrl),
		)
		require.NoError(t, err)
		return packageGroup.Message
	}

	// newMacroExpansionContextDefinition creates the context for
	// expanding a macro instance of macro
	// "@@rules+//:defs.bzl%my_macro".
	newMacroExpansionContextDefinitionWithOptions := func(options testMacroInstanceOptions) *model_starlark_pb.MacroExpansionContext_DefinitionBuilder {
		inheritableAttrs := (&model_starlark_pb.InheritableAttrsBuilder{}).
			SetTestonly(true)
		if !options.withoutVisibility {
			inheritableAttrs.SetVisibility(newVisibility("@@main+//bar:__pkg__", "@@main+//foo:__pkg__").Build())
		}
		return (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
			SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
				SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").
				SetInheritableAttrs(inheritableAttrs.Build()).
				SetPublicAttrValues(protorecord.BuildAll(options.publicAttrValues)).
				SetFinalizer(options.finalizer).Build())
	}
	newMacroExpansionContextDefinition := func(publicAttrValues ...*model_starlark_pb.ValueBuilder) *model_starlark_pb.MacroExpansionContext_DefinitionBuilder {
		var options testMacroInstanceOptions
		for _, v := range publicAttrValues {
			options.publicAttrValues = append(options.publicAttrValues, (&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
				SetValueParts(protorecord.BuildRepeatedMessage(valueSelectGroup(v).Build())))
		}
		return newMacroExpansionContextDefinitionWithOptions(options)
	}
	// expectMacroExpansionContext sets up the expectation for
	// obtaining the context for expanding macro instance "m"
	// declared at the top level of package "@@main+//foo".
	expectMacroExpansionContext := func(e *MockPackageEnvironmentForTesting, definition *model_starlark_pb.MacroExpansionContext_DefinitionBuilder) {
		e.EXPECT().GetMacroExpansionContextValue(
			eqKey((&model_analysis_pb.MacroExpansionContext_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString("m"))),
		).Return(testMessageBuilderView[model_analysis_pb.MacroExpansionContext_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree]((&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).
			SetDefinition(definition.Build()))))
	}
	// expectMacroGlobal sets up the expectations for loading the
	// definition of macro "@@rules+//:defs.bzl%my_macro", without
	// loading its implementation function.
	expectMacroGlobal := func(e *MockPackageEnvironmentForTesting, attrs []*model_starlark_pb.NamedAttrBuilder, implementation model_core.Message[model_starlark_pb.FunctionView, model_core.CreatedObjectTree]) {
		if !implementation.IsSet() {
			implementation = model_core.NewSimpleMessage[model_core.CreatedObjectTree](protorecord.ToView((&model_starlark_pb.FunctionBuilder{}).
				SetFilename("@@rules+//:defs.bzl").
				SetNamePath(protorecord.BuildRepeatedMessage((&model_starlark_pb.Function_NameBuilder{}).
					SetName("_impl").Build())).Build()))
		}
		e.EXPECT().GetBuiltinsModuleNamesValue(gomock.Any()).
			Return(testMessageBuilderView[model_analysis_pb.BuiltinsModuleNames_ValueView](model_core.NewSimpleMessage[model_core.CreatedObjectTree](&model_analysis_pb.BuiltinsModuleNames_ValueBuilder{}))).
			AnyTimes()
		macroValue := testMessageBuilderView[model_analysis_pb.CompiledBzlFileGlobal_ValueView](model_core.Nested(implementation, (&model_analysis_pb.CompiledBzlFileGlobal_ValueBuilder{}).
			SetGlobal((&model_starlark_pb.ValueBuilder{}).
				SetMacro((&model_starlark_pb.MacroBuilder{}).
					SetDefinition((&model_starlark_pb.Macro_DefinitionBuilder{}).
						SetAttrs(protorecord.BuildAll(attrs)).
						SetImplementation(protorecordtest.EmbedWithSameLinks(implementation.Message)).Build()).Build()).Build())))
		e.EXPECT().GetCompiledBzlFileGlobalValue(
			eqKey((&model_analysis_pb.CompiledBzlFileGlobal_KeyBuilder{}).SetIdentifier("@@rules+//:defs.bzl%my_macro")),
		).Return(macroValue)
	}
	// expectMacroDefinition sets up the expectations for loading
	// macro "@@rules+//:defs.bzl%my_macro" with a given
	// implementation function.
	expectMacroDefinition := func(e *MockPackageEnvironmentForTesting, source string, attrs []*model_starlark_pb.NamedAttrBuilder) {
		implementation, program := newImplementation(t, source)
		e.EXPECT().GetCompiledBzlFileValue(
			eqKey((&model_analysis_pb.CompiledBzlFile_KeyBuilder{}).SetLabel("@@rules+//:defs.bzl")),
		).Return(testMessageBuilderView[model_analysis_pb.CompiledBzlFile_ValueView](model_core.Nested(program, (&model_analysis_pb.CompiledBzlFile_ValueBuilder{}).
			SetCompiledProgram(protorecordtest.EmbedWithSameLinks(program.Message))))).AnyTimes()
		expectMacroGlobal(e, attrs, implementation)
	}
	// expectMacro sets up the expectations for expanding macro
	// instance "@@main+//foo:m", declared at the top level of the
	// package, with a given implementation function and attribute
	// values.
	expectMacro := func(e *MockPackageEnvironmentForTesting, source string, attrs []*model_starlark_pb.NamedAttrBuilder, publicAttrValues ...*model_starlark_pb.ValueBuilder) {
		expectMacroExpansionContext(e, newMacroExpansionContextDefinition(publicAttrValues...))
		expectMacroDefinition(e, source, attrs)
	}
	computeMacroInstance := func(e *MockPackageEnvironmentForTesting, macroInstanceNameSuffixes ...string) (model_analysis_pb.Package_ValueView, error) {
		value, err := bct.computer.ComputePackageValue(ctx, testBuilderView[model_analysis_pb.Package_KeyView]((&model_analysis_pb.Package_KeyBuilder{}).SetLabel("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString(macroInstanceNameSuffixes...))), e)
		if err != nil {
			return model_analysis_pb.Package_ValueView{}, err
		}
		topLevel, _ := model_core.SortAndSetReferences(model_core.BuildPatched(value))
		return topLevel.Message, nil
	}
	t.Run("Success", func(t *testing.T) {
		// The implementation function should receive the
		// macro instance's name and visibility, the values of
		// public attributes wrapped in select(), and the default
		// values of private attributes. Targets that are not
		// given an explicit visibility should only be visible
		// to the package containing the macro's definition.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility, actual, _private):
    if type(visibility) != "visibility":
        fail("visibility is not opaque")
    if type(actual) != "select":
        fail("actual is not a select()")
    native.alias(name = name, actual = actual, visibility = visibility)
    native.alias(name = name + "_private", actual = _private)
    native.test_suite(name = name + "_tests")
`,
			[]*model_starlark_pb.NamedAttrBuilder{
				stringAttr("_private", stringValue("//baz:private")),
				stringAttr("actual", nil),
			},
			stringValue("//qux:actual"),
		)

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		requireEqualBuilderView(t, (&model_analysis_pb.Package_ValueBuilder{}).
			SetTargets(protorecord.BuildRepeatedMessage((&model_analysis_pb.TargetListBuilder{}).
				SetLeaf((&model_starlark_pb.TargetBuilder{}).
					SetName("m").
					SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
						SetAlias((&model_starlark_pb.AliasBuilder{}).
							SetActual(valueSelectGroup(labelValue("@@main+//qux:actual")).Build()).
							SetVisibility(newVisibility("@@main+//bar:__pkg__", "@@main+//foo:__pkg__", "@@rules+//:__pkg__").Build()).Build()).Build()).Build()).Build(), (&model_analysis_pb.TargetListBuilder{}).
				SetLeaf((&model_starlark_pb.TargetBuilder{}).
					SetName("m_private").
					SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
						SetAlias((&model_starlark_pb.AliasBuilder{}).
							SetActual(valueSelectGroup(labelValue("@@main+//baz:private")).Build()).
							SetVisibility(newVisibility("@@rules+//:__pkg__").Build()).Build()).Build()).Build()).Build(), (&model_analysis_pb.TargetListBuilder{}).
				SetLeaf((&model_starlark_pb.TargetBuilder{}).
					SetName("m_tests").
					SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
						SetTestSuite((&model_starlark_pb.TestSuiteBuilder{}).
							SetSizes(protorecord.BuildRepeatedInt[model_starlark_pb.TestSize](model_starlark_pb.TestSize_SMALL, model_starlark_pb.TestSize_MEDIUM, model_starlark_pb.TestSize_LARGE, model_starlark_pb.TestSize_ENORMOUS)).
							SetVisibility(newVisibility("@@rules+//:__pkg__").Build()).Build()).Build()).Build()).Build())), value)
	})

	t.Run("NoneUsesDefault", func(t *testing.T) {
		// If no value was provided for an attribute, the
		// implementation function should receive the default
		// value, wrapped in a select(). If the default value is
		// None, None should be passed in without wrapping it.
		// The same holds for mandatory attributes for which None
		// was provided explicitly.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility, mandatory, with_default, without_default):
    if mandatory != None:
        fail("mandatory is not None")
    if type(with_default) != "select":
        fail("with_default is not a select()")
    if without_default != None:
        fail("without_default is not None")
    native.alias(name = name, actual = with_default)
`,
			[]*model_starlark_pb.NamedAttrBuilder{
				stringAttr("mandatory", nil),
				stringAttr("with_default", stringValue("//baz:default")),
				stringAttr("without_default", (&model_starlark_pb.ValueBuilder{}).
					SetNone((&wellknown.EmptyBuilder{}).Build())),
			},
			(&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build()),
			(&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build()),
			(&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build()),
		)

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		require.Equal(t, 1, value.GetTargets().Len())
		protorecordtest.RequireEqual(t, valueSelectGroup(labelValue("@@main+//baz:default")), value.GetTargets().At(0).GetLeaf().GetDefinition().GetAlias().GetActual())
	})

	t.Run("NonConfigurable", func(t *testing.T) {
		// Values of attributes that are not configurable
		// should be provided as is, so that they can be
		// inspected. This also applies to default values.
		nonConfigurableAttr := func(name string, defaultValue *model_starlark_pb.ValueBuilder) *model_starlark_pb.NamedAttrBuilder {
			return configurableStringAttr(name, defaultValue, false)
		}
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility, explicit, with_default):
    native.alias(name = name + "_" + explicit, actual = "//baz:actual")
    native.alias(name = name + "_" + with_default, actual = "//baz:actual")
`,
			[]*model_starlark_pb.NamedAttrBuilder{
				nonConfigurableAttr("explicit", nil),
				nonConfigurableAttr("with_default", stringValue("default")),
			},
			stringValue("explicit"),
			(&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build()),
		)

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		require.Equal(t, 2, value.GetTargets().Len())
		require.Equal(t, "m_default", value.GetTargets().At(0).GetLeaf().GetName())
		require.Equal(t, "m_explicit", value.GetTargets().At(1).GetLeaf().GetName())
	})

	t.Run("NonConfigurableWithSelect", func(t *testing.T) {
		// Values of attributes that are not configurable
		// cannot depend on select().
		unconditional := func(value *model_starlark_pb.ValueBuilder) *model_starlark_pb.Select_GroupBuilder {
			return (&model_starlark_pb.Select_GroupBuilder{}).
				SetNoMatchValue(value.Build())
		}
		for name, valueParts := range map[string][]*model_starlark_pb.Select_GroupBuilder{
			"Conditions": {(&model_starlark_pb.Select_GroupBuilder{}).
				SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
					SetConditionIdentifier("@@main+//:opt").
					SetValue(stringValue("opt").Build()).Build())).
				SetNoMatchValue(stringValue("default").Build())},
			"MultipleGroups": {
				unconditional(stringValue("a")),
				unconditional(stringValue("b")),
			},
			"NoMatchError": {(&model_starlark_pb.Select_GroupBuilder{}).
				SetNoMatchError("oops")},
		} {
			t.Run(name, func(t *testing.T) {
				e := NewMockPackageEnvironmentForTesting(ctrl)
				e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
				e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
				e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
				e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
				attr := configurableStringAttr("explicit", nil, false)
				expectMacroGlobal(e, []*model_starlark_pb.NamedAttrBuilder{attr}, model_core.Message[model_starlark_pb.FunctionView, model_core.CreatedObjectTree]{})
				definition := newMacroExpansionContextDefinitionWithOptions(testMacroInstanceOptions{
					publicAttrValues: []*model_starlark_pb.RuleTarget_PublicAttrValueBuilder{
						(&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).SetValueParts(protorecord.BuildAll(valueParts)),
					},
				})
				expectMacroExpansionContext(e, definition)

				_, err := computeMacroInstance(e, "m")
				require.EqualError(t, err, "macro instance \"m\": attr \"explicit\": value of attribute that is not configurable depends on select()")
			})
		}
	})

	t.Run("InvalidDeclarationName", func(t *testing.T) {
		// Targets declared by macros need to be prefixed by the
		// name of the macro instance.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility):
    native.alias(name = "other", actual = "//baz:actual")
`,
			nil,
		)

		_, err := computeMacroInstance(e, "m")
		require.ErrorContains(t, err, "name \"other\" is not equal to the name of macro instance \"m\", nor prefixed by it followed by \"_\", \"-\" or \".\"")
	})

	t.Run("ReturnValue", func(t *testing.T) {
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility):
    return 42
`,
			nil,
		)

		_, err := computeMacroInstance(e, "m")
		require.EqualError(t, err, "macro instance \"m\": implementation function of macro \"@@rules+//:defs.bzl%my_macro\" returned a value of type int, while macros may not return values")
	})

	t.Run("MissingVisibility", func(t *testing.T) {
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		definition := newMacroExpansionContextDefinitionWithOptions(testMacroInstanceOptions{withoutVisibility: true})
		expectMacroExpansionContext(e, definition)

		_, err := computeMacroInstance(e, "m")
		require.EqualError(t, err, "macro instance \"m\": does not have a visibility")
	})

	t.Run("ReferencedTargetNameSuffixes", func(t *testing.T) {
		// Targets in the namespace of the macro instance that
		// are referenced by the caller should be declared as
		// source files, unless the macro declares them.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		definition := newMacroExpansionContextDefinition()
		definition.SetReferencedTargetNameSuffixes(protorecord.BuildRepeatedString("_gen.h", "_src.c"))
		expectMacroExpansionContext(e, definition)
		expectMacroDefinition(e, `
def _impl(name, visibility):
    native.alias(name = name + "_gen.h", actual = "//baz:actual")
`, nil)

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		require.Equal(t, 2, value.GetTargets().Len())
		require.Equal(t, "m_gen.h", value.GetTargets().At(0).GetLeaf().GetName())
		require.True(t, value.GetTargets().At(0).GetLeaf().GetDefinition().GetAlias().IsSet())
		require.Equal(t, "m_src.c", value.GetTargets().At(1).GetLeaf().GetName())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.SourceFileTargetBuilder{}).
			SetVisibility((&model_starlark_pb.PackageGroupBuilder{}).
				SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).Build()).Build()), value.GetTargets().At(1).GetLeaf().GetDefinition().GetSourceFileTarget())
	})

	t.Run("InvalidReferencedTargetName", func(t *testing.T) {
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		definition := newMacroExpansionContextDefinition()
		definition.SetReferencedTargetNameSuffixes(protorecord.BuildRepeatedString("x"))
		expectMacroExpansionContext(e, definition)

		_, err := computeMacroInstance(e, "m")
		require.EqualError(t, err, "macro instance \"m\": invalid referenced target name suffix \"x\"")
	})

	t.Run("ForbiddenTargetName", func(t *testing.T) {
		// The caller of a macro may declare targets in the
		// namespace of the macro instance. The macro instance
		// may then not declare these targets, as lookups don't
		// expand the macro instance.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		definition := newMacroExpansionContextDefinition()
		definition.SetForbiddenTargetNameSuffixes(protorecord.BuildRepeatedString("", "_out"))
		expectMacroExpansionContext(e, definition)
		expectMacroDefinition(e, `
def _impl(name, visibility):
    native.alias(name = name + "_other", actual = "//baz:actual")
    native.alias(name = name + "_out", actual = "//baz:actual")
`, nil)

		_, err := computeMacroInstance(e, "m")
		require.EqualError(t, err, "macro instance \"m\": Traceback (most recent call last):\n\tFile \"@@rules+//:defs.bzl\", line 4, column 17, in _impl\nError in native.alias: target \"m_out\" is already declared outside of this macro instance")
	})

	t.Run("Finalizer", func(t *testing.T) {
		// Finalizers may observe all targets in the package,
		// except for the ones declared by finalizers. Targets
		// that don't exist should yield None.
		newAlias := func(name string) *model_analysis_pb.TargetListBuilder {
			return (&model_analysis_pb.TargetListBuilder{}).
				SetLeaf((&model_starlark_pb.TargetBuilder{}).
					SetName(name).
					SetDefinition((&model_starlark_pb.Target_DefinitionBuilder{}).
						SetAlias((&model_starlark_pb.AliasBuilder{}).
							SetActual((&model_starlark_pb.Select_GroupBuilder{}).
								SetNoMatchValue((&model_starlark_pb.ValueBuilder{}).
									SetLabel("@@main+//baz:actual").Build()).Build()).Build()).Build()).Build())
		}

		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		definition := newMacroExpansionContextDefinitionWithOptions(testMacroInstanceOptions{finalizer: model_starlark_pb.MacroInstance_FINALIZER})
		expectMacroExpansionContext(e, definition)
		expectMacroDefinition(e, `
def _impl(name, visibility):
    for n, r in native.existing_rules().items():
        native.alias(name = name + "_" + n, actual = r["actual"])
    if native.existing_rule("m_x") == None and native.existing_rule("other_y")["kind"] == "alias":
        native.alias(name = name + "_checked", actual = "//baz:actual")
`, nil)
		e.EXPECT().GetPackageTargetsValue(
			eqKey((&model_analysis_pb.PackageTargets_KeyBuilder{}).SetPackage("@@main+//foo").SetExcludeFinalizers(true)),
		).Return(newBuilderView[model_analysis_pb.PackageTargets_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.PackageTargets_ValueBuilder {
			return (&model_analysis_pb.PackageTargets_ValueBuilder{}).
				SetTargets(protorecord.BuildRepeatedMessage(newAlias("top").Build()))
		}))
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:m_x")),
		).Return(newBuilderView[model_analysis_pb.Target_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Target_ValueBuilder {
			return &model_analysis_pb.Target_ValueBuilder{}
		}))
		e.EXPECT().GetTargetValue(
			eqKey((&model_analysis_pb.Target_KeyBuilder{}).SetLabel("@@main+//foo:other_y")),
		).Return(newBuilderView[model_analysis_pb.Target_ValueView](func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.Target_ValueBuilder {
			return (&model_analysis_pb.Target_ValueBuilder{}).
				SetDefinition(protorecordtest.EmbedWithSameLinks(testBuilderView[model_analysis_pb.TargetListView](newAlias("other_y")).GetLeaf().GetDefinition()))
		}))

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		var targetNames []string
		for target := range value.GetTargets().Values() {
			targetNames = append(targetNames, target.GetLeaf().GetName())
		}
		require.Equal(t, []string{"m_checked", "m_top"}, targetNames)
	})

	t.Run("ExistingRulesOutsideFinalizer", func(t *testing.T) {
		// Like Bazel, non-finalizer macros may not observe
		// other targets in the package. This also applies to
		// macros called by finalizers.
		for _, finalizer := range []model_starlark_pb.MacroInstance_Finalizer{
			model_starlark_pb.MacroInstance_NOT_A_FINALIZER,
			model_starlark_pb.MacroInstance_CALLED_BY_FINALIZER,
		} {
			e := NewMockPackageEnvironmentForTesting(ctrl)
			e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
			e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
			e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
			e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
			definition := newMacroExpansionContextDefinitionWithOptions(testMacroInstanceOptions{finalizer: finalizer})
			expectMacroExpansionContext(e, definition)
			expectMacroDefinition(e, `
def _impl(name, visibility):
    native.existing_rules()
`, nil)

			_, err := computeMacroInstance(e, "m")
			require.EqualError(t, err, "macro instance \"m\": Traceback (most recent call last):\n\tFile \"@@rules+//:defs.bzl\", line 3, column 26, in _impl\nError in native.existing_rules: existing rules can only be obtained from within finalizers")
		}
	})

	t.Run("NestedMacroInstances", func(t *testing.T) {
		// Macro instances declared by the caller whose
		// namespace is contained within the namespace of the
		// macro instance should be treated as if the macro
		// instance declared them. The macro instance may
		// declare targets in their namespace, which they may
		// then not declare.
		for name, nestedMacroInstances := range map[string]func(*model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder{
			"Inline": func(*model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder {
				return []*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder{
					newMacroInstanceEntry("_lib"),
					newMacroInstanceEntry("_lib_x"),
				}
			},
			"InOtherObjects": func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) []*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder {
				return []*model_starlark_pb.MacroExpansionContext_Definition_MacroInstanceNodeBuilder{
					newMacroInstancesParent(patcher, "_lib"),
					newMacroInstancesParent(patcher, "_lib_x"),
				}
			},
		} {
			t.Run(name, func(t *testing.T) {
				e := NewMockPackageEnvironmentForTesting(ctrl)
				e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
				e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
				e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
				e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
				e.EXPECT().CaptureExistingObject(gomock.Any()).
					DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
						return reference
					}).
					AnyTimes()
				e.EXPECT().GetMacroExpansionContextValue(
					eqKey((&model_analysis_pb.MacroExpansionContext_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString("m"))),
				).Return(testMessageBuilderView[model_analysis_pb.MacroExpansionContext_ValueView](newMessage(func(patcher *model_core.ReferenceMessagePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.MacroExpansionContext_ValueBuilder {
					definition := newMacroExpansionContextDefinition()
					definition.SetNestedMacroInstances(protorecord.BuildAll(nestedMacroInstances(patcher)))
					return (&model_analysis_pb.MacroExpansionContext_ValueBuilder{}).
						SetDefinition(definition.Build())
				})))
				expectMacroDefinition(e, `
def _impl(name, visibility):
    native.alias(name = name + "_lib_y", actual = "//baz:actual")
`, nil)

				value, err := computeMacroInstance(e, "m")
				require.NoError(t, err)
				require.Equal(t, 1, value.GetTargets().Len())
				require.Equal(t, "m_lib_y", value.GetTargets().At(0).GetLeaf().GetName())
				require.Equal(t, 1, value.GetMacroExpansionContexts().Len())
				protorecordtest.RequireEqual(t, (&model_starlark_pb.MacroExpansionContextBuilder{}).
					SetNameSuffix("_lib").
					SetDefinition((&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
						SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
							SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").Build()).
						SetForbiddenTargetNameSuffixes(protorecord.BuildRepeatedString("_y")).
						SetNestedMacroInstances(protorecord.BuildRepeatedMessage(newMacroInstanceEntry("_x").Build())).Build()), value.GetMacroExpansionContexts().At(0).GetLeaf())
			})
		}
	})

	t.Run("ModuleAndRepoNames", func(t *testing.T) {
		// native.repo_name(), native.module_name() and
		// native.module_version() should be derived from the
		// canonical name of the repo containing the package.
		// It does not contain a version number unless multiple
		// versions of the module are permitted to coexist.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		expectMacro(
			e,
			`
def _impl(name, visibility):
    if native.repo_name() != "main+":
        fail("unexpected repo name %r" % native.repo_name())
    if native.module_name() != "main":
        fail("unexpected module name %r" % native.module_name())
    if native.module_version() != "":
        fail("unexpected module version %r" % native.module_version())
    native.alias(name = name, actual = "//baz:actual")
`,
			nil,
		)

		value, err := computeMacroInstance(e, "m")
		require.NoError(t, err)
		require.Equal(t, 1, value.GetTargets().Len())
	})

	t.Run("MissingDependency", func(t *testing.T) {
		// Missing dependencies should be propagated as is, and
		// not be wrapped.
		e := NewMockPackageEnvironmentForTesting(ctrl)
		e.EXPECT().GetAnalysisEncodersObject(gomock.Any()).Return(bct.newAnalysisEncoders(), true).AnyTimes()
		e.EXPECT().GetStarlarkValueEncodersObject(gomock.Any()).Return(bct.newStarlarkValueEncoders(), true).AnyTimes()
		e.EXPECT().GetFileCreationParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetFileAccessParametersObject(gomock.Any()).Return(nil, true).AnyTimes()
		e.EXPECT().GetMacroExpansionContextValue(
			eqKey((&model_analysis_pb.MacroExpansionContext_KeyBuilder{}).SetPackage("@@main+//foo").SetMacroInstanceName(protorecord.BuildRepeatedString("m"))),
		).Return(model_core.Message[model_analysis_pb.MacroExpansionContext_ValueView, model_core.CreatedObjectTree]{})

		_, err := computeMacroInstance(e, "m")
		require.Equal(t, evaluation.ErrMissingDependency, err)
	})
}

// createdObjectTreeCapturer is an ObjectCapturer that keeps created
// objects in memory, allowing them to be referenced by messages that
// use CreatedObjectTree as their reference type.
type createdObjectTreeCapturer struct{}

func (createdObjectTreeCapturer) CaptureCreatedObject(ctx context.Context, createdObject model_core.CreatedObject[model_core.CreatedObjectTree]) (model_core.CreatedObjectTree, error) {
	return model_core.CreatedObjectTree(createdObject), nil
}

func (createdObjectTreeCapturer) CaptureExistingObject(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
	return reference
}

func (createdObjectTreeCapturer) ReferenceObject(entry model_core.MetadataEntry[model_core.CreatedObjectTree]) model_core.CreatedObjectTree {
	return entry.Metadata
}
