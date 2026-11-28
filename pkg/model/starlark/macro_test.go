package starlark_test

import (
	"fmt"
	"maps"
	"math/big"
	"slices"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_starlark "bonanza.build/pkg/model/starlark"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"go.uber.org/mock/gomock"
)

func getMacroExpansionContextProto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](t *testing.T, registrar *model_starlark.TargetRegistrar[TReference, TMetadata], name string) model_starlark_pb.MacroExpansionContextView {
	t.Helper()
	context, err := toTopLevelView[model_starlark_pb.MacroExpansionContextView](registrar.GetAndRemoveMacroExpansionContext(name), nil)
	require.NoError(t, err)
	return context.Message
}

func TestMacro(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	inlinedTreeOptions := inlinedtree.Options{
		ReferenceFormat:  referenceFormat,
		MaximumSizeBytes: 32 * 1024,
	}
	bzlFileBuiltins, _ := model_starlark.GetBuiltins[object.LocalReference, model_core.CreatedObjectTree]()
	nativeAlias := util.Must(bzlFileBuiltins["native"].(eval.HasAttrs).Attr(newTestThread(t), "alias"))
	nativeExportsFiles := util.Must(bzlFileBuiltins["native"].(eval.HasAttrs).Attr(newTestThread(t), "exports_files"))
	identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@rules+//:defs.bzl%my_macro"))
	defaultInheritableAttrs := model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.InheritableAttrsView]((&model_starlark_pb.InheritableAttrsBuilder{}).
		SetDeprecation("Don't use this").
		SetTestonly(true)))

	// newThread creates a Starlark thread for declaring targets in
	// package @@main+//foo.
	newThread := func(t *testing.T, targetRegistrar *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree], objectManager *MockObjectManagerForTesting) *eval.Thread {
		t.Cleanup(targetRegistrar.Discard)
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)
		thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
		thread.SetLocal(model_starlark.LabelResolverKey, NewMockLabelResolver(ctrl))
		thread.SetLocal(model_starlark.ValueEncodingOptionsKey, &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
			Context:                  ctx,
			ObjectEncoder:            encoder,
			ObjectReferenceFormat:    referenceFormat,
			ObjectCapturer:           objectManager,
			ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
		})
		thread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{
			Readers: &model_starlark.ValueReaders[object.LocalReference]{},
		})
		return thread
	}
	newTopLevel := func(t *testing.T) (*eval.Thread, *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree]) {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		targetRegistrar := model_starlark.NewTargetRegistrar(ctx, encoder, inlinedTreeOptions, objectManager, defaultInheritableAttrs)
		return newThread(t, targetRegistrar, objectManager), targetRegistrar
	}
	// newExpansion creates a Starlark thread for expanding macro
	// instance "m", whose macro is declared in package
	// @@rules+//macros.
	newExpansion := func(t *testing.T, definition *model_starlark_pb.MacroExpansionContext_DefinitionBuilder) (*eval.Thread, *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree]) {
		objectManager := NewMockObjectManagerForTesting(ctrl)
		targetRegistrar := model_starlark.NewMacroTargetRegistrar(ctx, encoder, inlinedTreeOptions, objectManager, "m", util.Must(label.NewCanonicalPackage("@@rules+//macros")), model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.MacroExpansionContext_DefinitionView](definition)))
		return newThread(t, targetRegistrar, objectManager), targetRegistrar
	}
	newMacro := func(attrs map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree], finalizer bool) eval.Value {
		return model_starlark.NewMacro(
			&identifier,
			model_starlark.NewStarlarkMacroDefinition(
				attrs,
				nil,
				finalizer,
			),
		)
	}
	exampleMacro := newMacro(map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
		util.Must(label.NewStarlarkIdentifier("_private")): model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
			model_starlark.NewStringAttrType[object.LocalReference, model_core.CreatedObjectTree](nil),
			eval.String("default"),
			/* configurable = */ true,
		),
		util.Must(label.NewStarlarkIdentifier("count")): model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
			model_starlark.NewIntAttrType[object.LocalReference, model_core.CreatedObjectTree](nil),
			nil,
			/* configurable = */ true,
		),
		util.Must(label.NewStarlarkIdentifier("srcs")): model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
			model_starlark.NewLabelListAttrType( /* allowEmpty = */ true, model_starlark.LabelOptions[object.LocalReference, model_core.CreatedObjectTree]{
				AllowFiles: &model_starlark.AllowFiles{},
				Providers:  [][]string{{}},
			}),
			eval.NewList(nil),
			/* configurable = */ true,
		),
	}, false)
	exampleFinalizer := newMacro(nil, true)
	call := func(thread *eval.Thread, callee eval.Value, args []eval.Value, kwargs ...eval.NamedArg) error {
		_, err := eval.Call(thread, callee, eval.Args{Positional: args, Named: kwargs})
		return err
	}
	kwarg := func(name string, value eval.Value) eval.NamedArg {
		return eval.NamedArg{Name: name, Value: value}
	}
	stringList := func(values ...string) eval.Value {
		l := make([]eval.Value, 0, len(values))
		for _, v := range values {
			l = append(l, eval.String(v))
		}
		return eval.NewList(l)
	}
	noMatchGroup := func(v *model_starlark_pb.ValueBuilder) *model_starlark_pb.Select_GroupBuilder {
		return (&model_starlark_pb.Select_GroupBuilder{}).
			SetNoMatchValue(v.Build())
	}
	labelList := func(labels ...string) *model_starlark_pb.ValueBuilder {
		elements := make([]*model_starlark_pb.List_ElementBuilder, 0, len(labels))
		for _, l := range labels {
			elements = append(elements, (&model_starlark_pb.List_ElementBuilder{}).
				SetLeaf((&model_starlark_pb.ValueBuilder{}).
					SetLabel(l).Build()))
		}
		return (&model_starlark_pb.ValueBuilder{}).
			SetList((&model_starlark_pb.ListBuilder{}).
				SetElements(protorecord.BuildAll(elements)).Build())
	}

	// newPackageGroup constructs the package group that is expected
	// to be used as the visibility of a target or macro instance.
	newPackageGroup := func(labels ...string) *model_starlark_pb.PackageGroupBuilder {
		resolvedLabels := make([]label.ResolvedLabel, 0, len(labels))
		for _, l := range labels {
			resolvedLabels = append(resolvedLabels, util.Must(label.NewResolvedLabel(l)))
		}
		packageGroup, err := model_starlark.NewPackageGroupFromVisibility[model_core.CreatedObjectTree](ctx, resolvedLabels, encoder, inlinedTreeOptions, NewMockObjectManagerForTesting(ctrl))
		require.NoError(t, err)
		return packageGroup.Message
	}
	// newWithinMacro creates a Starlark thread for expanding macro
	// instance "m", which is visible to packages @@main+//bar and
	// @@main+//foo.
	newWithinMacro := func(t *testing.T) (*eval.Thread, *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree]) {
		return newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
			SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
				SetInheritableAttrs((&model_starlark_pb.InheritableAttrsBuilder{}).
					SetDeprecation("Don't use this").
					SetTestonly(true).
					SetVisibility(newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__").Build()).Build()).Build()))
	}
	finalize := func(thread *eval.Thread, targetRegistrar *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree]) error {
		return targetRegistrar.Finalize(
			thread.Local(model_starlark.CanonicalPackageKey).(label.CanonicalPackage),
			thread.Local(model_starlark.ValueEncodingOptionsKey).(*model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]),
		)
	}
	// getMacroInstance finalizes the TargetRegistrar, and returns
	// the arguments of a macro instance from its macro expansion
	// context.
	getMacroInstance := func(t *testing.T, thread *eval.Thread, targetRegistrar *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree], name string) model_starlark_pb.MacroInstanceView {
		require.NoError(t, finalize(thread, targetRegistrar))
		macroExpansionContext := getMacroExpansionContextProto(t, targetRegistrar, name)
		return model_core.MustBuildView[model_starlark_pb.MacroInstanceView]((&model_starlark_pb.MacroInstanceBuilder{}).
			SetNameSuffix(macroExpansionContext.GetNameSuffix()).
			SetDefinition(protorecord.EmbedVerbatim(macroExpansionContext.GetDefinition().GetRootMacroInstanceDefinition())))
	}

	t.Run("TopLevel", func(t *testing.T) {
		// Calling a macro should not invoke its implementation
		// function. Instead, the arguments should be recorded.
		// The visibility should include the package from which
		// the macro was called. Labels referring to files in the
		// current package should be registered as source files.
		thread, targetRegistrar := newTopLevel(t)
		require.NoError(t, call(thread, exampleMacro, nil,
			kwarg("name", eval.String("m")),
			kwarg("count", eval.MakeInt(3)),
			kwarg("srcs", stringList(":a.txt", "//other:b.txt")),
			kwarg("visibility", stringList("//bar:__pkg__")),
		))
		require.Equal(t, []string{"a.txt"}, targetRegistrar.GetTargetNames())

		protorecordtest.RequireEqual(t, (&model_starlark_pb.MacroInstanceBuilder{}).
			SetNameSuffix("m").
			SetDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
				SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					AddValueParts(noMatchGroup((&model_starlark_pb.ValueBuilder{}).
						SetInt(model_starlark.EncodeInt(big.NewInt(3)))).Build()).Build()).
				AddPublicAttrValues((&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
					AddValueParts(noMatchGroup(labelList("@@main+//foo:a.txt", "@@main+//other:b.txt")).Build()).Build()).
				SetInheritableAttrs((&model_starlark_pb.InheritableAttrsBuilder{}).
					SetDeprecation("Don't use this").
					SetTestonly(true).
					SetVisibility(newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__").Build()).Build()).Build()), getMacroInstance(t, thread, targetRegistrar, "m"))
	})

	t.Run("TopLevelFinalizer", func(t *testing.T) {
		// Finalizers may be instantiated at the top level of a
		// package. Whether a macro instance is a finalizer
		// should be recorded, so that it can be omitted from
		// the targets that finalizers observe.
		thread, targetRegistrar := newTopLevel(t)
		require.NoError(t, call(thread, exampleFinalizer, nil, kwarg("name", eval.String("f"))))
		require.Equal(t, model_starlark_pb.MacroInstance_FINALIZER, getMacroInstance(t, thread, targetRegistrar, "f").GetDefinition().GetFinalizer())
	})

	t.Run("TopLevelVisibility", func(t *testing.T) {
		// At the top level, the visibility of macro instances
		// is provided as a list of labels. Macro instances are
		// always visible to the package itself.
		for name, testCase := range map[string]struct {
			visibility         eval.Value
			expectedVisibility *model_starlark_pb.PackageGroupBuilder
		}{
			"Default":  {eval.None, newPackageGroup("@@main+//foo:__pkg__")},
			"Private":  {stringList("//visibility:private"), newPackageGroup("@@main+//foo:__pkg__")},
			"Public":   {stringList("//visibility:public"), newPackageGroup("@@main+//visibility:public")},
			"Explicit": {stringList("//bar:__pkg__"), newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__")},
		} {
			t.Run(name, func(t *testing.T) {
				thread, targetRegistrar := newTopLevel(t)
				require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m")), kwarg("count", eval.MakeInt(1)), kwarg("visibility", testCase.visibility)))
				protorecordtest.RequireEqual(t, testCase.expectedVisibility, getMacroInstance(t, thread, targetRegistrar, "m").GetDefinition().GetInheritableAttrs().GetVisibility())
			})
		}

		t.Run("DefaultVisibility", func(t *testing.T) {
			// If no visibility is provided, macro instances
			// should inherit the package's default
			// visibility, just like rule targets.
			for name, testCase := range map[string]struct {
				defaultVisibility  *model_starlark_pb.PackageGroupBuilder
				visibility         eval.Value
				expectedVisibility *model_starlark_pb.PackageGroupBuilder
			}{
				"Explicit":         {newPackageGroup("@@main+//bar:__pkg__"), eval.None, newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__")},
				"Public":           {newPackageGroup("@@main+//visibility:public"), eval.None, newPackageGroup("@@main+//visibility:public")},
				"Private":          {newPackageGroup("@@main+//visibility:private"), eval.None, newPackageGroup("@@main+//foo:__pkg__")},
				"OverriddenByCall": {newPackageGroup("@@main+//bar:__pkg__"), stringList("//qux:__pkg__"), newPackageGroup("@@main+//foo:__pkg__", "@@main+//qux:__pkg__")},
			} {
				t.Run(name, func(t *testing.T) {
					objectManager := NewMockObjectManagerForTesting(ctrl)
					targetRegistrar := model_starlark.NewTargetRegistrar(ctx, encoder, inlinedTreeOptions, objectManager, model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.InheritableAttrsView]((&model_starlark_pb.InheritableAttrsBuilder{}).
						SetVisibility(testCase.defaultVisibility.Build()))))
					thread := newThread(t, targetRegistrar, objectManager)
					require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m")), kwarg("count", eval.MakeInt(1)), kwarg("visibility", testCase.visibility)))
					protorecordtest.RequireEqual(t, testCase.expectedVisibility, getMacroInstance(t, thread, targetRegistrar, "m").GetDefinition().GetInheritableAttrs().GetVisibility())
				})
			}
		})

		t.Run("OpaqueValue", func(t *testing.T) {
			// The opaque value is only available within
			// macros.
			thread, _ := newTopLevel(t)
			require.ErrorContains(t, call(thread, nativeAlias, nil, kwarg("name", eval.String("a")), kwarg("actual", eval.String("//bar:baz")), kwarg("visibility", model_starlark.MacroVisibility{})), "got visibility, want list")
		})
	})

	t.Run("OmittedOptionalAttr", func(t *testing.T) {
		// Omitted attributes should be stored as None, so that
		// the implementation function receives the default.
		thread, targetRegistrar := newTopLevel(t)
		require.NoError(t, call(thread, exampleMacro, nil,
			kwarg("name", eval.String("m")),
			kwarg("count", eval.MakeInt(3)),
		))
		macroInstance := getMacroInstance(t, thread, targetRegistrar, "m")
		require.Equal(t, 2, macroInstance.GetDefinition().GetPublicAttrValues().Len())
		protorecordtest.RequireEqual(t, (&model_starlark_pb.RuleTarget_PublicAttrValueBuilder{}).
			AddValueParts(noMatchGroup((&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build())).Build()), macroInstance.GetDefinition().GetPublicAttrValues().At(1))
	})

	t.Run("NameNotATargetName", func(t *testing.T) {
		// Names of macro instances are only used as a prefix of
		// the names of targets declared by them. They therefore
		// don't need to be valid target names.
		thread, targetRegistrar := newTopLevel(t)
		require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m/")), kwarg("count", eval.MakeInt(1))))
		require.Equal(t, "m/", getMacroInstance(t, thread, targetRegistrar, "m/").GetNameSuffix())
	})

	t.Run("InvalidCalls", func(t *testing.T) {
		for name, testCase := range map[string]struct {
			macro         eval.Value
			args          []eval.Value
			kwargs        []eval.NamedArg
			expectedError string
		}{
			"PositionalArguments": {
				macro:         exampleMacro,
				args:          []eval.Value{eval.String("m")},
				expectedError: "got 1 positional arguments, want 0",
			},
			"EmptyName": {
				macro:         exampleMacro,
				kwargs:        []eval.NamedArg{kwarg("name", eval.String("")), kwarg("count", eval.MakeInt(1))},
				expectedError: "macro instance name cannot be empty",
			},
			"MissingMandatoryAttr": {
				macro:         exampleMacro,
				kwargs:        []eval.NamedArg{kwarg("name", eval.String("m"))},
				expectedError: "missing required argument 'count'",
			},
			"PrivateAttr": {
				macro:         exampleMacro,
				kwargs:        []eval.NamedArg{kwarg("name", eval.String("m")), kwarg("count", eval.MakeInt(1)), kwarg("_private", eval.String("x"))},
				expectedError: "unexpected keyword argument '_private'",
			},
			"InvalidAttrValue": {
				macro:         exampleMacro,
				kwargs:        []eval.NamedArg{kwarg("name", eval.String("m")), kwarg("count", eval.String("three"))},
				expectedError: "invalid argument \"count\"",
			},
			"ReservedAttrName": {
				macro: newMacro(map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
					util.Must(label.NewStarlarkIdentifier("visibility")): model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
						model_starlark.NewStringListAttrType[object.LocalReference, model_core.CreatedObjectTree]( /* allowEmpty = */ true),
						eval.NewList(nil),
						/* configurable = */ true,
					),
				}, false),
				kwargs:        []eval.NamedArg{kwarg("name", eval.String("m"))},
				expectedError: "macro uses attribute with reserved name \"visibility\"",
			},
			"NonConfigurableAttr": {
				// Attributes that are not configurable
				// cannot be provided using select().
				macro: newMacro(map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
					util.Must(label.NewStarlarkIdentifier("srcs")): model_starlark.NewAttr[object.LocalReference, model_core.CreatedObjectTree](
						model_starlark.NewStringListAttrType[object.LocalReference, model_core.CreatedObjectTree]( /* allowEmpty = */ true),
						eval.NewList(nil),
						/* configurable = */ false,
					),
				}, false),
				kwargs: []eval.NamedArg{
					kwarg("name", eval.String("m")),
					kwarg("srcs", model_starlark.NewSelect[object.LocalReference, model_core.CreatedObjectTree](
						[]model_starlark.SelectGroup{model_starlark.NewSelectGroup(nil, eval.NewList(nil), "")},
						0,
					)),
				},
				expectedError: "invalid argument \"srcs\": attribute is not configurable, meaning select() cannot be used",
			},
		} {
			t.Run(name, func(t *testing.T) {
				thread, _ := newTopLevel(t)
				err := call(thread, testCase.macro, testCase.args, testCase.kwargs...)
				require.ErrorContains(t, err, testCase.expectedError)
			})
		}
	})

	t.Run("ExportsFiles", func(t *testing.T) {
		// Files declared using exports_files() default to public
		// visibility at the top level, while within macros they
		// default to the macro's visibility.
		publicVisibility := (&model_starlark_pb.PackageGroupBuilder{}).
			SetTree((&model_starlark_pb.PackageGroup_SubpackagesBuilder{}).
				SetIncludeSubpackages(true).Build())
		macroVisibility := util.Must(model_starlark.NewPackageGroupFromVisibility[model_core.CreatedObjectTree](
			ctx,
			[]label.ResolvedLabel{util.Must(label.NewResolvedLabel("@@rules+//macros:__pkg__"))},
			encoder,
			inlinedTreeOptions,
			NewMockObjectManagerForTesting(ctrl),
		)).Message
		for name, testCase := range map[string]struct {
			newThread          func(t *testing.T) (*eval.Thread, *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree])
			fileName           string
			expectedVisibility *model_starlark_pb.PackageGroupBuilder
		}{
			"TopLevel":    {newTopLevel, "a.txt", publicVisibility},
			"WithinMacro": {newWithinMacro, "m_a.txt", macroVisibility},
		} {
			t.Run(name, func(t *testing.T) {
				thread, targetRegistrar := testCase.newThread(t)
				require.NoError(t, call(thread, nativeExportsFiles, []eval.Value{stringList(testCase.fileName)}))
				protorecordtest.RequireEqual(t, (&model_starlark_pb.SourceFileTargetBuilder{}).
					SetVisibility(testCase.expectedVisibility.Build()), targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget(testCase.fileName)).GetSourceFileTarget())
			})
		}
	})

	t.Run("Namespace", func(t *testing.T) {
		// Callers of macros may declare targets in the
		// namespace of a macro instance. Targets in the
		// namespace that are only referenced are forwarded to
		// the macro instance, as the macro instance may declare
		// them.
		callMacro := func(thread *eval.Thread, name string) error {
			return call(thread, exampleMacro, nil, kwarg("name", eval.String(name)), kwarg("count", eval.MakeInt(1)))
		}
		callAlias := func(thread *eval.Thread, name, actual string) error {
			return call(thread, nativeAlias, nil, kwarg("name", eval.String(name)), kwarg("actual", eval.String(actual)))
		}
		// getNames returns the names of the targets that are
		// referenced or forbidden, and the macro instances that
		// are nested within a macro instance.
		type names struct {
			referenced, forbidden, nested []string
		}
		getNames := func(t *testing.T, targetRegistrar *model_starlark.TargetRegistrar[object.LocalReference, model_core.CreatedObjectTree], name string) names {
			definition := getMacroExpansionContextProto(t, targetRegistrar, name).GetDefinition()
			n := names{
				referenced: definition.GetReferencedTargetNameSuffixes(),
				forbidden:  definition.GetForbiddenTargetNameSuffixes(),
			}
			for entry := range definition.GetNestedMacroInstances().Values() {
				nestedMacroInstance := entry.GetLeaf()
				require.NotNil(t, nestedMacroInstance)
				n.nested = append(n.nested, nestedMacroInstance.GetNameSuffix())
			}
			return n
		}

		t.Run("ForwardedToMacroInstance", func(t *testing.T) {
			// Referenced targets should be forwarded to the
			// macro instance whose namespace contains them,
			// regardless of the order in which they are
			// declared. Macro instances whose namespace is
			// contained within the namespace of another
			// macro instance are nested inside the latter,
			// meaning targets in their namespace are
			// forwarded to the latter as well.
			for name, macroFirst := range map[string]bool{"MacroFirst": true, "MacroLast": false} {
				t.Run(name, func(t *testing.T) {
					thread, targetRegistrar := newTopLevel(t)
					if macroFirst {
						require.NoError(t, callMacro(thread, "m"))
						require.NoError(t, callMacro(thread, "m_nested"))
					}
					require.NoError(t, callAlias(thread, "a", ":m_out"))
					require.NoError(t, callAlias(thread, "b", ":m-out"))
					require.NoError(t, callAlias(thread, "c", ":m.out"))
					require.NoError(t, callAlias(thread, "d", ":m"))
					require.NoError(t, callAlias(thread, "e", ":m_nested_x"))
					require.NoError(t, callAlias(thread, "f", ":mm_out"))
					if !macroFirst {
						require.NoError(t, callMacro(thread, "m_nested"))
						require.NoError(t, callMacro(thread, "m"))
					}
					require.NoError(t, finalize(thread, targetRegistrar))
					require.Equal(t, []string{"a", "b", "c", "d", "e", "f", "mm_out"}, targetRegistrar.GetTargetNames())
					require.Equal(t, []string{"m"}, targetRegistrar.GetMacroExpansionContextNames())
					require.Equal(t, names{
						referenced: []string{"", "-out", ".out", "_nested_x", "_out"},
						nested:     []string{"_nested"},
					}, getNames(t, targetRegistrar, "m"))
				})
			}
		})

		t.Run("DeclaredByCaller", func(t *testing.T) {
			// Targets in the namespace of a macro instance
			// may be declared by the caller, even if their
			// name is equal to that of the macro instance.
			// These should not be forwarded.
			thread, targetRegistrar := newTopLevel(t)
			require.NoError(t, callAlias(thread, "m", "//bar:baz"))
			require.NoError(t, callAlias(thread, "m_out", ":m.txt"))
			require.NoError(t, call(thread, nativeExportsFiles, []eval.Value{stringList("m.txt")}))
			require.NoError(t, callMacro(thread, "m"))
			require.NoError(t, finalize(thread, targetRegistrar))
			require.Equal(t, []string{"m", "m.txt", "m_out"}, targetRegistrar.GetTargetNames())
			require.Empty(t, getMacroExpansionContextProto(t, targetRegistrar, "m").GetDefinition().GetReferencedTargetNameSuffixes())
		})

		t.Run("NameClash", func(t *testing.T) {
			// Targets and macro instances have separate
			// namespaces. Names still need to be unique
			// within each of them.
			thread, _ := newTopLevel(t)
			require.NoError(t, callAlias(thread, "x", "//bar:baz"))
			require.NoError(t, callMacro(thread, "x"))
			require.EqualError(t, callAlias(thread, "x", "//bar:baz"), "package contains multiple targets with name \"x\"")
			require.EqualError(t, callMacro(thread, "x"), "package contains multiple macro instances with name \"x\"")
		})

		t.Run("WithinMacro", func(t *testing.T) {
			// Targets referenced by the caller of the macro
			// should be registered implicitly, causing them
			// to become source files if the macro doesn't
			// declare them. They should be forwarded to
			// nested macro instances as well.
			thread, targetRegistrar := newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
				AddReferencedTargetNameSuffixes("").
				AddReferencedTargetNameSuffixes("_a").
				AddReferencedTargetNameSuffixes("_b_x").
				AddReferencedTargetNameSuffixes("_c"))
			require.NoError(t, callAlias(thread, "m_a", "//bar:baz"))
			require.NoError(t, callMacro(thread, "m_b"))
			require.NoError(t, finalize(thread, targetRegistrar))
			require.Equal(t, []string{"m", "m_a", "m_c"}, targetRegistrar.GetTargetNames())
			require.Equal(t, []string{"_x"}, getMacroExpansionContextProto(t, targetRegistrar, "m_b").GetDefinition().GetReferencedTargetNameSuffixes())
			require.NotNil(t, targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("m_a")).GetAlias())
			require.NotNil(t, targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("m_c")).GetSourceFileTarget())
		})

		t.Run("NestedTopLevel", func(t *testing.T) {
			// Macro instances may not declare targets that
			// are declared by their caller. Macro instances
			// whose namespace is contained within the
			// namespace of another macro instance are
			// nested inside the latter. Names in their
			// namespace are therefore stored in the latter.
			// Nested macro instances are sorted
			// alphabetically.
			thread, targetRegistrar := newTopLevel(t)
			for _, name := range []string{"a", "m", "m-x", "m0", "m_lib", "m_lib_y", "m_out", "mm"} {
				require.NoError(t, callAlias(thread, name, "//bar:baz"), name)
			}
			require.NoError(t, callAlias(thread, "b", ":m_lib_ref"))
			for _, name := range []string{"mm", "m_lib_x", "m_lib0", "m_lib", "m0", "m"} {
				require.NoError(t, callMacro(thread, name), name)
			}
			require.NoError(t, finalize(thread, targetRegistrar))

			require.Equal(t, []string{"m", "m0", "mm"}, targetRegistrar.GetMacroExpansionContextNames())
			require.Equal(t, names{
				referenced: []string{"_lib_ref"},
				forbidden:  []string{"", "-x", "_lib", "_lib_y", "_out"},
				nested:     []string{"_lib", "_lib0", "_lib_x"},
			}, getNames(t, targetRegistrar, "m"))
			require.Equal(t, names{
				forbidden: []string{""},
			}, getNames(t, targetRegistrar, "m0"))
			require.Equal(t, names{
				forbidden: []string{""},
			}, getNames(t, targetRegistrar, "mm"))
		})

		t.Run("NestedInOtherObjects", func(t *testing.T) {
			// Large lists of nested macro instances should
			// be stored as B-trees.
			objectManager := NewMockObjectManagerForTesting(ctrl)
			objectManager.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).AnyTimes()
			targetRegistrar := model_starlark.NewTargetRegistrar(ctx, encoder, inlinedTreeOptions, objectManager, defaultInheritableAttrs)
			thread := newThread(t, targetRegistrar, objectManager)
			require.NoError(t, callMacro(thread, "m"))
			for i := range 100 {
				name := fmt.Sprintf("m_%03d", i)
				require.NoError(t, callMacro(thread, name), name)
			}
			require.NoError(t, targetRegistrar.Finalize(
				util.Must(label.NewCanonicalPackage("@@main+//foo")),
				&model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
					Context:                  ctx,
					ObjectEncoder:            encoder,
					ObjectReferenceFormat:    referenceFormat,
					ObjectCapturer:           objectManager,
					ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, referenceFormat)),
				},
			))

			nestedMacroInstances := getMacroExpansionContextProto(t, targetRegistrar, "m").GetDefinition().GetNestedMacroInstances()
			require.Greater(t, nestedMacroInstances.Len(), 1)
			for entry := range nestedMacroInstances.Values() {
				require.NotNil(t, entry.GetParent())
			}
		})

		t.Run("Finalizers", func(t *testing.T) {
			// Finalizers are expanded after all targets
			// declared by non-finalizer macro instances.
			// Outside of finalizers, they may therefore not
			// contain non-finalizer macro instances in their
			// namespace. Other combinations are permitted.
			for name, testCase := range map[string]struct {
				finalizerNames []string
				otherNames     []string
				expectedError  string
			}{
				"FinalizerContainsFinalizer":       {[]string{"f", "f_x"}, nil, ""},
				"NonFinalizerContainsFinalizer":    {[]string{"m_f"}, []string{"m"}, ""},
				"FinalizerContainsNonFinalizer":    {[]string{"f"}, []string{"f_x"}, "non-finalizer macro instance \"f_x\" cannot be part of the namespace of finalizer \"f\""},
				"FinalizerWithSimilarNonFinalizer": {[]string{"f"}, []string{"fx"}, ""},
			} {
				t.Run(name, func(t *testing.T) {
					thread, targetRegistrar := newTopLevel(t)
					for _, name := range testCase.finalizerNames {
						require.NoError(t, call(thread, exampleFinalizer, nil, kwarg("name", eval.String(name))))
					}
					for _, name := range testCase.otherNames {
						require.NoError(t, callMacro(thread, name))
					}
					if testCase.expectedError == "" {
						require.NoError(t, finalize(thread, targetRegistrar))
					} else {
						require.EqualError(t, finalize(thread, targetRegistrar), testCase.expectedError)
					}
				})
			}

			t.Run("WithinFinalizer", func(t *testing.T) {
				// Within finalizers and the macro
				// instances they declare, any combination
				// is permitted, as none of the targets they
				// declare are observed by finalizers.
				// Non-finalizer macro instances should be
				// marked as such.
				for _, finalizer := range []model_starlark_pb.MacroInstance_Finalizer{
					model_starlark_pb.MacroInstance_FINALIZER,
					model_starlark_pb.MacroInstance_CALLED_BY_FINALIZER,
				} {
					thread, targetRegistrar := newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
						SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
							SetFinalizer(finalizer).Build()))
					require.NoError(t, call(thread, exampleFinalizer, nil, kwarg("name", eval.String("m_f"))))
					require.NoError(t, callMacro(thread, "m_f_x"))
					require.NoError(t, finalize(thread, targetRegistrar))
					require.Equal(t, []string{"m_f"}, targetRegistrar.GetMacroExpansionContextNames())
					macroExpansionContext := getMacroExpansionContextProto(t, targetRegistrar, "m_f")
					require.Equal(t, model_starlark_pb.MacroInstance_FINALIZER, macroExpansionContext.GetDefinition().GetRootMacroInstanceDefinition().GetFinalizer())
					require.Equal(t, 1, macroExpansionContext.GetDefinition().GetNestedMacroInstances().Len())
					require.Equal(t, model_starlark_pb.MacroInstance_CALLED_BY_FINALIZER, macroExpansionContext.GetDefinition().GetNestedMacroInstances().At(0).GetLeaf().GetDefinition().GetFinalizer())
				}
			})
		})

		t.Run("NestedWithinMacro", func(t *testing.T) {
			// Macro instances that are nested inside the
			// current macro instance should be treated as
			// if they were declared by it. Names that are
			// referenced or forbidden are forwarded to
			// them, as long as they are part of their
			// namespace.
			thread, targetRegistrar := newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
				AddReferencedTargetNameSuffixes("_lib_r").
				AddReferencedTargetNameSuffixes("_r").
				AddForbiddenTargetNameSuffixes("_lib_a").
				AddForbiddenTargetNameSuffixes("_other"))
			for _, nameSuffix := range []string{"_lib", "_lib_x"} {
				require.NoError(t, targetRegistrar.RegisterNestedMacroInstance(model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.MacroInstanceView]((&model_starlark_pb.MacroInstanceBuilder{}).
					SetNameSuffix(nameSuffix).
					SetDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
						SetMacroIdentifier("@@rules+//:defs.bzl%my_macro").Build())))))
			}
			require.NoError(t, callAlias(thread, "m_lib_b", "//bar:baz"))
			require.NoError(t, callMacro(thread, "m_lib_z"))
			require.EqualError(t, callMacro(thread, "m_lib"), "package contains multiple macro instances with name \"m_lib\"")
			require.NoError(t, finalize(thread, targetRegistrar))

			require.Equal(t, []string{"m_lib_b", "m_r"}, targetRegistrar.GetTargetNames())
			require.Equal(t, []string{"m_lib"}, targetRegistrar.GetMacroExpansionContextNames())
			require.Equal(t, names{
				referenced: []string{"_r"},
				forbidden:  []string{"_a", "_b"},
				nested:     []string{"_x", "_z"},
			}, getNames(t, targetRegistrar, "m_lib"))
		})

		t.Run("ForbiddenNamesDeclared", func(t *testing.T) {
			// Declaring targets that are declared outside
			// of the macro instance should fail.
			thread, targetRegistrar := newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
				AddForbiddenTargetNameSuffixes("_out"))
			require.NoError(t, callAlias(thread, "m_outer", "//bar:baz"))
			require.NoError(t, callMacro(thread, "m_out"))
			require.EqualError(t, callAlias(thread, "m_out", "//bar:baz"), "target \"m_out\" is already declared outside of this macro instance")
			require.NoError(t, finalize(thread, targetRegistrar))
			require.Equal(t, []string{"m_outer"}, targetRegistrar.GetTargetNames())
		})
	})

	t.Run("WithinMacro", func(t *testing.T) {
		t.Run("DeclarationNames", func(t *testing.T) {
			// Targets and macro instances declared by a
			// macro need to be prefixed by its name.
			thread, targetRegistrar := newWithinMacro(t)
			for _, name := range []string{"m", "m_a", "m-b", "m.c"} {
				require.NoError(t, call(thread, nativeAlias, nil, kwarg("name", eval.String(name)), kwarg("actual", eval.String("//bar:baz"))), name)
			}
			require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m_nested")), kwarg("count", eval.MakeInt(1))))
			require.Equal(t, []string{"m", "m-b", "m.c", "m_a"}, targetRegistrar.GetTargetNames())

			for _, name := range []string{"other", "mm", "m+x"} {
				require.ErrorContains(t, call(thread, nativeAlias, nil, kwarg("name", eval.String(name)), kwarg("actual", eval.String("//bar:baz"))), "is not equal to the name of macro instance \"m\"", name)
			}
			require.NoError(t, finalize(thread, targetRegistrar))
			require.Equal(t, []string{"m_nested"}, targetRegistrar.GetMacroExpansionContextNames())
		})

		t.Run("Finalizer", func(t *testing.T) {
			// Unlike Bazel, finalizers may also be
			// instantiated by non-finalizer macros. This is
			// equivalent to finalizers declared at the top
			// level whose namespace is contained within the
			// namespace of a non-finalizer macro instance.
			thread, targetRegistrar := newWithinMacro(t)
			require.NoError(t, call(thread, exampleFinalizer, nil, kwarg("name", eval.String("m_f"))))
			require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m_x")), kwarg("count", eval.MakeInt(1))))
			require.NoError(t, finalize(thread, targetRegistrar))
			require.Equal(t, model_starlark_pb.MacroInstance_FINALIZER, getMacroExpansionContextProto(t, targetRegistrar, "m_f").GetDefinition().GetRootMacroInstanceDefinition().GetFinalizer())
			require.Equal(t, model_starlark_pb.MacroInstance_NOT_A_FINALIZER, getMacroExpansionContextProto(t, targetRegistrar, "m_x").GetDefinition().GetRootMacroInstanceDefinition().GetFinalizer())
		})

		t.Run("SameNameAsMacro", func(t *testing.T) {
			// A macro instance cannot declare a macro
			// instance having the same name.
			thread, _ := newWithinMacro(t)
			require.EqualError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m")), kwarg("count", eval.MakeInt(1))), "macro instance \"m\" cannot declare a macro instance with the same name")
		})

		t.Run("NestedMacroVisibility", func(t *testing.T) {
			// Macro instances declared by macros are called
			// from the package containing the macro's
			// definition. The macro may forward its own
			// visibility.
			for name, testCase := range map[string]struct {
				visibility         eval.Value
				expectedVisibility *model_starlark_pb.PackageGroupBuilder
			}{
				"Default":   {eval.None, newPackageGroup("@@rules+//macros:__pkg__")},
				"Forwarded": {model_starlark.MacroVisibility{}, newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__", "@@rules+//macros:__pkg__")},
			} {
				t.Run(name, func(t *testing.T) {
					thread, targetRegistrar := newWithinMacro(t)
					require.NoError(t, call(thread, exampleMacro, nil, kwarg("name", eval.String("m_nested")), kwarg("count", eval.MakeInt(1)), kwarg("visibility", testCase.visibility)))
					macroInstance := getMacroInstance(t, thread, targetRegistrar, "m_nested")
					require.Equal(t, "_nested", macroInstance.GetNameSuffix())
					protorecordtest.RequireEqual(t, testCase.expectedVisibility, macroInstance.GetDefinition().GetInheritableAttrs().GetVisibility())
				})
			}
		})

		t.Run("NoImplicitTargets", func(t *testing.T) {
			// Macros cannot declare source file targets.
			thread, targetRegistrar := newWithinMacro(t)
			require.NoError(t, call(thread, nativeAlias, nil, kwarg("name", eval.String("m")), kwarg("actual", eval.String(":src.txt"))))
			require.Equal(t, []string{"m"}, targetRegistrar.GetTargetNames())
		})

		t.Run("Visibility", func(t *testing.T) {
			// Targets declared by macros are always visible
			// to the package containing the macro's
			// definition, regardless of the package's default
			// visibility. The macro may forward its own
			// visibility.
			for name, testCase := range map[string]struct {
				macroVisibility    *model_starlark_pb.PackageGroupBuilder
				visibility         eval.Value
				expectedVisibility *model_starlark_pb.PackageGroupBuilder
			}{
				"Default":            {newPackageGroup("@@main+//bar:__pkg__"), eval.None, newPackageGroup("@@rules+//macros:__pkg__")},
				"Forwarded":          {newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__"), model_starlark.MacroVisibility{}, newPackageGroup("@@main+//bar:__pkg__", "@@main+//foo:__pkg__", "@@rules+//macros:__pkg__")},
				"ForwardedPublic":    {newPackageGroup("@@main+//visibility:public"), model_starlark.MacroVisibility{}, newPackageGroup("@@main+//visibility:public")},
				"ForwardedContained": {newPackageGroup("@@rules+//:__subpackages__"), model_starlark.MacroVisibility{}, newPackageGroup("@@rules+//:__subpackages__")},
			} {
				t.Run(name, func(t *testing.T) {
					thread, targetRegistrar := newExpansion(t, (&model_starlark_pb.MacroExpansionContext_DefinitionBuilder{}).
						SetRootMacroInstanceDefinition((&model_starlark_pb.MacroInstance_DefinitionBuilder{}).
							SetInheritableAttrs((&model_starlark_pb.InheritableAttrsBuilder{}).
								SetVisibility(testCase.macroVisibility.Build()).Build()).Build()))
					require.NoError(t, call(thread, nativeAlias, nil, kwarg("name", eval.String("m")), kwarg("actual", eval.String("//bar:baz")), kwarg("visibility", testCase.visibility)))
					protorecordtest.RequireEqual(t, testCase.expectedVisibility, targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("m")).GetAlias().GetVisibility())
				})
			}

			t.Run("LabelList", func(t *testing.T) {
				// Lists of labels can only be provided at
				// the top level.
				thread, _ := newWithinMacro(t)
				require.EqualError(t, call(thread, nativeAlias, nil, kwarg("name", eval.String("m")), kwarg("actual", eval.String("//bar:baz")), kwarg("visibility", stringList("//visibility:public"))), "native.alias(): for parameter visibility: got list, while within symbolic macros visibility can only be None or the visibility provided to the macro's implementation function")
			})
		})
	})

	t.Run("DecodedFromStorage", func(t *testing.T) {
		// Macros that are loaded from storage should be
		// callable as well, both if they contain their own
		// definition and if they refer to another macro.
		definition := (&model_starlark_pb.Macro_DefinitionBuilder{}).
			SetFinalizer(true).
			AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
				SetName("value").
				SetAttr((&model_starlark_pb.AttrBuilder{}).
					SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).Build()).Build())
		decodingThread := newTestThread(t)
		decodingThread.SetLocal(model_starlark.ValueDecodingOptionsKey, &model_starlark.ValueDecodingOptions[object.LocalReference]{})
		decodedDefinition := util.Must(model_starlark.DecodeValue[object.LocalReference, model_core.CreatedObjectTree](
			decodingThread,
			model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
				SetMacro((&model_starlark_pb.MacroBuilder{}).
					SetDefinition(definition.Build()).Build()))),
			&identifier,
		))
		decodedReference := util.Must(model_starlark.DecodeValue[object.LocalReference, model_core.CreatedObjectTree](
			decodingThread,
			model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
				SetMacro((&model_starlark_pb.MacroBuilder{}).
					SetReference("@@rules+//:defs.bzl%my_macro").Build()))),
			nil,
		))

		for name, decodedMacro := range map[string]eval.Value{
			"Definition": decodedDefinition,
			"Reference":  decodedReference,
		} {
			t.Run(name, func(t *testing.T) {
				thread, targetRegistrar := newTopLevel(t)
				thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(id label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
					require.Equal(t, identifier, id)
					return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
						SetMacro((&model_starlark_pb.MacroBuilder{}).
							SetDefinition(definition.Build()).Build()))), nil
				}))
				require.ErrorContains(t, call(thread, decodedMacro, nil, kwarg("name", eval.String("m")), kwarg("value", model_starlark.NewSelect[object.LocalReference, model_core.CreatedObjectTree](
					[]model_starlark.SelectGroup{model_starlark.NewSelectGroup(nil, eval.String("hello"), "")},
					0,
				))), "attribute is not configurable")
				require.NoError(t, call(thread, decodedMacro, nil, kwarg("name", eval.String("m")), kwarg("value", eval.String("hello"))))
				macroInstance := getMacroInstance(t, thread, targetRegistrar, "m")
				require.Equal(t, "@@rules+//:defs.bzl%my_macro", macroInstance.GetDefinition().GetMacroIdentifier())
				require.Equal(t, model_starlark_pb.MacroInstance_FINALIZER, macroInstance.GetDefinition().GetFinalizer())
				require.Equal(t, 1, macroInstance.GetDefinition().GetPublicAttrValues().Len())
			})
		}
	})

	t.Run("EncodeReference", func(t *testing.T) {
		// Macros that are not encoded under their canonical
		// identifier should be encoded as references.
		otherIdentifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@main+//:defs.bzl%alias"))
		encoded, err := encodeValueView(exampleMacro.(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(
			newTestThread(t),
			nil,
			&otherIdentifier,
			nil,
		))
		require.NoError(t, err)
		protorecordtest.RequireEqual(t, (&model_starlark_pb.ValueBuilder{}).
			SetMacro((&model_starlark_pb.MacroBuilder{}).
				SetReference("@@rules+//:defs.bzl%my_macro").Build()), encoded.Message)
	})
}

func TestCompareMacroInstanceNames(t *testing.T) {
	// "-", "." and "_" should sort before all other bytes, so that
	// the namespace of a macro instance is a contiguous range of
	// names starting at the name of the macro instance.
	require.Equal(
		t,
		[]string{"l", "m", "m-y", "m.z", "m_", "m_x", "m+", "m0", "mm", "m~"},
		slices.SortedFunc(slices.Values([]string{"m~", "mm", "m0", "m+", "m_x", "m_", "m.z", "m-y", "m", "l"}), model_starlark.CompareMacroInstanceNames),
	)
}

func TestMacroExpansionContextListBuilder(t *testing.T) {
	// Large lists of macro expansion contexts should be stored as
	// B-trees, whose parent nodes contain the name suffix of their
	// first macro expansion context.
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	objectManager := NewMockObjectManagerForTesting(ctrl)
	objectManager.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).AnyTimes()
	treeBuilder := model_starlark.NewMacroExpansionContextListBuilder(&model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
		Context:                  ctx,
		ObjectEncoder:            model_encoding.NewChainedDeterministicBinaryEncoder(nil),
		ObjectReferenceFormat:    util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
		ObjectCapturer:           objectManager,
		ObjectChunkingParameters: util.Must(chunking.NewParameters(1024, 8*1024, util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)))),
	})
	defer treeBuilder.Discard()
	var nameSuffixes []string
	for i := range 500 {
		nameSuffix := fmt.Sprintf("m%03d", i)
		nameSuffixes = append(nameSuffixes, nameSuffix)
		require.NoError(t, treeBuilder.PushChild(model_core.NewSimplePatchedMessage[model_core.CreatedObjectTree](model_starlark.MacroExpansionContextEntry{
			MacroExpansionContext_EntryBuilder: (&model_starlark_pb.MacroExpansionContext_EntryBuilder{}).
				SetLeaf((&model_starlark_pb.MacroExpansionContextBuilder{}).SetNameSuffix(nameSuffix).Build()),
			FirstNameSuffix: nameSuffix,
		})))
	}
	entries, err := treeBuilder.FinalizeList()
	require.NoError(t, err)
	defer entries.Discard()

	require.Greater(t, len(entries.Message), 1)
	var firstNameSuffixes []string
	for _, entry := range entries.Message {
		require.True(t, entry.HasParent())
		require.Contains(t, nameSuffixes, entry.FirstNameSuffix)
		firstNameSuffixes = append(firstNameSuffixes, entry.FirstNameSuffix)
	}
	require.Equal(t, "m000", firstNameSuffixes[0])
	require.True(t, slices.IsSorted(firstNameSuffixes))
}

func TestMacroInheritAttrs(t *testing.T) {
	ctrl, ctx := gomock.WithContext(t.Context(), t)
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	encoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
	valueEncodingOptions := &model_starlark.ValueEncodingOptions[object.LocalReference, model_core.CreatedObjectTree]{
		Context:                  ctx,
		ObjectEncoder:            encoder,
		ObjectReferenceFormat:    referenceFormat,
		ObjectCapturer:           createdObjectTreeCapturer{},
		ObjectChunkingParameters: util.Must(chunking.NewParameters(32*1024, 8*32*1024, referenceFormat)),
	}
	canonicalLabel := util.Must(label.NewCanonicalLabel("@@rules+//:defs.bzl"))

	// Rules that are declared in Go, so that they can be called
	// without needing to compile a .bzl file.
	newRule := func(name string, attrs map[string]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree], buildSetting *model_starlark.BuildSetting[object.LocalReference, model_core.CreatedObjectTree], ruleType model_starlark_pb.Rule_Definition_Type) eval.Value {
		identifier := canonicalLabel.AppendStarlarkIdentifier(util.Must(label.NewStarlarkIdentifier(name)))
		namedAttrs := map[label.StarlarkIdentifier]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{}
		for attrName, attr := range attrs {
			namedAttrs[util.Must(label.NewStarlarkIdentifier(attrName))] = attr
		}
		return model_starlark.NewRule(
			&identifier,
			model_starlark.NewStarlarkRuleDefinition(
				namedAttrs,
				buildSetting,
				/* cfg = */ nil,
				/* execGroups = */ nil,
				/* implementation = */ nil,
				/* initializer = */ nil,
				/* provides = */ nil,
				ruleType,
				/* subrules = */ nil,
			),
		)
	}
	stringAttr := func(defaultValue eval.Value) *model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree] {
		return model_starlark.NewAttr(model_starlark.NewStringAttrType[object.LocalReference, model_core.CreatedObjectTree](nil), defaultValue, true)
	}
	myTest := newRule(
		"my_test",
		map[string]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
			// Attr that rule() injects by default.
			"features": model_starlark.NewAttr(
				model_starlark.NewStringListAttrType[object.LocalReference, model_core.CreatedObjectTree]( /* allowEmpty = */ true),
				eval.NewList(nil),
				true,
			),
			"mandatory": stringAttr(nil),
			"optional":  stringAttr(eval.String("default")),
			"_private":  stringAttr(eval.String("default")),
			"out": model_starlark.NewAttr(
				model_starlark.NewOutputAttrType[object.LocalReference, model_core.CreatedObjectTree]("%{name}.out"),
				eval.String("%{name}.out"),
				false,
			),
		},
		/* buildSetting = */ nil,
		model_starlark_pb.Rule_Definition_TEST,
	)

	// exec evaluates a .bzl file declaring macros, returning the
	// attributes of each macro in a compact form.
	exec := func(t *testing.T, thread *eval.Thread, code string, predeclared map[string]eval.Value) (map[string]map[string]string, error) {
		globals, err := execBzlFile(
			thread,
			canonicalLabel,
			"def _impl(name, visibility, **kwargs):\n    pass\n"+code,
			predeclared,
		)
		if err != nil {
			return nil, err
		}

		macros := map[string]map[string]string{}
		for name, value := range globals {
			if value.Type() != "macro" {
				continue
			}
			identifier := canonicalLabel.AppendStarlarkIdentifier(util.Must(label.NewStarlarkIdentifier(name)))
			encodedMacro, err := encodeValueView(value.(model_starlark.EncodableValue[object.LocalReference, model_core.CreatedObjectTree]).EncodeValue(thread, nil, &identifier, valueEncodingOptions))
			require.NoError(t, err)
			attrs := map[string]string{}
			for namedAttr := range encodedMacro.Message.GetMacro().GetDefinition().GetAttrs().Values() {
				defaultValue := "mandatory"
				if d := namedAttr.GetAttr().GetDefault(); d.IsSet() {
					defaultValue = "default=" + d.WhichKind().String()
				}
				attrs[namedAttr.GetName()] = fmt.Sprintf(
					"%s %s configurable=%t",
					namedAttr.GetAttr().WhichType().String(),
					defaultValue,
					namedAttr.GetAttr().GetConfigurable(),
				)
			}
			macros[name] = attrs
		}
		return macros, nil
	}

	commonAttrs := map[string]string{
		"applicable_licenses":    "label_list default=none configurable=false",
		"compatible_with":        "label_list default=none configurable=false",
		"deprecation":            "string default=none configurable=false",
		"exec_compatible_with":   "label_list default=none configurable=false",
		"features":               "string_list default=none configurable=true",
		"package_metadata":       "label_list default=none configurable=false",
		"tags":                   "string_list default=none configurable=false",
		"target_compatible_with": "label_list default=none configurable=true",
		"testonly":               "bool default=none configurable=false",
	}

	t.Run("None", func(t *testing.T) {
		macros, err := exec(t, newTestThread(t), `m = macro(implementation = _impl, inherit_attrs = None, attrs = {"x": attr.string()})`, nil)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"x": "string default=str configurable=true",
		}, macros["m"])
	})

	t.Run("Common", func(t *testing.T) {
		macros, err := exec(t, newTestThread(t), `m = macro(implementation = _impl, inherit_attrs = "common")`, nil)
		require.NoError(t, err)
		require.Equal(t, commonAttrs, macros["m"])
	})

	t.Run("Rule", func(t *testing.T) {
		// All public attributes of the rule should be inherited,
		// including the ones that are implicitly added to all
		// rules and tests. Attributes that are declared by the
		// macro take precedence, and setting them to None
		// prevents them from being inherited. Non-mandatory
		// attributes should have their default set to None.
		macros, err := exec(t, newTestThread(t), `
m = macro(
    implementation = _impl,
    inherit_attrs = my_test,
    attrs = {
        "extra": attr.string(configurable = False),
        "optional": attr.int(),
        "size": None,
    },
)
`, map[string]eval.Value{"my_test": myTest})
		require.NoError(t, err)
		expectedAttrs := maps.Clone(commonAttrs)
		maps.Copy(expectedAttrs, map[string]string{
			"args":        "string_list default=none configurable=true",
			"extra":       "string default=str configurable=false",
			"flaky":       "bool default=none configurable=false",
			"local":       "bool default=none configurable=false",
			"mandatory":   "string mandatory configurable=true",
			"optional":    "int default=int configurable=true",
			"shard_count": "int default=none configurable=true",
			"timeout":     "string default=none configurable=false",
		})
		require.Equal(t, expectedAttrs, macros["m"])
	})

	t.Run("RuleCallWithNone", func(t *testing.T) {
		// Macros forward inherited attributes to the rule by
		// calling it with **kwargs. Rules should therefore treat
		// all of these attributes being None as if they were
		// omitted.
		macros, err := exec(t, newTestThread(t), `m = macro(implementation = _impl, inherit_attrs = my_test)`, map[string]eval.Value{"my_test": myTest})
		require.NoError(t, err)

		callRule := func(kwargs []eval.NamedArg) model_starlark_pb.RuleTargetView {
			objectManager := NewMockObjectManagerForTesting(ctrl)
			targetRegistrar := model_starlark.NewTargetRegistrar[object.LocalReference, model_core.CreatedObjectTree](
				ctx,
				encoder,
				inlinedtree.Options{
					ReferenceFormat:  referenceFormat,
					MaximumSizeBytes: 32 * 1024,
				},
				objectManager,
				model_core.NewSimpleMessage[object.LocalReference](model_starlark_pb.InheritableAttrsView{}),
			)
			defer targetRegistrar.Discard()

			thread := newTestThread(t)
			thread.SetLocal(model_starlark.TargetRegistrarKey, targetRegistrar)
			thread.SetLocal(model_starlark.CanonicalPackageKey, util.Must(label.NewCanonicalPackage("@@main+//foo")))
			thread.SetLocal(model_starlark.ValueEncodingOptionsKey, valueEncodingOptions)
			_, err := eval.Call(thread, myTest, eval.Args{Named: append(
				[]eval.NamedArg{
					{Name: "name", Value: eval.String("t")},
					{Name: "mandatory", Value: eval.String("value")},
				},
				kwargs...,
			)})
			require.NoError(t, err)
			return targetDefinitionView(t, targetRegistrar.GetAndRemoveTarget("t")).GetRuleTarget()
		}

		var noneKwargs []eval.NamedArg
		for name, attr := range macros["m"] {
			if name != "mandatory" {
				require.Contains(t, attr, "default=none")
				noneKwargs = append(noneKwargs, eval.NamedArg{Name: name, Value: eval.None})
			}
		}
		require.Len(t, noneKwargs, 16)
		protorecordtest.RequireEqual(t, callRule(nil), callRule(noneKwargs))
	})

	t.Run("Macro", func(t *testing.T) {
		// Public attributes of macros can be inherited as well.
		macros, err := exec(t, newTestThread(t), `
inner = macro(
    implementation = _impl,
    attrs = {
        "_private": attr.string(),
        "mandatory": attr.string(mandatory = True),
        "optional": attr.string(configurable = False),
    },
)
outer = macro(implementation = _impl, inherit_attrs = inner)
`, nil)
		require.NoError(t, err)
		require.Equal(t, map[string]string{
			"mandatory": "string mandatory configurable=true",
			"optional":  "string default=none configurable=false",
		}, macros["outer"])
	})

	t.Run("RuleFromOtherFile", func(t *testing.T) {
		// Rules that are declared in other .bzl files need to
		// be resolved.
		identifier := util.Must(label.NewCanonicalStarlarkIdentifier("@@other+//:defs.bzl%other_rule"))
		thread := newTestThread(t)
		thread.SetLocal(model_starlark.GlobalResolverKey, model_starlark.GlobalResolver[object.LocalReference](func(id label.CanonicalStarlarkIdentifier) (model_core.Message[model_starlark_pb.ValueView, object.LocalReference], error) {
			require.Equal(t, identifier, id)
			return model_core.NewSimpleMessage[object.LocalReference](model_core.MustBuildView[model_starlark_pb.ValueView]((&model_starlark_pb.ValueBuilder{}).
				SetRule((&model_starlark_pb.RuleBuilder{}).
					SetDefinition((&model_starlark_pb.Rule_DefinitionBuilder{}).
						AddAttrs((&model_starlark_pb.NamedAttrBuilder{}).
							SetName("srcs").
							SetAttr((&model_starlark_pb.AttrBuilder{}).
								SetDefault((&model_starlark_pb.ValueBuilder{}).
									SetList((&model_starlark_pb.ListBuilder{}).Build()).Build()).
								SetStringList((&model_starlark_pb.Attr_StringListTypeBuilder{}).Build()).
								SetConfigurable(true).Build()).Build()).Build()).Build()))), nil
		}))
		macros, err := exec(t, thread, `m = macro(implementation = _impl, inherit_attrs = other_rule)`, map[string]eval.Value{
			"other_rule": model_starlark.NewRule(&identifier, model_starlark.NewReloadingRuleDefinition[object.LocalReference, model_core.CreatedObjectTree](identifier)),
		})
		require.NoError(t, err)
		// The rule doesn't have a "features" attr, meaning it
		// shouldn't be inherited.
		expectedAttrs := maps.Clone(commonAttrs)
		delete(expectedAttrs, "features")
		expectedAttrs["srcs"] = "string_list default=none configurable=true"
		require.Equal(t, expectedAttrs, macros["m"])
	})

	t.Run("BuildSetting", func(t *testing.T) {
		// Build settings additionally accept a mandatory
		// "build_setting_default" attribute whose type matches
		// that of the build setting, "help", "on_leave_scope" and
		// "scope".
		for buildSettingType, expectedType := range map[model_starlark.BuildSettingType[object.LocalReference, model_core.CreatedObjectTree]]string{
			model_starlark.NewBoolBuildSettingType[object.LocalReference, model_core.CreatedObjectTree]():           "bool",
			model_starlark.NewIntBuildSettingType[object.LocalReference, model_core.CreatedObjectTree]():            "int",
			model_starlark.NewLabelListBuildSettingType[object.LocalReference, model_core.CreatedObjectTree](false): "label_list",
			model_starlark.NewStringBuildSettingType[object.LocalReference, model_core.CreatedObjectTree]():         "string",
			model_starlark.NewStringListBuildSettingType[object.LocalReference, model_core.CreatedObjectTree](true): "string_list",
		} {
			myFlag := newRule(
				"my_flag",
				map[string]*model_starlark.Attr[object.LocalReference, model_core.CreatedObjectTree]{
					"extra": stringAttr(eval.String("default")),
				},
				model_starlark.NewBuildSetting(buildSettingType, true),
				model_starlark_pb.Rule_Definition_NON_EXECUTABLE,
			)
			macros, err := exec(t, newTestThread(t), `m = macro(implementation = _impl, inherit_attrs = my_flag)`, map[string]eval.Value{"my_flag": myFlag})
			require.NoError(t, err)
			expectedAttrs := maps.Clone(commonAttrs)
			delete(expectedAttrs, "features")
			maps.Copy(expectedAttrs, map[string]string{
				"build_setting_default": expectedType + " mandatory configurable=false",
				"extra":                 "string default=none configurable=true",
				"help":                  "string default=none configurable=false",
				"on_leave_scope":        expectedType + " default=none configurable=false",
				"scope":                 "string default=none configurable=false",
			})
			require.Equal(t, expectedAttrs, macros["m"], buildSettingType.Type())
		}
	})

	t.Run("BuildSettingSuppressesDeclaredScope", func(t *testing.T) {
		// Any "scope" and "on_leave_scope" attributes declared
		// by build settings are suppressed in favor of the
		// implicit ones.
		macros, err := exec(t, newTestThread(t), `
def _flag_impl(ctx):
    pass

my_flag = rule(
    implementation = _flag_impl,
    build_setting = config.bool(flag = True),
    attrs = {
        "on_leave_scope": attr.string(),
        "scope": attr.string(default = "universal"),
    },
)

m = macro(implementation = _impl, inherit_attrs = my_flag)
`, nil)
		require.NoError(t, err)
		require.Equal(t, "bool default=none configurable=false", macros["m"]["on_leave_scope"])
		require.Equal(t, "string default=none configurable=false", macros["m"]["scope"])
	})

	t.Run("Invalid", func(t *testing.T) {
		for value, expectedError := range map[string]string{
			`"uncommon"`: `macro(): for parameter inherit_attrs: unknown set of attributes "uncommon"`,
			`42`:         `macro(): for parameter inherit_attrs: got int, want rule, macro or "common"`,
			`len`:        `macro(): for parameter inherit_attrs: got builtin_function_or_method, want rule, macro or "common"`,
		} {
			_, err := exec(t, newTestThread(t), `m = macro(implementation = _impl, inherit_attrs = `+value+`)`, nil)
			require.ErrorContains(t, err, expectedError, value)
		}
	})
}
