package render

import (
	"context"
	"fmt"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"
)

// starlarkLiteral renders a literal value, such as a string, number or
// boolean.
func starlarkLiteral(s string) Doc {
	return Styled(RoleLiteral, s)
}

// starlarkCallee renders the name of a function that is called, such
// as "struct", "depset" or the name of a provider. If provided, the
// title is shown when hovering the name.
func starlarkCallee(name, title string) Doc {
	callee := Styled(RoleCallee, name)
	if title != "" {
		callee = Title(title, callee)
	}
	return callee
}

// starlarkOpaque renders a value that has no literal representation in
// Starlark, such as a rule or a function. These are displayed in the
// same way as Starlark's repr() would, using angle brackets.
func starlarkOpaque(s string) Doc {
	return Styled(RoleDim, "<"+s+">")
}

func starlarkErrorf(format string, args ...any) Doc {
	return errorf(format, args...)
}

// starlarkKeywordArgument renders a keyword argument of a function
// call, or a field of a struct.
func starlarkKeywordArgument(name string, value Doc) Doc {
	return Concat(
		Styled(RoleFieldName, name),
		Text(" = "),
		value,
	)
}

// starlarkCall renders a function call, such as struct(a = 1).
func starlarkCall(callee Doc, arguments []Doc) Doc {
	return Sequence(Concat(callee, Text("(")), Text(")"), arguments, true, false)
}

func starlarkString(s string) Doc {
	return starlarkLiteral(syntax.Quote(s))
}

func starlarkBool(v bool) Doc {
	if v {
		return starlarkLiteral("True")
	}
	return starlarkLiteral("False")
}

func starlarkStringList(values []string) Doc {
	elements := make([]Doc, 0, len(values))
	for _, value := range values {
		elements = append(elements, starlarkString(value))
	}
	return Sequence(Text("["), Text("]"), elements, true, false)
}

// starlarkIdentifierName extracts the name of a Starlark object from
// its canonical identifier (e.g., "CcInfo" from
// "@@rules_cc+//cc/private:cc_info.bzl%CcInfo").
func starlarkIdentifierName(identifier string) string {
	if i := strings.LastIndexByte(identifier, '%'); i >= 0 {
		return identifier[i+1:]
	}
	return identifier
}

// starlarkOpaqueIdentifier renders a value that is identified by a
// canonical Starlark identifier, such as a rule or a provider. Only the
// name is displayed, while the full identifier is shown on hover.
func starlarkOpaqueIdentifier(kind, identifier string) Doc {
	if identifier == "" {
		return starlarkOpaque(kind)
	}
	return Title(identifier, starlarkOpaque(kind+" "+starlarkIdentifierName(identifier)))
}

// StarlarkRenderer renders messages that are part of the
// pkg/proto/model/starlark package using Starlark syntax.
type StarlarkRenderer struct {
	// If set, lists and dicts whose contents are partially stored
	// in other objects are rendered in full, by reading these
	// objects. Otherwise, links to these objects are rendered.
	Context             context.Context
	ListReader          model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_starlark_pb.ValueListView]]
	DictReader          model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_starlark_pb.Dict_EntryNodeView]]
	TestSuiteTestReader model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_starlark_pb.TestSuite_TestNodeView]]
}

// ValueView renders a stored Starlark value.
func (sr *StarlarkRenderer) ValueView(value model_core.Message[model_starlark_pb.ValueView, object.LocalReference]) Doc {
	switch value.Message.WhichKind() {
	case model_starlark_pb.Value_Bool_case:
		return starlarkBool(value.Message.GetBool())
	case model_starlark_pb.Value_Builtin_case:
		return starlarkOpaque("built-in function " + value.Message.GetBuiltin())
	case model_starlark_pb.Value_Int_case:
		return sr.renderInt(value.Message.GetInt())
	case model_starlark_pb.Value_Label_case:
		return starlarkCall(starlarkCallee("Label", ""), []Doc{starlarkString(value.Message.GetLabel())})
	case model_starlark_pb.Value_Function_case:
		return renderFunction(value.Message.GetFunction())
	case model_starlark_pb.Value_ToolchainType_case:
		return renderToolchainType(value.Message.GetToolchainType())
	case model_starlark_pb.Value_GlobalReference_case:
		// Render the name of the global, as it would appear in
		// the .bzl file that declares it.
		globalReference := value.Message.GetGlobalReference()
		return Title(globalReference, starlarkLiteral(starlarkIdentifierName(globalReference)))
	case model_starlark_pb.Value_TargetReference_case:
		return sr.renderTargetReference(model_core.Nested(value, value.Message.GetTargetReference()))
	case model_starlark_pb.Value_None_case:
		return starlarkLiteral("None")
	case model_starlark_pb.Value_Str_case:
		return sr.renderMaybeInlineFileContents(model_core.Nested(value, value.Message.GetStr()), "", "string")
	case model_starlark_pb.Value_Bytes_case:
		return sr.renderMaybeInlineFileContents(model_core.Nested(value, value.Message.GetBytes()), "b", "bytes")
	case model_starlark_pb.Value_List_case:
		return sr.renderListViews(model_core.Nested(value, value.Message.GetList().GetElements()))
	case model_starlark_pb.Value_Dict_case:
		return Sequence(Text("{"), Text("}"), renderStarlarkViews(sr.Context, sr.DictReader,
			model_core.Nested(value, value.Message.GetDict().GetEntries()), sr.renderDictEntryLeaf, renderDictEntryParent, "dict entries"), true, false)
	case model_starlark_pb.Value_Select_case:
		selected := value.Message.GetSelect()
		operator := "+"
		if selected.GetConcatenationOperator() == model_starlark_pb.Select_PIPE {
			operator = "|"
		}
		return sr.renderSelectGroupViews(model_core.Nested(value, selected.GetGroups()), operator)
	case model_starlark_pb.Value_Set_case:
		return starlarkCall(starlarkCallee("set", ""), []Doc{sr.renderListViews(model_core.Nested(value, value.Message.GetSet().GetElements()))})
	case model_starlark_pb.Value_Depset_case:
		depset := value.Message.GetDepset()
		arguments := []Doc{sr.renderListViews(model_core.Nested(value, depset.GetElements()))}
		if order := depset.GetOrder(); order != model_starlark_pb.Depset_DEFAULT {
			arguments = append(arguments, starlarkKeywordArgument("order", starlarkString(strings.ToLower(order.String()))))
		}
		return starlarkCall(starlarkCallee("depset", ""), arguments)
	case model_starlark_pb.Value_Struct_case:
		return sr.renderStruct(model_core.Nested(value, value.Message.GetStruct()))
	case model_starlark_pb.Value_Tuple_case:
		return Sequence(Text("("), Text(")"), renderStarlarkViews(sr.Context, sr.ListReader, model_core.Nested(value, value.Message.GetTuple().GetElements()), sr.ValueView, renderListElementParent, "tuple elements"), true, true)
	case model_starlark_pb.Value_Aspect_case:
		return sr.renderAspect(model_core.Nested(value, value.Message.GetAspect()))
	case model_starlark_pb.Value_Attr_case:
		return sr.renderAttr(model_core.Nested(value, value.Message.GetAttr()))
	case model_starlark_pb.Value_ExecGroup_case:
		return sr.renderExecGroup(value.Message.GetExecGroup())
	case model_starlark_pb.Value_File_case:
		return sr.renderFile(model_core.Nested(value, value.Message.GetFile()))
	case model_starlark_pb.Value_Macro_case:
		return sr.renderMacro(model_core.Nested(value, value.Message.GetMacro()))
	case model_starlark_pb.Value_ModuleExtension_case:
		return sr.renderModuleExtension(model_core.Nested(value, value.Message.GetModuleExtension()))
	case model_starlark_pb.Value_Provider_case:
		return sr.renderProvider(model_core.Nested(value, value.Message.GetProvider()))
	case model_starlark_pb.Value_RepositoryRule_case:
		return sr.renderRepositoryRule(model_core.Nested(value, value.Message.GetRepositoryRule()))
	case model_starlark_pb.Value_Rule_case:
		return sr.renderRule(model_core.Nested(value, value.Message.GetRule()))
	case model_starlark_pb.Value_Subrule_case:
		return sr.renderSubrule(model_core.Nested(value, value.Message.GetSubrule()))
	case model_starlark_pb.Value_TagClass_case:
		return sr.renderTagClass(model_core.Nested(value, value.Message.GetTagClass()))
	case model_starlark_pb.Value_Transition_case:
		return sr.renderTransition(value.Message.GetTransition())
	default:
		return starlarkErrorf("Unknown value kind")
	}
}

func starlarkViewReferenceLink(reference model_core.Message[model_core_pb.DecodableReferenceView, object.LocalReference], parentMessageName, field, description string) Doc {
	return fieldReferenceLink(reference, parentMessageName, field, Styled(RoleDim, "<"+description+">"))
}

func (*StarlarkRenderer) renderMaybeInlineFileContents(contents model_core.Message[model_filesystem_pb.MaybeInlineFileContentsView, object.LocalReference], prefix, description string) Doc {
	switch contents.Message.WhichLevel() {
	case model_filesystem_pb.MaybeInlineFileContents_Level_not_set_case, model_filesystem_pb.MaybeInlineFileContents_ContentsInline_case:
		return starlarkLiteral(prefix + syntax.Quote(string(contents.Message.GetContentsInline())))
	case model_filesystem_pb.MaybeInlineFileContents_ContentsExternal_case:
		file := contents.Message.GetContentsExternal()
		description = fmt.Sprintf("%s of %d bytes", description, model_filesystem.GetFileContentsStats(file).GetTotalSizeBytes())
		if file.WhichLevel() == model_core_btree_pb.Node_Parent_case {
			return starlarkViewReferenceLink(model_core.Nested(contents, file.GetParent().GetReference()), model_format.TypeName((model_filesystem_pb.FileContents_ParentView{}).Type()), "reference", description)
		}
		if part := file.GetLeaf(); part.WhichKind() == model_filesystem_pb.FilePart_ChunkReference_case {
			return starlarkViewReferenceLink(model_core.Nested(contents, part.GetChunkReference()), model_format.TypeName((model_filesystem_pb.FilePartView{}).Type()), "chunkReference", description)
		}
		return starlarkOpaque(description)
	default:
		return starlarkErrorf("invalid %s contents", description)
	}
}

func (sr *StarlarkRenderer) renderDictEntryLeaf(entry model_core.Message[model_starlark_pb.Dict_EntryView, object.LocalReference]) Doc {
	return Concat(sr.ValueView(model_core.Nested(entry, entry.Message.GetKey())), Text(": "), sr.ValueView(model_core.Nested(entry, entry.Message.GetValue())))
}

func renderDictEntryParent(parent model_core.Message[model_starlark_pb.Dict_EntryNode_ParentView, object.LocalReference]) Doc {
	return starlarkViewReferenceLink(model_core.Nested(parent, parent.Message.GetReference()), model_format.TypeName((model_starlark_pb.Dict_EntryNode_ParentView{}).Type()), "reference", "more entries")
}

func (sr *StarlarkRenderer) renderDictEntry(entry model_core.Message[model_starlark_pb.Dict_EntryNodeView, object.LocalReference]) Doc {
	return renderStarlarkNode(entry, sr.renderDictEntryLeaf, renderDictEntryParent, "dict entry")
}

func renderListElementParent(parent model_core.Message[model_starlark_pb.ValueList_ParentView, object.LocalReference]) Doc {
	count := parent.Message.GetSummary().GetCount()
	description := fmt.Sprintf("%d more elements", count)
	if count == 1 {
		description = "1 more element"
	}
	return starlarkViewReferenceLink(model_core.Nested(parent, parent.Message.GetReference()), model_format.TypeName((model_starlark_pb.ValueList_ParentView{}).Type()), "reference", description)
}

func (sr *StarlarkRenderer) renderListElement(entry model_core.Message[model_starlark_pb.ValueListView, object.LocalReference]) Doc {
	return renderStarlarkNode(entry, sr.ValueView, renderListElementParent, "list element")
}

func (sr *StarlarkRenderer) renderListViews(elements model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], object.LocalReference]) Doc {
	return Sequence(Text("["), Text("]"), renderStarlarkViews(sr.Context, sr.ListReader, elements, sr.ValueView, renderListElementParent, "list elements"), true, false)
}

// renderStarlarkNode renders a single node of a B-tree, using separate
// functions for rendering leaves and parent nodes.
func renderStarlarkNode[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
](
	node model_core.Message[model_core_btree_pb.NodeView[TLeafView, TSummaryView], object.LocalReference],
	renderLeaf func(model_core.Message[TLeafView, object.LocalReference]) Doc,
	renderParent func(model_core.Message[model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView], object.LocalReference]) Doc,
	description string,
) Doc {
	switch node.Message.WhichLevel() {
	case model_core_btree_pb.Node_Leaf_case:
		return renderLeaf(model_core.Nested(node, node.Message.GetLeaf()))
	case model_core_btree_pb.Node_Parent_case:
		return renderParent(model_core.Nested(node, node.Message.GetParent()))
	default:
		return starlarkErrorf("Unknown %s level", description)
	}
}

// renderStarlarkViews renders the nodes of a B-tree. If a reader is
// provided, all leaves of the B-tree are rendered. Otherwise, only the
// nodes at the top level are rendered, displaying parent nodes as
// links.
func renderStarlarkViews[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	nodes model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], object.LocalReference],
	renderLeaf func(model_core.Message[TLeafView, object.LocalReference]) Doc,
	renderParent func(model_core.Message[model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView], object.LocalReference]) Doc,
	description string,
) []Doc {
	docs := make([]Doc, 0, nodes.Message.Len())
	if reader == nil {
		for node := range nodes.Message.Values() {
			docs = append(docs, renderStarlarkNode(model_core.Nested(nodes, node), renderLeaf, renderParent, description))
		}
		return docs
	}
	var err error
	for leaf := range btree.AllLeaves(ctx, reader, nodes, &err) {
		docs = append(docs, renderLeaf(leaf))
	}
	if err != nil {
		docs = append(docs, starlarkErrorf("Failed to read %s: %s", description, err))
	}
	return docs
}

// getAttrFunction returns the name of the function in the "attr"
// module that is used to declare an attribute of a given type.
func getAttrFunction(attr model_starlark_pb.AttrView) (string, bool) {
	switch attr.WhichType() {
	case model_starlark_pb.Attr_Bool_case:
		return "bool", true
	case model_starlark_pb.Attr_Int_case:
		return "int", true
	case model_starlark_pb.Attr_IntList_case:
		return "int_list", true
	case model_starlark_pb.Attr_Label_case:
		return "label", true
	case model_starlark_pb.Attr_LabelKeyedStringDict_case:
		return "label_keyed_string_dict", true
	case model_starlark_pb.Attr_LabelList_case:
		return "label_list", true
	case model_starlark_pb.Attr_Output_case:
		return "output", true
	case model_starlark_pb.Attr_OutputList_case:
		return "output_list", true
	case model_starlark_pb.Attr_String__case:
		return "string", true
	case model_starlark_pb.Attr_StringDict_case:
		return "string_dict", true
	case model_starlark_pb.Attr_StringKeyedLabelDict_case:
		return "string_keyed_label_dict", true
	case model_starlark_pb.Attr_StringList_case:
		return "string_list", true
	case model_starlark_pb.Attr_StringListDict_case:
		return "string_list_dict", true
	default:
		return "", false
	}
}

func (sr *StarlarkRenderer) renderAttr(attr model_core.Message[model_starlark_pb.AttrView, object.LocalReference]) Doc {
	attrType := attr.Message.WhichType()
	attrFunction, ok := getAttrFunction(attr.Message)
	if !ok {
		return starlarkErrorf("Attribute has unknown type")
	}

	var arguments []Doc
	if defaultValue := attr.Message.GetDefault(); defaultValue.IsSet() {
		arguments = append(arguments, starlarkKeywordArgument("default", sr.ValueView(model_core.Nested(attr, defaultValue))))
	}
	if !attr.Message.GetConfigurable() {
		switch attrType {
		case model_starlark_pb.Attr_Output_case, model_starlark_pb.Attr_OutputList_case:
			// Outputs are never configurable.
		default:
			arguments = append(arguments, starlarkKeywordArgument("configurable", starlarkBool(false)))
		}
	}
	addLabelOptions := func(labelOptions model_starlark_pb.Attr_LabelOptionsView, allowFilesKeyword string) {
		// Omit allow_files if file targets are not permitted, as
		// that is the default. The original list of file
		// extensions cannot be recovered from the pattern.
		if allowFiles := labelOptions.GetAllowFiles(); allowFiles.IsSet() {
			if len(allowFiles.GetFilenamePattern()) == 0 {
				arguments = append(arguments, starlarkKeywordArgument(allowFilesKeyword, starlarkBool(true)))
			} else {
				arguments = append(arguments, starlarkKeywordArgument(allowFilesKeyword, starlarkOpaque("filename pattern")))
			}
		}
		// Omit providers if they are set to the default value,
		// being a single empty set that is satisfied by any target.
		if providerSets := labelOptions.GetProviders(); !isAnyProviderSets(providerSets) {
			arguments = append(arguments, starlarkKeywordArgument("providers", renderProviderSets(providerSets)))
		}
		if aspects := labelOptions.GetAspects(); aspects.Len() > 0 {
			elements := make([]Doc, 0, aspects.Len())
			for aspect := range aspects.Values() {
				elements = append(elements, starlarkOpaqueIdentifier("aspect", aspect))
			}
			arguments = append(arguments, starlarkKeywordArgument("aspects", Sequence(Text("["), Text("]"), elements, true, false)))
		}
		if cfg := labelOptions.GetCfg(); cfg.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("cfg", sr.renderTransition(cfg)))
		}
	}
	// Omit allow_empty if empty values are permitted, as that is
	// the default.
	if compositeOptions, ok := model_starlark.GetAttrCompositeOptions(attr.Message); ok && !compositeOptions.GetAllowEmpty() {
		arguments = append(arguments, starlarkKeywordArgument("allow_empty", starlarkBool(false)))
	}
	switch attrType {
	case model_starlark_pb.Attr_Int_case:
		if values := attr.Message.GetInt().GetValues(); values.Len() > 0 {
			elements := make([]Doc, 0, values.Len())
			for value := range values.Values() {
				elements = append(elements, starlarkLiteral(fmt.Sprintf("%d", value)))
			}
			arguments = append(arguments, starlarkKeywordArgument("values", Sequence(Text("["), Text("]"), elements, true, false)))
		}
	case model_starlark_pb.Attr_Label_case:
		if attr.Message.GetLabel().GetAllowSingleFile() {
			addLabelOptions(attr.Message.GetLabel().GetValueOptions(), "allow_single_file")
		} else {
			addLabelOptions(attr.Message.GetLabel().GetValueOptions(), "allow_files")
		}
		if attr.Message.GetLabel().GetExecutable() {
			arguments = append(arguments, starlarkKeywordArgument("executable", starlarkBool(true)))
		}
	case model_starlark_pb.Attr_LabelKeyedStringDict_case:
		addLabelOptions(attr.Message.GetLabelKeyedStringDict().GetDictKeyOptions(), "allow_files")
	case model_starlark_pb.Attr_LabelList_case:
		addLabelOptions(attr.Message.GetLabelList().GetListValueOptions(), "allow_files")
	case model_starlark_pb.Attr_String__case:
		if values := attr.Message.GetString_().GetValues(); values.Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("values", starlarkStringList(values.ToSlice())))
		}
	case model_starlark_pb.Attr_StringKeyedLabelDict_case:
		addLabelOptions(attr.Message.GetStringKeyedLabelDict().GetDictValueOptions(), "allow_files")
	}

	return starlarkCall(starlarkCallee("attr."+attrFunction, ""), arguments)
}

func (*StarlarkRenderer) renderExecGroup(execGroup model_starlark_pb.ExecGroupView) Doc {
	var arguments []Doc
	if execCompatibleWith := execGroup.GetExecCompatibleWith(); execCompatibleWith.Len() > 0 {
		arguments = append(arguments, starlarkKeywordArgument("exec_compatible_with", starlarkStringList(execCompatibleWith.ToSlice())))
	}
	if !execGroup.GetToolchains().IsEmpty() {
		toolchains := make([]Doc, 0, execGroup.GetToolchains().Len())
		for toolchain := range execGroup.GetToolchains().Values() {
			toolchains = append(toolchains, renderToolchainType(toolchain))
		}
		arguments = append(arguments, starlarkKeywordArgument("toolchains", Sequence(Text("["), Text("]"), toolchains, true, false)))
	}
	return starlarkCall(starlarkCallee("exec_group", ""), arguments)
}

func (*StarlarkRenderer) renderFile(file model_core.Message[model_starlark_pb.FileView, object.LocalReference]) Doc {
	owner := file.Message.GetOwner()
	if !owner.IsSet() {
		return starlarkOpaque("source file " + file.Message.GetLabel())
	}

	var kind string
	switch owner.GetType() {
	case model_starlark_pb.File_Owner_DIRECTORY:
		kind = "generated directory "
	case model_starlark_pb.File_Owner_SYMLINK:
		kind = "generated symlink "
	default:
		kind = "generated file "
	}
	description := Styled(RoleDim, "<"+kind+file.Message.GetLabel())
	if variant := owner.GetVariant(); variant.GetConfigurationReference().IsSet() {
		// Provide a link to the configuration in which the
		// file is built.
		description = Concat(
			description,
			Styled(RoleDim, " in configuration "),
			fieldReferenceLink(model_core.Nested(file, variant.GetConfigurationReference()), model_format.TypeName((model_starlark_pb.TargetVariantView{}).Type()), "configurationReference", Text("...")),
		)
	}
	return Concat(description, Styled(RoleDim, ">"))
}

func renderFunction(function model_starlark_pb.FunctionView) Doc {
	return Title(
		function.GetFilename(),
		starlarkOpaque("function "+model_starlark.GetFunctionDisplayName(function)),
	)
}

func (*StarlarkRenderer) renderInt(v []byte) Doc {
	return starlarkLiteral(model_starlark.DecodeInt(v).String())
}

func (sr *StarlarkRenderer) renderTestSuiteTestViews(tests model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.TestSuite_TestNodeView], object.LocalReference]) Doc {
	docs := renderStarlarkViews(sr.Context, sr.TestSuiteTestReader, tests,
		func(test model_core.Message[wellknown.StringValueView, object.LocalReference]) Doc {
			return starlarkString(test.Message.GetValue())
		},
		func(parent model_core.Message[model_starlark_pb.TestSuite_TestNode_ParentView, object.LocalReference]) Doc {
			return starlarkViewReferenceLink(model_core.Nested(parent, parent.Message.GetReference()), model_format.TypeName((model_starlark_pb.TestSuite_TestNode_ParentView{}).Type()), "reference", "more tests")
		},
		"tests",
	)
	return Sequence(Text("["), Text("]"), docs, true, false)
}

func (sr *StarlarkRenderer) renderSelectGroup(group model_core.Message[model_starlark_pb.Select_GroupView, object.LocalReference]) Doc {
	conditions := group.Message.GetConditions()
	if conditions.IsEmpty() {
		if noMatchValue := group.Message.GetNoMatchValue(); noMatchValue.IsSet() {
			// Group consisting of a single value that is not
			// wrapped in a select().
			return sr.ValueView(model_core.Nested(group, group.Message.GetNoMatchValue()))
		}
	}

	entries := make([]Doc, 0, conditions.Len()+1)
	for condition := range conditions.Values() {
		entries = append(
			entries,
			Concat(
				starlarkString(condition.GetConditionIdentifier()),
				Text(": "),
				sr.ValueView(model_core.Nested(group, condition.GetValue())),
			),
		)
	}
	arguments := make([]Doc, 0, 2)
	switch group.Message.WhichNoMatch() {
	case model_starlark_pb.Select_Group_NoMatchValue_case:
		entries = append(
			entries,
			Concat(
				starlarkString("//conditions:default"),
				Text(": "),
				sr.ValueView(model_core.Nested(group, group.Message.GetNoMatchValue())),
			),
		)
		arguments = append(arguments, Sequence(Text("{"), Text("}"), entries, true, false))
	case model_starlark_pb.Select_Group_NoMatchError_case:
		arguments = append(
			arguments,
			Sequence(Text("{"), Text("}"), entries, true, false),
			starlarkKeywordArgument("no_match_error", starlarkString(group.Message.GetNoMatchError())),
		)
	default:
		arguments = append(arguments, Sequence(Text("{"), Text("}"), entries, true, false))
	}
	return starlarkCall(starlarkCallee("select", ""), arguments)
}

func joinStarlarkSelectGroups(renderedGroups []Doc, operator string) Doc {
	if len(renderedGroups) == 1 {
		return renderedGroups[0]
	}

	// If the operands don't fit on a single line, place each of
	// them on a separate line, wrapped in parentheses.
	parts := []Doc{SoftLine()}
	for i, renderedGroup := range renderedGroups {
		if i > 0 {
			parts = append(parts, Line(), Text(operator+" "))
		}
		parts = append(parts, renderedGroup)
	}
	return Group(
		Concat(
			IfBroken(Text("("), Text("")),
			Nest(Concat(parts...)),
			SoftLine(),
			IfBroken(Text(")"), Text("")),
		),
	)
}

func (sr *StarlarkRenderer) renderStructFieldViews(callee Doc, fields model_core.Message[model_starlark_pb.Struct_FieldsView, object.LocalReference]) Doc {
	keys := fields.Message.GetKeys()
	values := fields.Message.GetValues()
	arguments := make([]Doc, 0, values.Len())
	// Index of the first key whose value has not been rendered.
	keyIndex := 0
	for value := range values.Values() {
		remainingKeys := uint64(keys.Len() - keyIndex)
		switch value.WhichLevel() {
		case model_core_btree_pb.Node_Leaf_case:
			if remainingKeys == 0 {
				return starlarkErrorf("Struct has fewer keys than values")
			}
			arguments = append(arguments, starlarkKeywordArgument(keys.At(keyIndex), sr.ValueView(model_core.Nested(fields, value.GetLeaf()))))
			keyIndex++
		case model_core_btree_pb.Node_Parent_case:
			// Values are stored in a separate object. Display
			// the range of keys whose values are stored there.
			parent := value.GetParent()
			count := parent.GetSummary().GetCount()
			if count == 0 || remainingKeys < count {
				return starlarkErrorf("Struct has fewer keys than values")
			}
			description := "field " + keys.At(keyIndex)
			if count > 1 {
				description = fmt.Sprintf("fields %s to %s", keys.At(keyIndex), keys.At(keyIndex+int(count)-1))
			}
			arguments = append(
				arguments,
				starlarkViewReferenceLink(model_core.Nested(fields, parent.GetReference()), model_format.TypeName((model_starlark_pb.ValueList_ParentView{}).Type()), "reference", description),
			)
			keyIndex += int(count)
		default:
			return starlarkErrorf("Unknown list element level")
		}
	}
	if keyIndex < keys.Len() {
		return starlarkErrorf("Struct has more keys than values")
	}
	return starlarkCall(callee, arguments)
}

func (sr *StarlarkRenderer) renderStruct(structValue model_core.Message[model_starlark_pb.StructView, object.LocalReference]) Doc {
	callee := starlarkCallee("struct", "")
	if properties := structValue.Message.GetProviderInstanceProperties(); properties.IsSet() {
		// Instance of a provider. Use the name of the provider
		// as the name of the function that is called.
		callee = starlarkCallee(starlarkIdentifierName(properties.GetProviderIdentifier()), properties.GetProviderIdentifier())
	}
	return sr.renderStructFieldViews(callee, model_core.Nested(structValue, structValue.Message.GetFields()))
}

func (sr *StarlarkRenderer) renderTargetReference(targetReference model_core.Message[model_starlark_pb.TargetReferenceView, object.LocalReference]) Doc {
	configured := targetReference.Message.GetConfigured()
	if !configured.IsSet() {
		return starlarkOpaque("unconfigured target " + targetReference.Message.GetOriginalLabel())
	}

	open := Styled(RoleDim, "<target "+configured.GetLabel())
	close := Styled(RoleDim, ">")
	if configured.GetProviders().IsEmpty() {
		return Concat(open, close)
	}
	providers := make([]Doc, 0, configured.GetProviders().Len())
	for provider := range configured.GetProviders().Values() {
		providers = append(providers, sr.renderStruct(model_core.Nested(targetReference, provider)))
	}
	return Sequence(
		Concat(open, Text(", providers = [")),
		Concat(Text("]"), close),
		providers,
		true,
		false,
	)
}

func renderToolchainType(toolchainType interface {
	GetToolchainType() string
	GetMandatory() bool
},
) Doc {
	arguments := []Doc{starlarkString(toolchainType.GetToolchainType())}
	if !toolchainType.GetMandatory() {
		arguments = append(arguments, starlarkKeywordArgument("mandatory", starlarkBool(false)))
	}
	return starlarkCall(starlarkCallee("config_common.toolchain_type", ""), arguments)
}

func (sr *StarlarkRenderer) renderTransition(transition model_starlark_pb.TransitionView) Doc {
	switch transition.WhichKind() {
	case model_starlark_pb.Transition_ExecGroup_case:
		var arguments []Doc
		if transition.GetExecGroup() != "" {
			arguments = append(arguments, starlarkString(transition.GetExecGroup()))
		}
		return starlarkCall(starlarkCallee("config.exec", ""), arguments)
	case model_starlark_pb.Transition_None_case:
		return starlarkCall(starlarkCallee("config.none", ""), nil)
	case model_starlark_pb.Transition_Target_case:
		return starlarkCall(starlarkCallee("config.target", ""), nil)
	case model_starlark_pb.Transition_Unconfigured_case:
		return starlarkOpaque("unconfigured transition")
	case model_starlark_pb.Transition_UserDefined_case:
		return sr.renderUserDefinedTransition(transition.GetUserDefined())
	default:
		return starlarkErrorf("Unknown transition kind")
	}
}

// starlarkIdentifierList renders a list of objects that are referenced
// by canonical Starlark identifier, such as the providers that a rule
// provides.
func starlarkIdentifierList(kind string, identifiers []string) Doc {
	elements := make([]Doc, 0, len(identifiers))
	for _, identifier := range identifiers {
		elements = append(elements, starlarkOpaqueIdentifier(kind, identifier))
	}
	return Sequence(Text("["), Text("]"), elements, true, false)
}

// starlarkDefinitionCall renders a call to a function that declares a
// rule, provider, etc. If the canonical identifier under which the
// object is declared is known, it is shown when hovering the name of
// the function.
func starlarkDefinitionCall(function, identifier string, arguments []Doc) Doc {
	return starlarkCall(starlarkCallee(function, identifier), arguments)
}

// renderNamedAttrs renders the attributes of a rule, repository rule,
// subrule or tag class as a dict, as would be passed to the attrs
// argument of rule(), repository_rule(), etc.
func (sr *StarlarkRenderer) renderNamedAttrs(attrs model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.NamedAttrView], object.LocalReference]) Doc {
	entries := make([]Doc, 0, attrs.Message.Len())
	for namedAttr := range attrs.Message.Values() {
		entries = append(
			entries,
			Concat(
				starlarkString(namedAttr.GetName()),
				Text(": "),
				sr.renderAttr(model_core.Nested(attrs, namedAttr.GetAttr())),
			),
		)
	}
	return Sequence(Text("{"), Text("}"), entries, true, false)
}

// getBuildSettingConfigFunction returns the name of the function in
// the "config" module that is used to declare a build setting of a
// given type.
func getBuildSettingConfigFunction(buildSetting model_starlark_pb.BuildSettingView) (string, bool) {
	switch buildSetting.WhichType() {
	case model_starlark_pb.BuildSetting_Bool_case:
		return "bool", true
	case model_starlark_pb.BuildSetting_Int_case:
		return "int", true
	case model_starlark_pb.BuildSetting_LabelList_case:
		return "label_list", true
	case model_starlark_pb.BuildSetting_String__case:
		return "string", true
	case model_starlark_pb.BuildSetting_StringList_case:
		return "string_list", true
	default:
		return "", false
	}
}

func (*StarlarkRenderer) renderBuildSetting(buildSetting model_starlark_pb.BuildSettingView) Doc {
	configFunction, ok := getBuildSettingConfigFunction(buildSetting)
	if !ok {
		return starlarkErrorf("Build setting has unknown type")
	}
	var arguments []Doc
	if buildSetting.GetFlag() {
		arguments = append(arguments, starlarkKeywordArgument("flag", starlarkBool(true)))
	}
	switch buildSetting.WhichType() {
	case model_starlark_pb.BuildSetting_LabelList_case:
		if buildSetting.GetLabelList().GetRepeatable() {
			arguments = append(arguments, starlarkKeywordArgument("repeatable", starlarkBool(true)))
		}
	case model_starlark_pb.BuildSetting_StringList_case:
		if buildSetting.GetStringList().GetRepeatable() {
			arguments = append(arguments, starlarkKeywordArgument("repeatable", starlarkBool(true)))
		}
	}
	return starlarkCall(starlarkCallee("config."+configFunction, ""), arguments)
}

func (sr *StarlarkRenderer) renderModuleExtension(moduleExtension model_core.Message[model_starlark_pb.ModuleExtensionView, object.LocalReference]) Doc {
	var arguments []Doc
	if implementation := moduleExtension.Message.GetImplementation(); implementation.IsSet() {
		arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
	}
	if tagClasses := moduleExtension.Message.GetTagClasses(); !tagClasses.IsEmpty() {
		entries := make([]Doc, 0, tagClasses.Len())
		for namedTagClass := range tagClasses.Values() {
			entries = append(
				entries,
				Concat(
					starlarkString(namedTagClass.GetName()),
					Text(": "),
					sr.renderTagClass(model_core.Nested(moduleExtension, namedTagClass.GetTagClass())),
				),
			)
		}
		arguments = append(arguments, starlarkKeywordArgument("tag_classes", Sequence(Text("{"), Text("}"), entries, true, false)))
	}
	return starlarkDefinitionCall("module_extension", "", arguments)
}

func (*StarlarkRenderer) renderProvider(provider model_core.Message[model_starlark_pb.ProviderView, object.LocalReference]) Doc {
	properties := provider.Message.GetInstanceProperties()
	var arguments []Doc
	if fields := provider.Message.GetFields(); fields.Len() > 0 {
		arguments = append(arguments, starlarkKeywordArgument("fields", starlarkStringList(fields.ToSlice())))
	}
	if initFunction := provider.Message.GetInitFunction(); initFunction.IsSet() {
		arguments = append(arguments, starlarkKeywordArgument("init", renderFunction(initFunction)))
	}

	// The following properties cannot be set through provider() in
	// Bazel. In Bonanza they are used to implement types that Bazel
	// implements natively.
	if computedFields := properties.GetComputedFields(); !computedFields.IsEmpty() {
		entries := make([]Doc, 0, computedFields.Len())
		for computedField := range computedFields.Values() {
			entries = append(
				entries,
				Concat(
					starlarkString(computedField.GetName()),
					Text(": "),
					renderFunction(computedField.GetFunction()),
				),
			)
		}
		arguments = append(arguments, starlarkKeywordArgument("computed_fields", Sequence(Text("{"), Text("}"), entries, true, false)))
	}
	if properties.GetDictLike() {
		arguments = append(arguments, starlarkKeywordArgument("dict_like", starlarkBool(true)))
	}
	if typeName := properties.GetTypeName(); typeName != "" {
		arguments = append(arguments, starlarkKeywordArgument("type_name", starlarkString(typeName)))
	}
	return starlarkDefinitionCall("provider", properties.GetProviderIdentifier(), arguments)
}

func (sr *StarlarkRenderer) renderRepositoryRule(repositoryRule model_core.Message[model_starlark_pb.RepositoryRuleView, object.LocalReference]) Doc {
	switch repositoryRule.Message.WhichKind() {
	case model_starlark_pb.RepositoryRule_Reference_case:
		return starlarkOpaqueIdentifier("repository_rule", repositoryRule.Message.GetReference())
	case model_starlark_pb.RepositoryRule_Definition_case:
		definition := repositoryRule.Message.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		if !definition.GetAttrs().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(repositoryRule, definition.GetAttrs()))))
		}
		return starlarkDefinitionCall("repository_rule", "", arguments)
	default:
		return starlarkOpaque("repository_rule")
	}
}

func (sr *StarlarkRenderer) renderMacro(macro model_core.Message[model_starlark_pb.MacroView, object.LocalReference]) Doc {
	switch macro.Message.WhichKind() {
	case model_starlark_pb.Macro_Reference_case:
		return starlarkOpaqueIdentifier("macro", macro.Message.GetReference())
	case model_starlark_pb.Macro_Definition_case:
		definition := macro.Message.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		if !definition.GetAttrs().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(macro, definition.GetAttrs()))))
		}
		if definition.GetFinalizer() {
			arguments = append(arguments, starlarkKeywordArgument("finalizer", starlarkBool(true)))
		}
		return starlarkCall(starlarkCallee("macro", ""), arguments)
	default:
		return starlarkErrorf("Unknown macro kind")
	}
}

// isAnyProviderSets returns true if a list of provider sets only
// contains a single empty set, meaning it is satisfied by any target.
func isAnyProviderSets(providerSets protorecord.RepeatedMessage[model_starlark_pb.ProviderSetView]) bool {
	return providerSets.Len() == 1 && providerSets.At(0).GetProviderIdentifiers().Len() == 0
}

// renderProviderSets renders a list of provider sets, as accepted by
// attr.label(providers = ...) and aspect(required_providers = ...), in
// normal form.
func renderProviderSets(providerSets protorecord.RepeatedMessage[model_starlark_pb.ProviderSetView]) Doc {
	elements := make([]Doc, 0, providerSets.Len())
	for providerSet := range providerSets.Values() {
		elements = append(elements, starlarkIdentifierList("provider", providerSet.GetProviderIdentifiers().ToSlice()))
	}
	return Sequence(Text("["), Text("]"), elements, true, false)
}

func (sr *StarlarkRenderer) renderAspect(aspect model_core.Message[model_starlark_pb.AspectView, object.LocalReference]) Doc {
	switch aspect.Message.WhichKind() {
	case model_starlark_pb.Aspect_Reference_case:
		return starlarkOpaqueIdentifier("aspect", aspect.Message.GetReference())
	case model_starlark_pb.Aspect_Definition_case:
		definition := aspect.Message.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		if definition.GetApplyToGeneratingRules() {
			arguments = append(arguments, starlarkKeywordArgument("apply_to_generating_rules", starlarkBool(true)))
		}
		if attrAspects := definition.GetAttrAspects(); attrAspects.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("attr_aspects", sr.renderAspectPropagationEdges(attrAspects)))
		}
		if !definition.GetAttrs().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(aspect, definition.GetAttrs()))))
		}
		if !definition.GetExecGroups().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("exec_groups", sr.renderNamedExecGroups(definition.GetExecGroups())))
		}
		if propagationPredicate := definition.GetPropagationPredicate(); propagationPredicate.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("propagation_predicate", renderFunction(propagationPredicate)))
		}
		if definition.GetProvides().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("provides", starlarkIdentifierList("provider", definition.GetProvides().ToSlice())))
		}
		if providerSets := definition.GetRequiredAspectProviders(); !providerSets.IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("required_aspect_providers", renderProviderSets(providerSets)))
		}
		if providerSets := definition.GetRequiredProviders(); !isAnyProviderSets(providerSets) {
			arguments = append(arguments, starlarkKeywordArgument("required_providers", renderProviderSets(providerSets)))
		}
		if definition.GetRequires().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("requires", starlarkIdentifierList("aspect", definition.GetRequires().ToSlice())))
		}
		if definition.GetSubruleIdentifiers().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("subrules", starlarkIdentifierList("subrule", definition.GetSubruleIdentifiers().ToSlice())))
		}
		if toolchainsAspects := definition.GetToolchainsAspects(); toolchainsAspects.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("toolchains_aspects", sr.renderAspectPropagationEdges(toolchainsAspects)))
		}
		return starlarkDefinitionCall("aspect", "", arguments)
	default:
		return starlarkOpaque("aspect")
	}
}

// renderAspectPropagationEdges renders the edges along which an aspect
// propagates in the form in which they are provided to aspect().
func (*StarlarkRenderer) renderAspectPropagationEdges(propagationEdges model_starlark_pb.Aspect_PropagationEdgesView) Doc {
	switch propagationEdges.WhichKind() {
	case model_starlark_pb.Aspect_PropagationEdges_Fixed_case:
		return starlarkStringList(propagationEdges.GetFixed().GetNames().ToSlice())
	case model_starlark_pb.Aspect_PropagationEdges_All_case:
		return starlarkStringList([]string{"*"})
	case model_starlark_pb.Aspect_PropagationEdges_Function_case:
		return renderFunction(propagationEdges.GetFunction())
	default:
		return starlarkOpaque("propagation_edges")
	}
}

// renderNamedExecGroups renders the exec groups of a rule or aspect as
// a dict.
func (sr *StarlarkRenderer) renderNamedExecGroups(namedExecGroups protorecord.RepeatedMessage[model_starlark_pb.NamedExecGroupView]) Doc {
	entries := make([]Doc, 0, namedExecGroups.Len())
	for namedExecGroup := range namedExecGroups.Values() {
		entries = append(
			entries,
			Concat(
				starlarkString(namedExecGroup.GetName()),
				Text(": "),
				sr.renderExecGroup(namedExecGroup.GetExecGroup()),
			),
		)
	}
	return Sequence(Text("{"), Text("}"), entries, true, false)
}

func (sr *StarlarkRenderer) renderRule(rule model_core.Message[model_starlark_pb.RuleView, object.LocalReference]) Doc {
	switch rule.Message.WhichKind() {
	case model_starlark_pb.Rule_Reference_case:
		return starlarkOpaqueIdentifier("rule", rule.Message.GetReference())
	case model_starlark_pb.Rule_Definition_case:
		definition := rule.Message.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		switch definition.GetType() {
		case model_starlark_pb.Rule_Definition_EXECUTABLE:
			arguments = append(arguments, starlarkKeywordArgument("executable", starlarkBool(true)))
		case model_starlark_pb.Rule_Definition_TEST:
			arguments = append(arguments, starlarkKeywordArgument("test", starlarkBool(true)))
		}
		if !definition.GetAttrs().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(rule, definition.GetAttrs()))))
		}
		if buildSetting := definition.GetBuildSetting(); buildSetting.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("build_setting", sr.renderBuildSetting(buildSetting)))
		}
		if cfg := definition.GetCfgTransition(); cfg.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("cfg", sr.renderUserDefinedTransition(cfg)))
		}
		if !definition.GetExecGroups().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("exec_groups", sr.renderNamedExecGroups(definition.GetExecGroups())))
		}
		if initializer := definition.GetInitializer(); initializer.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("initializer", renderFunction(initializer)))
		}
		if definition.GetProvides().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("provides", starlarkIdentifierList("provider", definition.GetProvides().ToSlice())))
		}
		if definition.GetSubruleIdentifiers().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("subrules", starlarkIdentifierList("subrule", definition.GetSubruleIdentifiers().ToSlice())))
		}
		return starlarkDefinitionCall("rule", "", arguments)
	default:
		return starlarkOpaque("rule")
	}
}

func (sr *StarlarkRenderer) renderSubrule(subrule model_core.Message[model_starlark_pb.SubruleView, object.LocalReference]) Doc {
	switch subrule.Message.WhichKind() {
	case model_starlark_pb.Subrule_Reference_case:
		return starlarkOpaqueIdentifier("subrule", subrule.Message.GetReference())
	case model_starlark_pb.Subrule_Definition_case:
		definition := subrule.Message.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		if !definition.GetAttrs().IsEmpty() {
			arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(subrule, definition.GetAttrs()))))
		}
		if definition.GetSubruleIdentifiers().Len() > 0 {
			arguments = append(arguments, starlarkKeywordArgument("subrules", starlarkIdentifierList("subrule", definition.GetSubruleIdentifiers().ToSlice())))
		}
		return starlarkDefinitionCall("subrule", "", arguments)
	default:
		return starlarkOpaque("subrule")
	}
}

func (sr *StarlarkRenderer) renderTagClass(tagClass model_core.Message[model_starlark_pb.TagClassView, object.LocalReference]) Doc {
	var arguments []Doc
	if attrs := tagClass.Message.GetAttrs(); !attrs.IsEmpty() {
		arguments = append(arguments, starlarkKeywordArgument("attrs", sr.renderNamedAttrs(model_core.Nested(tagClass, attrs))))
	}
	return starlarkDefinitionCall("tag_class", "", arguments)
}

func (*StarlarkRenderer) renderUserDefinedTransition(transition model_starlark_pb.Transition_UserDefinedView) Doc {
	switch transition.WhichKind() {
	case model_starlark_pb.Transition_UserDefined_Identifier_case:
		return starlarkOpaqueIdentifier("transition", transition.GetIdentifier())
	case model_starlark_pb.Transition_UserDefined_Definition_case:
		definition := transition.GetDefinition()
		var arguments []Doc
		if implementation := definition.GetImplementation(); implementation.IsSet() {
			arguments = append(arguments, starlarkKeywordArgument("implementation", renderFunction(implementation)))
		}
		arguments = append(
			arguments,
			starlarkKeywordArgument("inputs", starlarkStringList(definition.GetInputs().ToSlice())),
			starlarkKeywordArgument("outputs", starlarkStringList(definition.GetOutputs().ToSlice())),
		)
		return starlarkDefinitionCall("transition", "", arguments)
	default:
		return starlarkOpaque("transition")
	}
}

// renderStarlark renders messages declared in pkg/proto/model/starlark
// using Starlark syntax. It returns nil if the message is not one that
// has a sensible Starlark representation.
func renderStarlark(m model_core.Message[reflection.DynamicMessage, object.LocalReference]) Doc {
	var sr StarlarkRenderer
	switch m.Message.Descriptor().FullName() {
	case model_format.TypeName((model_starlark_pb.AttrView{}).Type()):
		return renderAsView(m, sr.renderAttr)
	case model_format.TypeName((model_starlark_pb.Dict_EntryNodeView{}).Type()):
		return renderAsView(m, sr.renderDictEntry)
	case model_format.TypeName((model_starlark_pb.FileView{}).Type()):
		return renderAsView(m, sr.renderFile)
	case model_format.TypeName((model_starlark_pb.ValueListView{}).Type()):
		return renderAsView(m, sr.renderListElement)
	case model_format.TypeName((model_starlark_pb.Select_GroupView{}).Type()):
		return renderAsView(m, sr.renderSelectGroup)
	case model_format.TypeName((model_starlark_pb.StructView{}).Type()):
		return renderAsView(m, sr.renderStruct)
	case model_format.TypeName((model_starlark_pb.Struct_FieldsView{}).Type()):
		return renderAsView(m, func(view model_core.Message[model_starlark_pb.Struct_FieldsView, object.LocalReference]) Doc {
			return sr.renderStructFieldViews(starlarkCallee("struct", ""), view)
		})
	case model_format.TypeName((model_starlark_pb.ToolchainTypeView{}).Type()):
		return renderAsView(m, func(view model_core.Message[model_starlark_pb.ToolchainTypeView, object.LocalReference]) Doc {
			return renderToolchainType(view.Message)
		})
	case model_format.TypeName((model_starlark_pb.TransitionView{}).Type()):
		return renderAsView(m, func(view model_core.Message[model_starlark_pb.TransitionView, object.LocalReference]) Doc {
			return sr.renderTransition(view.Message)
		})
	case model_format.TypeName((model_starlark_pb.ValueView{}).Type()):
		return renderAsView(m, sr.ValueView)
	default:
		return nil
	}
}

// renderAsView renders a message that is accessed through a
// DynamicMessage using a function that accepts a view of the message.
func renderAsView[TView protorecord.ParsableView[TView]](message model_core.Message[reflection.DynamicMessage, object.LocalReference], render func(model_core.Message[TView, object.LocalReference]) Doc) Doc {
	var zero TView
	view, err := zero.Parse(message.Message.Region(), protorecord.DefaultMaximumDepth, message.OutgoingReferences.GetDegree())
	if err != nil {
		return starlarkErrorf("Invalid Starlark message: %s", err)
	}
	return render(model_core.Nested(message, view))
}
