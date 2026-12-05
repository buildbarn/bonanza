package render_test

import (
	"reflect"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/render"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_core_spill_testmessages_pb "bonanza.build/pkg/proto/model/core/spill/testmessages"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/compile"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

// testRegistry contains all message types that may be rendered.
var testRegistry = util.Must(reflection.NewRegistry(
	list_pb.ListFileDescriptor,
	model_core_pb.CoreFileDescriptor,
	model_core_spill_testmessages_pb.TestmessagesFileDescriptor,
	model_encoding_pb.EncodingFileDescriptor,
	model_filesystem_pb.FilesystemFileDescriptor,
	model_starlark_pb.StarlarkFileDescriptor,
))

// toDynamic converts a message under construction to a DynamicMessage,
// so that it can be provided to Renderer. As builders don't provide the
// names of their message types, these are derived from the names of
// their Go types.
func toDynamic(b protorecord.PayloadBuilder) reflection.DynamicMessage {
	t := reflect.TypeOf(b).Elem()
	pkgPath, ok := strings.CutPrefix(t.PkgPath(), "bonanza.build/pkg/proto/")
	if !ok {
		panic("builder is not part of a package containing messages")
	}
	return toDynamicWithName("bonanza."+strings.ReplaceAll(pkgPath, "/", ".")+"."+strings.ReplaceAll(strings.TrimSuffix(t.Name(), "Builder"), "_", "."), b)
}

// toDynamicOf converts a message under construction to a
// DynamicMessage, obtaining the name of its message type from its view.
// Unlike toDynamic(), this also works for instances of templates, whose
// names can't be derived from the names of their Go types.
func toDynamicOf[TView messagetype.TemplateArgument[TView]](b protorecord.PayloadBuilder) reflection.DynamicMessage {
	var view TView
	return toDynamicWithName(messagetype.Name(view.Type()), b)
}

func toDynamicWithName(messageName string, b protorecord.PayloadBuilder) reflection.DynamicMessage {
	descriptor, ok := testRegistry.FindMessageByName(messageName)
	if !ok {
		panic("message type " + messageName + " not found")
	}
	return util.Must(reflection.ParseDynamicMessage(descriptor, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](b))), protorecord.UnknownLinkTableSize))
}

// toDynamicFromBuilt converts a message that has been built to a
// DynamicMessage. As opposed to toDynamic(), it obtains the name of
// the message type from the view, meaning it can also be used for
// instances of templates.
func toDynamicFromBuilt[TView messagetype.TemplateArgument[TView]](b protorecord.Built[TView]) reflection.DynamicMessage {
	var view TView
	messageName := messagetype.Name(view.Type())
	descriptor, ok := testRegistry.FindMessageByName(messageName)
	if !ok {
		panic("message type " + messageName + " not found")
	}
	return util.Must(reflection.ParseDynamicMessage(descriptor, util.Must(protorecord.Marshal(b)), protorecord.UnknownLinkTableSize))
}

func renderMessage(m protorecord.PayloadBuilder, pretty bool, options render.LayoutOptions) string {
	r := render.Renderer{Pretty: pretty, Registry: testRegistry}
	options.IndentWidth = 4
	return render.PlainText(
		render.Layout(
			r.Message(model_core.NewSimpleMessage[object.LocalReference](toDynamic(m))),
			options,
		),
		"    ",
	)
}

func str(s string) *model_starlark_pb.ValueBuilder {
	return newStringValue(s)
}

func leaf(v *model_starlark_pb.ValueBuilder) *model_starlark_pb.ValueListBuilder {
	return (&model_starlark_pb.ValueListBuilder{}).
		SetLeaf(v.Build())
}

func function(name string) *model_starlark_pb.FunctionBuilder {
	return (&model_starlark_pb.FunctionBuilder{}).
		SetNamePath(protorecord.BuildRepeatedMessage((&model_starlark_pb.Function_NameBuilder{}).
			SetName(name).Build())).
		SetFilename("@@//foo:defs.bzl")
}

func TestRendererStarlarkValues(t *testing.T) {
	for _, tc := range []struct {
		name     string
		value    *model_starlark_pb.ValueBuilder
		expected string
	}{
		{
			name: "TupleWithSingleElement",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetTuple((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
					SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
						SetLeaf(str("a\n\"b").Build()).Build())).Build()),
			expected: `("a\n\"b",)`,
		},
		{
			name: "NegativeInt",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetInt([]byte{0xff, 0x00}),
			expected: "-256",
		},
		{
			name: "None",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetNone((&wellknown.EmptyBuilder{}).Build()),
			expected: "None",
		},
		{
			name: "Bytes",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetBytes((&model_filesystem_pb.MaybeInlineFileContentsBuilder{}).
					SetContentsInline([]byte("\x00ab")).Build()),
			expected: `b"\000ab"`,
		},
		{
			name: "Label",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetLabel("@@foo+//bar:baz"),
			expected: `Label("@@foo+//bar:baz")`,
		},
		{
			name: "Depset",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetDepset((&model_starlark_pb.DepsetBuilder{}).
					SetOrder(model_starlark_pb.Depset_TOPOLOGICAL).
					SetElements(protorecord.BuildRepeatedMessage(leaf(str("x")).Build())).Build()),
			expected: `depset(["x"], order = "topological")`,
		},
		{
			name: "Dict",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetDict((&model_starlark_pb.DictBuilder{}).
					SetEntries(protorecord.BuildRepeatedMessage((&model_starlark_pb.Dict_EntryNodeBuilder{}).
						SetLeaf((&model_starlark_pb.Dict_EntryBuilder{}).
							SetKey(str("k").Build()).
							SetValue((&model_starlark_pb.ValueBuilder{}).
								SetBool(true).Build()).Build()).Build())).Build()),
			expected: `{"k": True}`,
		},
		{
			name: "SelectWithPlainValue",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetSelect((&model_starlark_pb.SelectBuilder{}).
					SetConcatenationOperator(model_starlark_pb.Select_PLUS).
					SetGroups(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_GroupBuilder{}).
						SetNoMatchValue(str("p").Build()).Build(), (&model_starlark_pb.Select_GroupBuilder{}).
						SetConditions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Select_ConditionBuilder{}).
							SetConditionIdentifier("//c:linux").
							SetValue(str("l").Build()).Build())).
						SetNoMatchError("oops").Build())).Build()),
			expected: `"p" + select({"//c:linux": "l"}, no_match_error = "oops")`,
		},
		{
			name: "Attr",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetAttr((&model_starlark_pb.AttrBuilder{}).
					SetDefault(str("d").Build()).
					SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).
						SetValues(protorecord.BuildRepeatedString("d", "e")).Build()).
					SetConfigurable(true).Build()),
			expected: `attr.string(default = "d", values = ["d", "e"])`,
		},
		{
			name: "AttrNonConfigurable",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetAttr((&model_starlark_pb.AttrBuilder{}).
					SetString_((&model_starlark_pb.Attr_StringTypeBuilder{}).Build()).Build()),
			expected: `attr.string(configurable = False)`,
		},
		{
			name: "AttrOutput",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetAttr((&model_starlark_pb.AttrBuilder{}).
					SetOutput((&model_starlark_pb.Attr_OutputTypeBuilder{}).Build()).Build()),
			expected: `attr.output()`,
		},
		{
			name: "ToolchainType",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetToolchainType((&model_starlark_pb.ToolchainTypeBuilder{}).
					SetToolchainType("//t:type").Build()),
			expected: `config_common.toolchain_type("//t:type", mandatory = False)`,
		},
		{
			name: "RuleReference",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetRule((&model_starlark_pb.RuleBuilder{}).
					SetReference("@@//foo:defs.bzl%foo_rule").Build()),
			expected: "<rule foo_rule>",
		},
		{
			name: "MacroReference",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetMacro((&model_starlark_pb.MacroBuilder{}).
					SetReference("@@//foo:defs.bzl%foo_macro").Build()),
			expected: "<macro foo_macro>",
		},
		{
			name: "MacroDefinition",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetMacro((&model_starlark_pb.MacroBuilder{}).
					SetDefinition((&model_starlark_pb.Macro_DefinitionBuilder{}).
						SetImplementation(function("_impl").Build()).
						SetFinalizer(true).Build()).Build()),
			expected: "macro(implementation = <function _impl>, finalizer = True)",
		},
		{
			name: "Provider",
			value: (&model_starlark_pb.ValueBuilder{}).
				SetProvider((&model_starlark_pb.ProviderBuilder{}).
					SetInstanceProperties((&model_starlark_pb.Provider_InstancePropertiesBuilder{}).
						SetProviderIdentifier("@@//foo:defs.bzl%FooInfo").
						SetTypeName("Foo").Build()).
					SetFields(protorecord.BuildRepeatedString("a", "b")).
					SetInitFunction(function("_init").Build()).Build()),
			expected: `provider(fields = ["a", "b"], init = <function _init>, type_name = "Foo")`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, renderMessage(tc.value, true, render.LayoutOptions{Width: 80}))
		})
	}
}

func TestRendererStarlarkStruct(t *testing.T) {
	value := (&model_starlark_pb.ValueBuilder{}).
		SetStruct((&model_starlark_pb.StructBuilder{}).
			SetProviderInstanceProperties((&model_starlark_pb.Provider_InstancePropertiesBuilder{}).
				SetProviderIdentifier("@@rules_cc+//cc:defs.bzl%CcInfo").Build()).
			SetFields((&model_starlark_pb.Struct_FieldsBuilder{}).
				SetKeys(protorecord.BuildRepeatedString("a", "b", "c", "long")).
				SetValues(protorecord.BuildRepeatedMessage(
					leaf(str("x")).Build(),
					// Fields "b" and "c" are stored in a
					// separate object.
					(&model_starlark_pb.ValueListBuilder{}).
						SetParent((&model_starlark_pb.ValueList_ParentBuilder{}).
							SetSummary((&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(2).Build()).Build()).Build(),
					leaf((&model_starlark_pb.ValueBuilder{}).
						SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
							SetElements(protorecord.BuildRepeatedMessage(leaf(str("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")).Build(), leaf(str("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")).Build())).Build())).Build(),
				)).Build()).Build())

	t.Run("SingleLine", func(t *testing.T) {
		require.Equal(
			t,
			`CcInfo(a = "x", <fields b to c>, long = ["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"])`,
			renderMessage(value, true, render.LayoutOptions{SingleLine: true}),
		)
	})

	t.Run("MultiLine", func(t *testing.T) {
		require.Equal(
			t,
			"CcInfo(\n"+
				"    a = \"x\",\n"+
				"    <fields b to c>,\n"+
				"    long = [\n"+
				"        \"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\",\n"+
				"        \"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\",\n"+
				"    ],\n"+
				")",
			renderMessage(value, true, render.LayoutOptions{Width: 80}),
		)
	})
}

func TestRendererStarlarkRule(t *testing.T) {
	value := (&model_starlark_pb.ValueBuilder{}).
		SetRule((&model_starlark_pb.RuleBuilder{}).
			SetDefinition((&model_starlark_pb.Rule_DefinitionBuilder{}).
				SetImplementation(function("_impl").Build()).
				SetAttrs(protorecord.BuildRepeatedMessage((&model_starlark_pb.NamedAttrBuilder{}).
					SetName("deps").
					SetAttr((&model_starlark_pb.AttrBuilder{}).
						SetLabelList((&model_starlark_pb.Attr_LabelListTypeBuilder{}).
							SetListOptions((&model_starlark_pb.Attr_CompositeOptionsBuilder{}).
								SetAllowEmpty(true).Build()).
							SetListValueOptions((&model_starlark_pb.Attr_LabelOptionsBuilder{}).
								SetProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).
									SetProviderIdentifiers(protorecord.BuildRepeatedString("@@rules_cc+//cc:defs.bzl%CcInfo")).Build())).Build()).Build()).
						SetConfigurable(true).Build()).Build(), (&model_starlark_pb.NamedAttrBuilder{}).
					SetName("_tool").
					SetAttr((&model_starlark_pb.AttrBuilder{}).
						SetDefault((&model_starlark_pb.ValueBuilder{}).
							SetLabel("@@//tools:tool").Build()).
						SetLabel((&model_starlark_pb.Attr_LabelTypeBuilder{}).
							SetExecutable(true).
							SetValueOptions((&model_starlark_pb.Attr_LabelOptionsBuilder{}).
								SetCfg((&model_starlark_pb.TransitionBuilder{}).
									SetExecGroup("").Build()).
								SetProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).Build())).Build()).Build()).
						SetConfigurable(true).Build()).Build())).
				SetBuildSetting((&model_starlark_pb.BuildSettingBuilder{}).
					SetFlag(true).
					SetStringList((&model_starlark_pb.BuildSetting_ListTypeBuilder{}).
						SetRepeatable(true).Build()).Build()).
				SetCfgTransition((&model_starlark_pb.Transition_UserDefinedBuilder{}).
					SetDefinition((&model_starlark_pb.Transition_UserDefined_DefinitionBuilder{}).
						SetImplementation(function("_transition").Build()).
						SetInputs(protorecord.BuildRepeatedString("//command_line_option:cpu")).Build()).Build()).
				SetProvides(protorecord.BuildRepeatedString("@@//foo:defs.bzl%FooInfo")).
				SetType(model_starlark_pb.Rule_Definition_TEST).Build()).Build())

	require.Equal(
		t,
		"rule(\n"+
			"    implementation = <function _impl>,\n"+
			"    test = True,\n"+
			"    attrs = {\n"+
			"        \"deps\": attr.label_list(providers = [[<provider CcInfo>]]),\n"+
			"        \"_tool\": attr.label(\n"+
			"            default = Label(\"@@//tools:tool\"),\n"+
			"            cfg = config.exec(),\n"+
			"            executable = True,\n"+
			"        ),\n"+
			"    },\n"+
			"    build_setting = config.string_list(flag = True, repeatable = True),\n"+
			"    cfg = transition(\n"+
			"        implementation = <function _transition>,\n"+
			"        inputs = [\"//command_line_option:cpu\"],\n"+
			"        outputs = [],\n"+
			"    ),\n"+
			"    provides = [<provider FooInfo>],\n"+
			")",
		renderMessage(value, true, render.LayoutOptions{Width: 100}),
	)
}

func TestRendererStarlarkAspect(t *testing.T) {
	value := (&model_starlark_pb.ValueBuilder{}).
		SetAspect((&model_starlark_pb.AspectBuilder{}).
			SetDefinition((&model_starlark_pb.Aspect_DefinitionBuilder{}).
				SetImplementation(function("_impl").Build()).
				SetApplyToGeneratingRules(true).
				SetAttrAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
					SetFixed((&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).
						SetNames(protorecord.BuildRepeatedString("deps")).Build()).Build()).
				SetAttrs(protorecord.BuildRepeatedMessage((&model_starlark_pb.NamedAttrBuilder{}).
					SetName("_srcs").
					SetAttr((&model_starlark_pb.AttrBuilder{}).
						SetDefault((&model_starlark_pb.ValueBuilder{}).
							SetList((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).Build()).Build()).
						SetLabelList((&model_starlark_pb.Attr_LabelListTypeBuilder{}).
							SetListValueOptions((&model_starlark_pb.Attr_LabelOptionsBuilder{}).
								SetAllowFiles((&model_starlark_pb.Attr_AllowFilesBuilder{}).Build()).
								SetAspects(protorecord.BuildRepeatedString("@@//foo:defs.bzl%other_aspect")).
								SetProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).Build())).Build()).Build()).
						SetConfigurable(true).Build()).Build())).
				SetProvides(protorecord.BuildRepeatedString("@@//foo:defs.bzl%FooInfo")).
				SetRequiredAspectProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).
					SetProviderIdentifiers(protorecord.BuildRepeatedString("@@//foo:defs.bzl%BarInfo")).Build())).
				SetRequiredProviders(protorecord.BuildRepeatedMessage((&model_starlark_pb.ProviderSetBuilder{}).Build())).
				SetRequires(protorecord.BuildRepeatedString("@@//foo:defs.bzl%other_aspect")).
				SetToolchainsAspects((&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).
					SetAll((&wellknown.EmptyBuilder{}).Build()).Build()).Build()).Build())

	require.Equal(
		t,
		"aspect(\n"+
			"    implementation = <function _impl>,\n"+
			"    apply_to_generating_rules = True,\n"+
			"    attr_aspects = [\"deps\"],\n"+
			"    attrs = {\n"+
			"        \"_srcs\": attr.label_list(\n"+
			"            default = [],\n"+
			"            allow_empty = False,\n"+
			"            allow_files = True,\n"+
			"            aspects = [<aspect other_aspect>],\n"+
			"        ),\n"+
			"    },\n"+
			"    provides = [<provider FooInfo>],\n"+
			"    required_aspect_providers = [[<provider BarInfo>]],\n"+
			"    requires = [<aspect other_aspect>],\n"+
			"    toolchains_aspects = [\"*\"],\n"+
			")",
		renderMessage(value, true, render.LayoutOptions{Width: 100}),
	)
}

func TestRendererStarlarkExecutableRule(t *testing.T) {
	value := (&model_starlark_pb.ValueBuilder{}).
		SetRule((&model_starlark_pb.RuleBuilder{}).
			SetDefinition((&model_starlark_pb.Rule_DefinitionBuilder{}).
				SetImplementation(function("_impl").Build()).
				SetType(model_starlark_pb.Rule_Definition_EXECUTABLE).Build()).Build())

	require.Equal(
		t,
		"rule(implementation = <function _impl>, executable = True)",
		renderMessage(value, true, render.LayoutOptions{Width: 100}),
	)
}

func TestRendererJSON(t *testing.T) {
	// When pretty printing is disabled, Starlark values should be
	// rendered as JSON.
	value := (&model_starlark_pb.ValueBuilder{}).
		SetTuple((&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).
			SetElements(protorecord.BuildRepeatedMessage((&model_starlark_pb.ValueListBuilder{}).
				SetLeaf(str("a").Build()).Build(), (&model_starlark_pb.ValueListBuilder{}).
				SetLeaf((&model_starlark_pb.ValueBuilder{}).
					SetBool(true).Build()).Build())).Build())

	t.Run("SingleLine", func(t *testing.T) {
		require.Equal(
			t,
			`{"tuple": {"elements": [{"leaf": {"str": {"contentsInline": "YQ=="}}}, {"leaf": {"bool": true}}]}}`,
			renderMessage(value, false, render.LayoutOptions{SingleLine: true}),
		)
	})

	t.Run("MultiLine", func(t *testing.T) {
		// JSON does not permit trailing commas.
		require.Equal(
			t,
			"{\n"+
				"    \"tuple\": {\n"+
				"        \"elements\": [\n"+
				"            {\n"+
				"                \"leaf\": {\n"+
				"                    \"str\": {\n"+
				"                        \"contentsInline\": \"YQ==\"\n"+
				"                    }\n"+
				"                }\n"+
				"            },\n"+
				"            {\"leaf\": {\"bool\": true}}\n"+
				"        ]\n"+
				"    }\n"+
				"}",
			renderMessage(value, false, render.LayoutOptions{Width: 50}),
		)
	})

	t.Run("OnMessage", func(t *testing.T) {
		var observed []string
		r := render.Renderer{
			OnMessage: func(m reflection.DynamicMessage) {
				observed = append(observed, m.Descriptor().Name())
			},
		}
		r.Message(model_core.NewSimpleMessage[object.LocalReference](toDynamic(value)))
		const valueList = "Node<bonanza.model.starlark.Value,bonanza.model.starlark.ValueListSummary>"
		require.Equal(t, []string{"Value", "List<bonanza.model.core.btree." + valueList + ">", valueList, "Value", "MaybeInlineFileContents", valueList, "Value"}, observed)
	})
}

func TestRendererTopLevelAny(t *testing.T) {
	// Messages of type TopLevelAny, such as keys of evaluations,
	// should be rendered as their payload, with an added "@type"
	// field containing the name of its message type.
	r := render.Renderer{Registry: testRegistry}
	m := toDynamicFromBuilt(model_core.NewTopLevelAny(
		(model_starlark_pb.ValueView{}).Type(),
		(&model_starlark_pb.ValueBuilder{}).SetBool(true),
	))
	require.Equal(
		t,
		`{"@type": "bonanza.model.starlark.Value", "bool": true}`,
		render.PlainText(
			render.Layout(
				r.TopLevelMessage(model_core.NewSimpleTopLevelMessage[object.LocalReference](m)),
				render.LayoutOptions{SingleLine: true},
			),
			"    ",
		),
	)
}

func TestRendererOpaque(t *testing.T) {
	// Instead of rendering the indices contained in the list of
	// references, the references themselves should be rendered, linking to
	// the referenced objects in raw form.
	reference1 := object.MustNewSHA256V1LocalReference("8b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 123, 1, 2, 0)
	reference2 := object.MustNewSHA256V1LocalReference("0b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 456, 0, 0, 0)
	reference3 := object.MustNewSHA256V1LocalReference("1b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 789, 0, 0, 0)

	r := render.Renderer{}
	blocks := render.Layout(
		r.Message(model_core.NewMessage(
			toDynamic((&model_core_pb.OpaqueBuilder{}).
				SetValue([]byte("Hello")).
				SetReferences(protorecord.BuildRepeatedLink(
					new(model_core_pb.Reference(0)),
					new(model_core_pb.Reference(2)),
				))),
			object.OutgoingReferencesList[object.LocalReference]{reference1, reference2, reference3},
		)),
		render.LayoutOptions{SingleLine: true},
	)
	require.Equal(
		t,
		`{"references": [`+
			`"`+model_core.DecodableLocalReferenceToString(model_core.Decodable[object.LocalReference]{Value: reference1})+`", `+
			`"`+model_core.DecodableLocalReferenceToString(model_core.Decodable[object.LocalReference]{Value: reference3})+`"`+
			`], "value": "SGVsbG8="}`,
		render.PlainText(blocks, ""),
	)

	// As the type of the referenced objects is unknown, the
	// references should not be rendered as links.
	for _, block := range blocks {
		for _, segment := range block.Segments {
			require.Nil(t, segment.Link)
		}
	}
}

// leafEntry creates a node of a DirectoryEntry that is a leaf.
func leafEntry(entry *model_filesystem_pb.DirectoryLeafBuilder) *model_filesystem_pb.DirectoryEntryBuilder {
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).SetLeaf(entry.Build())
}

// fileEntry creates a DirectoryEntry for a regular file.
func fileEntry(name string, properties *model_filesystem_pb.FilePropertiesBuilder) *model_filesystem_pb.DirectoryEntryBuilder {
	return leafEntry((&model_filesystem_pb.DirectoryLeafBuilder{}).
		SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetName(name).
			SetFile(properties.Build()).Build()))
}

// symlinkEntry creates a DirectoryEntry for a symbolic link.
func symlinkEntry(name, target string) *model_filesystem_pb.DirectoryEntryBuilder {
	return leafEntry((&model_filesystem_pb.DirectoryLeafBuilder{}).
		SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetName(name).
			SetSymlink((&model_filesystem_pb.SymlinkPropertiesBuilder{}).
				SetTarget(target).Build()).Build()))
}

// directoryNodeEntry creates a DirectoryEntry for a subdirectory node.
func directoryNodeEntry(name string) *model_filesystem_pb.DirectoryEntryBuilder {
	return leafEntry((&model_filesystem_pb.DirectoryLeafBuilder{}).
		SetNode((&model_filesystem_pb.DirectoryLeaf_NodeBuilder{}).
			SetName(name).
			SetDirectory((&model_filesystem_pb.DirectoryPropertiesBuilder{}).Build()).Build()))
}

// directoryContentsEntry creates a DirectoryEntry containing the
// contents of a subdirectory.
func directoryContentsEntry(entries ...protorecord.Built[model_filesystem_pb.DirectoryEntryView]) *model_filesystem_pb.DirectoryEntryBuilder {
	return leafEntry((&model_filesystem_pb.DirectoryLeafBuilder{}).
		SetDirectoryContents((&list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}).
			SetElements(protorecord.BuildRepeatedMessage(entries...)).Build()))
}

// parentEntry creates a parent node of a DirectoryEntry, referring
// to entries stored in another object.
func parentEntry(summary *model_filesystem_pb.DirectorySummaryBuilder) *model_filesystem_pb.DirectoryEntryBuilder {
	return (&model_filesystem_pb.DirectoryEntryBuilder{}).
		SetParent((&model_filesystem_pb.DirectoryEntry_ParentBuilder{}).
			SetReference((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference(new(model_core_pb.Reference(0))).Build()).
			SetSummary(summary.Build()).Build())
}

// directoryEntriesToProtoReflect converts a list of directory entries
// to a form that can be provided to Renderer.MessageList().
func directoryEntriesToProtoReflect(entries []*model_filesystem_pb.DirectoryEntryBuilder) []reflection.DynamicMessage {
	list := make([]reflection.DynamicMessage, 0, len(entries))
	for _, entry := range entries {
		list = append(list, toDynamicFromBuilt(entry.Build()))
	}
	return list
}

// testFileContents creates file contents that only have a size and a
// summary of their data.
func testFileContents(totalSizeBytes, utf8Stat uint64) protorecord.Built[model_filesystem_pb.FileContentsView] {
	return (&model_filesystem_pb.FileContentsBuilder{}).
		SetLeaf((&model_filesystem_pb.FilePartBuilder{}).
			SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).
				SetTotalSizeBytes(totalSizeBytes).
				SetUtf8Stat(utf8Stat).Build()).Build()).Build()
}

func TestRendererDirectoryChunkReference(t *testing.T) {
	// Files whose contents consist of a single chunk should link to
	// the chunk. The format of the chunk is obtained from the field
	// of FilePart that refers to it.
	directory := []*model_filesystem_pb.DirectoryEntryBuilder{
		fileEntry("chunked", (&model_filesystem_pb.FilePropertiesBuilder{}).
			SetContents((&model_filesystem_pb.FileContentsBuilder{}).
				SetLeaf((&model_filesystem_pb.FilePartBuilder{}).
					SetChunkReference((&model_core_pb.DecodableReferenceBuilder{}).
						SetReference(new(model_core_pb.Reference(0))).Build()).
					SetStats((&model_filesystem_pb.FileContentsStatsBuilder{}).
						SetTotalSizeBytes(5).Build()).Build()).Build())),
	}

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.MessageList(model_core.NewMessage(
			directoryEntriesToProtoReflect(directory),
			object.OutgoingReferencesList[object.LocalReference]{
				object.MustNewSHA256V1LocalReference("9f2bba8ba9c9a3e2a1e6b4c5c1a5cc0b8ef3f0f2d4f5e6c7b8a9d0e1f2a3b4c5", 5, 0, 0, 0),
			},
		)),
		render.LayoutOptions{Width: 80},
	)
	require.Len(t, blocks, 1)
	require.Equal(t, "-r--\t5   B\t\tchunked", render.PlainText(blocks, ""))
	require.NotNil(t, blocks[0].Table.Rows[0][3][0].Link)
}

func TestRendererDirectory(t *testing.T) {
	directory := []*model_filesystem_pb.DirectoryEntryBuilder{
		directoryContentsEntry(symlinkEntry("link", "../file").Build()),
		fileEntry("empty", &model_filesystem_pb.FilePropertiesBuilder{}),
		fileEntry("file", (&model_filesystem_pb.FilePropertiesBuilder{}).
			SetIsExecutable(true).
			SetContents(testFileContents(1843200, 0))),
		fileEntry("small", (&model_filesystem_pb.FilePropertiesBuilder{}).
			// 1,233 line breaks, ending with a newline.
			SetContents(testFileContents(412, 1233<<2|1<<1|1))),
		directoryNodeEntry("sub"),
	}

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.MessageList(model_core.NewSimpleMessage[object.LocalReference](directoryEntriesToProtoReflect(directory))),
		render.LayoutOptions{Width: 80},
	)
	require.Len(t, blocks, 1)
	require.Equal(t, []render.TableColumn{
		{Name: "Type"},
		{Name: "Size", AlignRight: true},
		{Name: "Lines", AlignRight: true},
		{Name: "Path"},
	}, blocks[0].Table.Columns)
	require.Equal(
		t,
		"-r--\t0   B\t0\tempty\n"+
			"-r-x\t1.8 MiB\t\tfile\n"+
			"-r--\t412   B\t1,234\tsmall\n"+
			"lr-x\t\t\tsub/link → ../file",
		render.PlainText(blocks, ""),
	)

	// Rounded sizes should have the exact size as a title.
	rows := blocks[0].Table.Rows
	require.Equal(t, []render.Segment{{Text: "1.8 MiB", Title: "1,843,200 bytes"}}, rows[1][1])
	require.Equal(t, []render.Segment{{Text: "412   B"}}, rows[2][1])
}

func TestRendererDirectoryEntriesField(t *testing.T) {
	// Fields of type repeated DirectoryEntry should be rendered as
	// a directory, as opposed to a JSON list. As the field is part
	// of a List<T>, the message wrapping it should be omitted.
	contents := (&list_pb.ListBuilder[model_filesystem_pb.DirectoryEntryView]{}).
		SetElements(protorecord.BuildRepeatedMessage(symlinkEntry("link", "target").Build()))

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.Message(model_core.NewSimpleMessage[object.LocalReference](toDynamicOf[list_pb.ListView[model_filesystem_pb.DirectoryEntryView]](contents))),
		render.LayoutOptions{Width: 80},
	)
	require.Equal(
		t,
		"lr-x\t\t\tlink → target",
		render.PlainText(blocks, ""),
	)
}

func TestRendererDirectoryExternalChildren(t *testing.T) {
	// The contents of directories "b" and "c" are stored in the
	// same external object. Both should be listed, linking to the
	// same object.
	directory := []*model_filesystem_pb.DirectoryEntryBuilder{
		directoryContentsEntry(),
		parentEntry((&model_filesystem_pb.DirectorySummaryBuilder{}).
			SetDirectoryContentsCount(2)),
		directoryNodeEntry("a"),
		directoryNodeEntry("b"),
		directoryNodeEntry("c"),
	}
	reference := object.MustNewSHA256V1LocalReference("8b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 123, 1, 2, 0)

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.MessageList(model_core.NewMessage(
			directoryEntriesToProtoReflect(directory),
			object.OutgoingReferencesList[object.LocalReference]{reference},
		)),
		render.LayoutOptions{Width: 80},
	)
	require.Len(t, blocks, 1)
	require.Equal(
		t,
		"dr-x\t\t\ta/\n"+
			"dr-x\t\t\tb/ (index 0)\n"+
			"dr-x\t\t\tc/ (index 1)",
		render.PlainText(blocks, ""),
	)

	rows := blocks[0].Table.Rows
	require.Len(t, rows, 3)
	for _, row := range rows[1:] {
		var link *render.LinkTarget
		for _, segment := range row[3] {
			if segment.Link != nil {
				link = segment.Link
			}
		}
		require.NotNil(t, link)
		require.Equal(t, reference, link.Reference.Value)

		// The index should be displayed in grey.
		lastSegment := row[3][len(row[3])-1]
		require.Equal(t, render.RoleDim, lastSegment.Role)
	}
}

func TestRendererDirectoryExternalNodes(t *testing.T) {
	// The nodes of the directory are stored in an external
	// object, while the contents of its only subdirectory are
	// stored inline. The name of the subdirectory is unknown.
	directory := []*model_filesystem_pb.DirectoryEntryBuilder{
		directoryContentsEntry(symlinkEntry("link", "target").Build()),
		parentEntry((&model_filesystem_pb.DirectorySummaryBuilder{}).
			SetFirstName("a").
			SetLeafNodesCount(3).
			SetDirectoryNodesCount(1)),
	}
	reference := object.MustNewSHA256V1LocalReference("8b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 123, 1, 2, 0)

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.MessageList(model_core.NewMessage(
			directoryEntriesToProtoReflect(directory),
			object.OutgoingReferencesList[object.LocalReference]{reference},
		)),
		render.LayoutOptions{Width: 80},
	)
	require.Len(t, blocks, 1)
	require.Equal(
		t,
		"\t\t\ta… (4 entries)\n"+
			"lr-x\t\t\t#0/link → target",
		render.PlainText(blocks, ""),
	)
}

func TestRendererDirectoryEntry(t *testing.T) {
	// An object referenced by a DirectoryEntry.Parent contains a
	// part of a directory's B-tree. It contains two subdirectory
	// nodes, but the contents of only one subdirectory. As it's
	// not known which subdirectory these contents belong to, the
	// contents should be displayed separately.
	entries := []*model_filesystem_pb.DirectoryEntryBuilder{
		directoryContentsEntry(symlinkEntry("link", "../a").Build()),
		symlinkEntry("a", "target"),
		directoryNodeEntry("b"),
		directoryNodeEntry("c"),
	}
	list := make([]reflection.DynamicMessage, 0, len(entries))
	for _, entry := range entries {
		list = append(list, toDynamicFromBuilt(entry.Build()))
	}

	r := render.Renderer{Pretty: true}
	blocks := render.Layout(
		r.MessageList(model_core.NewSimpleMessage[object.LocalReference](list)),
		render.LayoutOptions{Width: 80},
	)
	require.Len(t, blocks, 1)
	require.Equal(
		t,
		"lr-x\t\t\ta → target\n"+
			"dr-x\t\t\tb/\n"+
			"dr-x\t\t\tc/\n"+
			"lr-x\t\t\t#0/link → ../a",
		render.PlainText(blocks, ""),
	)

	t.Run("CompleteDirectory", func(t *testing.T) {
		// If the counts match, the list is assumed to be a
		// complete directory (e.g., an object referenced by a
		// DirectoryReference), and names are matched.
		list := []reflection.DynamicMessage{
			toDynamicFromBuilt(directoryContentsEntry(symlinkEntry("link", "../a").Build()).Build()),
			toDynamicFromBuilt(directoryNodeEntry("b").Build()),
		}
		blocks := render.Layout(
			r.MessageList(model_core.NewSimpleMessage[object.LocalReference](list)),
			render.LayoutOptions{Width: 80},
		)
		require.Equal(t, "lr-x\t\t\tb/link → ../a", render.PlainText(blocks, ""))
	})
}

// newStringValue creates a Value message containing a string that is
// stored inline.
func newStringValue(s string) *model_starlark_pb.ValueBuilder {
	contents := &model_filesystem_pb.MaybeInlineFileContentsBuilder{}
	if s != "" {
		contents.SetContentsInline([]byte(s))
	}
	return (&model_starlark_pb.ValueBuilder{}).
		SetStr(contents.Build())
}

func TestRendererFunctionEntryLeaf(t *testing.T) {
	newLeaf := func(code []byte) *model_starlark_pb.CompiledProgram_FunctionEntryBuilder {
		return (&model_starlark_pb.CompiledProgram_FunctionEntryBuilder{}).
			SetName((&model_starlark_pb.Function_NameBuilder{}).
				SetName("greet").Build()).
			SetCode((&model_starlark_pb.FuncodeBuilder{}).
				SetColumn(1).
				SetCode(code).
				// Position of the instruction at offset 4, as
				// accessing parameters cannot fail.
				SetLineTable([]byte{0x83, 0x85}).
				SetStringConstants(protorecord.BuildRepeatedBytes([]byte("hello\n"))).
				SetLocals(protorecord.BuildRepeatedString("name")).
				SetNumParams(1).
				SetMaxStack(2).
				SetFunctions(protorecord.BuildRepeatedMessage((&model_starlark_pb.Funcode_NestedFunctionBuilder{}).
					SetRelativeLine(2).
					SetFuncode((&model_starlark_pb.FuncodeBuilder{}).
						SetCode([]byte{byte(compile.FREECELL), 0x80, byte(compile.RETURN)}).
						SetFreeVariables(protorecord.BuildRepeatedString("captured")).
						SetColumn(5).
						SetLineTable([]byte{0x80}).
						SetMaxStack(1).Build()).Build())).Build())
	}
	code := []byte{
		byte(compile.STR), 0x80,
		byte(compile.LOCAL), 0x80,
		byte(compile.PLUS),
		byte(compile.JMP), 7,
		byte(compile.RETURN),
	}

	t.Run("Pretty", func(t *testing.T) {
		require.Equal(
			t,
			"function greet(name) stack=2\n"+
				"0\t\tstr\t0\t\"hello\\n\"\n"+
				"2\t\tlocal\t0\tname\n"+
				"4\t2:5\tplus\t\t\n"+
				"5\t\tjmp\t7\t\n"+
				"7\t\treturn\t\t\n"+
				"\n"+
				"function lambda() stack=1\n"+
				"freevars: captured\n"+
				"0\t3:5\tfreecell\t0\tcaptured\n"+
				"2\t\treturn\t\t",
			renderMessage(newLeaf(code), true, render.LayoutOptions{Width: 80}),
		)
	})

	t.Run("JSON", func(t *testing.T) {
		// The disassembly should only be displayed when pretty
		// printing is enabled.
		require.Contains(
			t,
			renderMessage(newLeaf(code), false, render.LayoutOptions{SingleLine: true}),
			`"lineTable"`,
		)
	})

	t.Run("Malformed", func(t *testing.T) {
		// If the code cannot be disassembled, its raw contents
		// should be displayed instead.
		require.Contains(
			t,
			renderMessage(newLeaf([]byte{byte(compile.STR)}), true, render.LayoutOptions{SingleLine: true}),
			`"lineTable"`,
		)
	})
}

func TestRendererSecret(t *testing.T) {
	// Fields annotated with [debug_redact = true] should have
	// their values marked as secret, while the field name itself
	// should remain visible.
	r := render.Renderer{}
	blocks := render.Layout(
		r.Message(model_core.NewSimpleMessage[object.LocalReference](
			toDynamic((&model_encoding_pb.BinaryEncoderBuilder{}).
				SetEncrypting((&model_encoding_pb.EncryptingBinaryEncoderBuilder{}).
					SetEncryptionKey([]byte("key")).Build())),
		)),
		render.LayoutOptions{SingleLine: true},
	)
	require.Equal(t, `{"encrypting": {"encryptionKey": "a2V5"}}`, render.PlainText(blocks, ""))

	var secrets []string
	for _, segment := range blocks[0].Segments {
		if segment.Secret {
			secrets = append(secrets, segment.Text)
		}
	}
	require.Equal(t, []string{`"a2V5"`}, secrets)
}

func TestRendererSpillable(t *testing.T) {
	reference := object.MustNewSHA256V1LocalReference("8b1a9953c4611296a827abf8c47804d7e6c49c6b2c4e7e3f5d6a7b8c9d0e1f20", 123, 1, 2, 0)
	outer := (&model_core_spill_testmessages_pb.OuterBuilder{}).
		SetName("hello").
		SetA((&model_core_spill_pb.SpillableBuilder[model_core_spill_testmessages_pb.OuterView, model_core_spill_testmessages_pb.InnerView]{}).
			SetInline((&model_core_spill_testmessages_pb.InnerBuilder{}).
				SetData([]byte("inline")).Build()).Build()).
		SetB((&model_core_spill_pb.SpillableBuilder[model_core_spill_testmessages_pb.OuterView, model_core_spill_testmessages_pb.InnerView]{}).
			SetSpilled((&model_core_pb.DecodableReferenceBuilder{}).
				SetReference(new(model_core_pb.Reference(0))).Build()).Build())
	renderOuter := func(pretty bool) []render.Block {
		r := render.Renderer{Pretty: pretty, Registry: testRegistry}
		return render.Layout(
			r.Message(model_core.NewMessage(
				toDynamic(outer),
				object.OutgoingReferencesList[object.LocalReference]{reference},
			)),
			render.LayoutOptions{SingleLine: true},
		)
	}

	t.Run("Pretty", func(t *testing.T) {
		// Values stored inline should be rendered as if the
		// field had type TInner. Spilled values should be
		// rendered as a link to the spill object, which
		// contains a message of type TOuter.
		blocks := renderOuter(true)
		require.Equal(
			t,
			"{\"a\": {\"data\": \n"+
				"1\tinline\n"+
				"}, \"b\": spilled into \"ixqZU8RhEpaoJ6v4xHgE1-bEnGssTn4_XWp7jJ0OHyB7AAABAgAAAA.\", \"name\": \"hello\"}",
			render.PlainText(blocks, ""),
		)

		var links []*render.LinkTarget
		for _, segment := range blocks[len(blocks)-1].Segments {
			if segment.Link != nil {
				links = append(links, segment.Link)
			}
		}
		require.Len(t, links, 1)
		require.Equal(t, reference, links[0].Reference.Value)
		require.Equal(
			t,
			"bonanza.model.core.spill.testmessages.Outer",
			links[0].ObjectType,
		)
	})

	t.Run("JSON", func(t *testing.T) {
		// When pretty printing is disabled, the structure of
		// Spillable should remain visible.
		require.Equal(
			t,
			`{"a": {"inline": {"data": "aW5saW5l"}}, "b": {"spilled": "ixqZU8RhEpaoJ6v4xHgE1-bEnGssTn4_XWp7jJ0OHyB7AAABAgAAAA."}, "name": "hello"}`,
			render.PlainText(renderOuter(false), ""),
		)
	})
}

func TestRendererSpillableList(t *testing.T) {
	// SpillableList<TOuter, T> is an alias of
	// Spillable<TOuter, List<T>>. If it is stored inline, the
	// elements of the list should be rendered directly.
	type functionListView = model_core_btree_pb.NodeView[model_starlark_pb.CompiledProgram_FunctionEntryView, model_starlark_pb.CompiledProgramFunctionListSummaryView]
	compiledProgram := (&model_starlark_pb.CompiledProgramBuilder{}).
		SetFunctions((&model_core_spill_pb.SpillableBuilder[model_starlark_pb.CompiledProgramView, list_pb.ListView[functionListView]]{}).
			SetInline((&list_pb.ListBuilder[functionListView]{}).
				SetElements(protorecord.BuildRepeatedMessage((&model_core_btree_pb.NodeBuilder[model_starlark_pb.CompiledProgram_FunctionEntryView, model_starlark_pb.CompiledProgramFunctionListSummaryView]{}).
					SetParent((&model_core_btree_pb.Node_ParentBuilder[model_starlark_pb.CompiledProgram_FunctionEntryView, model_starlark_pb.CompiledProgramFunctionListSummaryView]{}).
						SetSummary((&model_starlark_pb.CompiledProgramFunctionListSummaryBuilder{}).
							SetFunctionCount(3).Build()).Build()).Build(), (&model_core_btree_pb.NodeBuilder[model_starlark_pb.CompiledProgram_FunctionEntryView, model_starlark_pb.CompiledProgramFunctionListSummaryView]{}).
					SetParent((&model_core_btree_pb.Node_ParentBuilder[model_starlark_pb.CompiledProgram_FunctionEntryView, model_starlark_pb.CompiledProgramFunctionListSummaryView]{}).
						SetSummary((&model_starlark_pb.CompiledProgramFunctionListSummaryBuilder{}).
							SetFunctionCount(4).Build()).Build()).Build())).Build()).Build()).
		SetTopLevelFunctionLines(protorecord.BuildRepeatedInt[uint32](1, 2))

	t.Run("Pretty", func(t *testing.T) {
		require.Equal(
			t,
			`{"functions": [{"parent": {"summary": {"functionCount": 3}}}, {"parent": {"summary": {"functionCount": 4}}}], "topLevelFunctionLines": [1, 2]}`,
			renderMessage(compiledProgram, true, render.LayoutOptions{SingleLine: true}),
		)
	})

	t.Run("JSON", func(t *testing.T) {
		require.Equal(
			t,
			`{"functions": {"inline": {"elements": [{"parent": {"summary": {"functionCount": 3}}}, {"parent": {"summary": {"functionCount": 4}}}]}}, "topLevelFunctionLines": [1, 2]}`,
			renderMessage(compiledProgram, false, render.LayoutOptions{SingleLine: true}),
		)
	})
}

func renderPrettyDynamic(m reflection.DynamicMessage) string {
	r := render.Renderer{Pretty: true, Registry: testRegistry}
	return render.PlainText(
		render.Layout(
			r.Message(model_core.NewSimpleMessage[object.LocalReference](m)),
			render.LayoutOptions{Width: 80, IndentWidth: 4},
		),
		"    ",
	)
}

func TestRendererWrappers(t *testing.T) {
	// When pretty printing is enabled, messages declared in
	// google/protobuf/wrappers.proto should be rendered as the
	// value they contain.
	t.Run("StringValue", func(t *testing.T) {
		require.Equal(
			t,
			`"Hello"`,
			renderPrettyDynamic(toDynamicOf[wellknown.StringValueView]((&wellknown.StringValueBuilder{}).SetValue("Hello"))),
		)
	})

	t.Run("UInt64Value", func(t *testing.T) {
		require.Equal(
			t,
			`42`,
			renderPrettyDynamic(toDynamicOf[wellknown.UInt64ValueView]((&wellknown.UInt64ValueBuilder{}).SetValue(42))),
		)
	})

	t.Run("EmptyBoolValue", func(t *testing.T) {
		// Absent values should be rendered as the default
		// value.
		require.Equal(
			t,
			`false`,
			renderPrettyDynamic(toDynamicOf[wellknown.BoolValueView](&wellknown.BoolValueBuilder{})),
		)
	})

	t.Run("BytesValue", func(t *testing.T) {
		require.Equal(
			t,
			"1\tHello\n"+
				"2\tworld",
			renderPrettyDynamic(toDynamicOf[wellknown.BytesValueView]((&wellknown.BytesValueBuilder{}).SetValue([]byte("Hello\nworld\n")))),
		)
	})

	t.Run("JSON", func(t *testing.T) {
		r := render.Renderer{Registry: testRegistry}
		require.Equal(
			t,
			`{"value": "SGVsbG8="}`,
			render.PlainText(
				render.Layout(
					r.Message(model_core.NewSimpleMessage[object.LocalReference](
						toDynamicOf[wellknown.BytesValueView]((&wellknown.BytesValueBuilder{}).SetValue([]byte("Hello"))),
					)),
					render.LayoutOptions{SingleLine: true},
				),
				"",
			),
		)
	})
}

func TestRendererBytes(t *testing.T) {
	renderBytes := func(data []byte) string {
		return renderPrettyDynamic(toDynamicOf[wellknown.BytesValueView]((&wellknown.BytesValueBuilder{}).SetValue(data)))
	}

	t.Run("Empty", func(t *testing.T) {
		require.Equal(t, `""`, renderBytes(nil))
	})

	t.Run("Text", func(t *testing.T) {
		// Text should be rendered with line numbers. Carriage
		// returns preceding newlines should be removed, and
		// lines may be empty.
		require.Equal(
			t,
			"1\tfoo\n"+
				"2\t\tbar\n"+
				"3\t\n"+
				"4\tbaz",
			renderBytes([]byte("foo\r\n\tbar\n\nbaz")),
		)
	})

	t.Run("PartialRunes", func(t *testing.T) {
		// Chunks of files may start and end in the middle of a
		// rune. These should still be rendered as text.
		require.Equal(
			t,
			"1\t� caf�",
			renderBytes([]byte("\xa9 caf\xc3")),
		)
	})

	t.Run("Binary", func(t *testing.T) {
		// Binary data should be rendered as a hex dump.
		require.Equal(
			t,
			"00000000\t00 01 02 41 42 43 44 45  46 47 48 49 4a 4b 4c 4d\t...ABCDEFGHIJKLM\n"+
				"00000010\t4e 4f ff                                        \tNO.",
			renderBytes([]byte("\x00\x01\x02ABCDEFGHIJKLMNO\xff")),
		)
	})

	t.Run("ControlCharacters", func(t *testing.T) {
		// Control characters other than NUL should not cause
		// text to be rendered as a hex dump, so that escape
		// sequences can be interpreted. Carriage returns that
		// don't precede a newline should be retained.
		require.Equal(
			t,
			"1\t\x1b[31mred\x1b[m\n"+
				"2\tfoo\rbar\r",
			renderBytes([]byte("\x1b[31mred\x1b[m\r\nfoo\rbar\r")),
		)
	})

	t.Run("Field", func(t *testing.T) {
		// Bytes fields of other messages should be rendered in
		// the same way.
		require.Equal(
			t,
			"{\n"+
				"    \"data\": \n"+
				"        1\tHello\n"+
				"}",
			renderMessage(
				(&model_core_spill_testmessages_pb.InnerBuilder{}).SetData([]byte("Hello")),
				true,
				render.LayoutOptions{Width: 80},
			),
		)
	})

	t.Run("Secret", func(t *testing.T) {
		// Tables of fields annotated with [debug_redact = true]
		// should have their contents marked as secret.
		r := render.Renderer{Pretty: true}
		blocks := render.Layout(
			r.Message(model_core.NewSimpleMessage[object.LocalReference](
				toDynamic((&model_encoding_pb.EncryptingBinaryEncoderBuilder{}).
					SetEncryptionKey([]byte{0x00, 0xff})),
			)),
			render.LayoutOptions{SingleLine: true},
		)
		var tables int
		for _, block := range blocks {
			if block.Table == nil {
				continue
			}
			tables++
			for _, row := range block.Table.Rows {
				for _, cell := range row {
					for _, segment := range cell {
						require.True(t, segment.Secret, segment.Text)
					}
				}
			}
		}
		require.Equal(t, 1, tables)
	})
}
