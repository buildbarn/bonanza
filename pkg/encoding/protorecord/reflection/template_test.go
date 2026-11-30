package reflection_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"
	testtemplates_pb "bonanza.build/pkg/proto/encoding/protorecord/testtemplates"
	model_format_pb "bonanza.build/pkg/proto/model/format"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	testmessagesPackage  = "bonanza.encoding.protorecord.testmessages"
	testtemplatesPackage = "bonanza.encoding.protorecord.testtemplates"
	scalarsTreeName      = testtemplatesPackage + ".Tree<" + testmessagesPackage + ".Scalars," + testmessagesPackage + ".Annotation>"
)

func fieldByJSONName(t *testing.T, m reflection.MessageDescriptor, name string) reflection.FieldDescriptor {
	field, ok := m.FieldByJSONName(name)
	require.True(t, ok, "message %s has no field %s", m.FullName(), name)
	return field
}

func TestTemplateExpansion(t *testing.T) {
	registry := util.Must(reflection.NewRegistry(testtemplates_pb.TesttemplatesFileDescriptor))

	t.Run("TemplatesNotRegistered", func(t *testing.T) {
		// Templates and messages nested in them can only be
		// used through instances.
		_, ok := registry.FindMessageByName(testtemplatesPackage + ".Tree")
		require.False(t, ok)
		_, ok = registry.FindMessageByName(testtemplatesPackage + ".Tree.Parent")
		require.False(t, ok)
		_, ok = registry.FindMessageByName(testtemplatesPackage + ".Container")
		require.True(t, ok)
	})

	t.Run("Instance", func(t *testing.T) {
		tree, ok := registry.FindMessageByName(scalarsTreeName)
		require.True(t, ok)
		require.Equal(t, scalarsTreeName, tree.FullName())
		require.Equal(t, "Tree<"+testmessagesPackage+".Scalars,"+testmessagesPackage+".Annotation>", tree.Name())
		require.Equal(t, testtemplatesPackage, tree.Package())
		require.Equal(t, 0, tree.TypeParameterCount())

		// Fields whose type is a type parameter refer to the
		// type arguments.
		require.Equal(t, testmessagesPackage+".Scalars", fieldByJSONName(t, tree, "leaf").Message().FullName())
		allLeaves := fieldByJSONName(t, tree, "allLeaves")
		require.True(t, allLeaves.IsList())
		require.Equal(t, testmessagesPackage+".Scalars", allLeaves.Message().FullName())
		leavesByName := fieldByJSONName(t, tree, "leavesByName")
		require.True(t, leavesByName.IsMap())
		require.Equal(t, testmessagesPackage+".Scalars", leavesByName.MapValue().Message().FullName())
		require.Equal(t, reflection.Int64Kind, fieldByJSONName(t, tree, "counts").MapValue().Kind())

		// Messages nested in the instance are instances as well.
		parent := fieldByJSONName(t, tree, "parent").Message()
		require.Equal(t, scalarsTreeName+".Parent", parent.FullName())
		require.Equal(t, "Parent", parent.Name())
		lookedUpParent, ok := registry.FindMessageByName(scalarsTreeName + ".Parent")
		require.True(t, ok)
		require.Equal(t, parent, lookedUpParent)
		require.Equal(t, tree, fieldByJSONName(t, parent, "children").Message())
		require.Equal(t, testmessagesPackage+".Annotation", fieldByJSONName(t, parent, "summary").Message().FullName())
		require.Equal(t, testmessagesPackage+".Link", fieldByJSONName(t, parent, "link").Message().FullName())

		// The types of instances should be identical to the ones
		// returned by the generated views.
		require.Equal(t, protorecord.Marshal(testtemplates_pb.ScalarsTreeView{}.Type()), tree.MarshaledType())
		require.Equal(t, protorecord.Marshal(testtemplates_pb.ScalarsTree_ParentView{}.Type()), parent.MarshaledType())
	})

	t.Run("FieldOfPlainMessage", func(t *testing.T) {
		// Fields of messages that aren't templates may have an
		// instance as their type. These are expanded as well, and
		// yield the same descriptors as lookups by name.
		container, ok := registry.FindMessageByName(testtemplatesPackage + ".Container")
		require.True(t, ok)
		tree, ok := registry.FindMessageByName(scalarsTreeName)
		require.True(t, ok)
		require.Equal(t, tree, fieldByJSONName(t, container, "tree").Message())
		require.Equal(t, scalarsTreeName+".Parent", fieldByJSONName(t, container, "parent").Message().FullName())

		pair := fieldByJSONName(t, container, "pairs").Message()
		require.Equal(t, testtemplatesPackage+".Pair<"+testmessagesPackage+".Scalars,"+scalarsTreeName+">", pair.FullName())
		require.Equal(t, tree, fieldByJSONName(t, pair, "second").Message())

		nestedPair := fieldByJSONName(t, container, "nestedPair").Message()
		innerPair := fieldByJSONName(t, nestedPair, "first").Message()
		require.Equal(t, testtemplatesPackage+".Pair<"+testmessagesPackage+".Annotation,"+testmessagesPackage+".Annotation>", innerPair.FullName())
	})

	t.Run("DynamicMessage", func(t *testing.T) {
		// Instances can be used to access messages dynamically.
		tree, ok := registry.FindMessageByName(scalarsTreeName)
		require.True(t, ok)
		data := protorecord.Marshal(
			(&testtemplates_pb.ScalarsTreeBuilder{}).
				SetParent(
					(&testtemplates_pb.ScalarsTree_ParentBuilder{}).
						AddChildren((&testtemplates_pb.ScalarsTreeBuilder{}).SetLeaf((&testmessages_pb.ScalarsBuilder{}).SetString_("hello").Build()).Build()).
						SetSummary((&testmessages_pb.AnnotationBuilder{}).SetText("summary").Build()).
						Build(),
				).
				Build(),
		)
		m, err := reflection.ParseDynamicMessage(tree, data, 0)
		require.NoError(t, err)
		parent := m.Get(fieldByJSONName(t, tree, "parent")).Message()
		parentDescriptor := parent.Descriptor()
		require.Equal(t, "summary", parent.Get(fieldByJSONName(t, parentDescriptor, "summary")).Message().Get(fieldByJSONName(t, parentDescriptor.Field(1).Message(), "text")).String())
		child := parent.GetList(fieldByJSONName(t, parentDescriptor, "children")).At(0).Message()
		leaf := child.Get(fieldByJSONName(t, tree, "leaf")).Message()
		require.Equal(t, "hello", leaf.Get(fieldByJSONName(t, leaf.Descriptor(), "string")).String())
	})

	t.Run("InvalidNames", func(t *testing.T) {
		for _, name := range []string{
			testtemplatesPackage + ".Tree<" + testmessagesPackage + ".Scalars>",
			testtemplatesPackage + ".Tree<" + testmessagesPackage + ".Scalars," + testmessagesPackage + ".Unknown>",
			testtemplatesPackage + ".Tree<" + testmessagesPackage + ".Scalars," + testmessagesPackage + ".Annotation>.Unknown",
			testtemplatesPackage + ".Tree<" + testmessagesPackage + ".Scalars," + testmessagesPackage + ".Annotation",
			testtemplatesPackage + ".Unknown<" + testmessagesPackage + ".Scalars>",
		} {
			_, ok := registry.FindMessageByName(name)
			require.False(t, ok, name)
		}
	})
}

func TestTemplateOptionExpansion(t *testing.T) {
	// A template having a field with an option holding a
	// bonanza.model.format.Format, whose proto field refers to the
	// type parameter. The type parameter is referred to by index,
	// which is zero, meaning its payload is empty.
	typeParameter := protorecord.AppendRecord(nil, protorecord.RecordFieldBit(3), []int{0}, []protorecord.LinkKind{protorecord.LinkKindNone}, func(dst []byte, _ int) []byte {
		return dst
	})
	formatWithTypeParameter := protorecord.AppendRecord(nil, protorecord.RecordFieldBit(2), []int{len(typeParameter)}, []protorecord.LinkKind{protorecord.LinkKindNone}, func(dst []byte, _ int) []byte {
		return append(dst, typeParameter...)
	})
	data, _, err := codegen.MarshalFileDescriptor(&codegen.FileDescriptorData{
		Package: "example",
		Messages: []codegen.MessageDescriptorData{{
			FullName:           "example.Holder",
			TypeParameterCount: 1,
			Fields: []codegen.FieldDescriptorData{{
				JSONName:        "value",
				Number:          1,
				Kind:            protoreflect.MessageKind,
				IsTypeParameter: true,
				Options: []codegen.OptionData{{
					Name:  "example.format",
					Value: formatWithTypeParameter,
					TypeExpressions: [][]codegen.OptionLocationStep{{
						{Number: 2, Index: 0},
					}},
				}},
			}},
		}},
	})
	require.NoError(t, err)
	file := reflection.NewFileDescriptor(string(data), testmessages_pb.TestmessagesFileDescriptor)
	require.NoError(t, file.Validate())
	registry := util.Must(reflection.NewRegistry(file))

	holder, ok := registry.FindMessageByName("example.Holder<" + testmessagesPackage + ".Scalars>")
	require.True(t, ok)
	value := fieldByJSONName(t, holder, "value")
	require.Equal(t, testmessagesPackage+".Scalars", value.Message().FullName())

	// The type parameter contained in the value of the option
	// should be replaced by the type of the type argument.
	format, ok := reflection.NewOption[model_format_pb.FormatView]("example.format").GetFromField(value)
	require.True(t, ok)
	require.Equal(t, protorecord.Marshal(testmessages_pb.ScalarsView{}.Type()), format.GetProto().Raw())
}
