package codegen_test

import (
	"fmt"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/pr"
	"bonanza.build/pkg/encoding/protorecord/schema"
	descriptor_pb "bonanza.build/pkg/proto/encoding/protorecord/descriptor"

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/emptypb"
)

// newOptionTypes declares custom options that are used by the tests:
// one in a package of its own, and the options that are declared in
// package bonanza.encoding.protorecord.
func newOptionTypes(t *testing.T) *protoregistry.Types {
	types := &protoregistry.Types{}
	files := &protoregistry.Files{}
	require.NoError(t, files.RegisterFile(descriptorpb.File_google_protobuf_descriptor_proto))
	require.NoError(t, files.RegisterFile(emptypb.File_google_protobuf_empty_proto))
	for _, descriptor := range []*descriptorpb.FileDescriptorProto{
		{
			Name:    proto.String("bonanza.build/pkg/proto/encoding/protorecord/messagetype/messagetype.proto"),
			Package: proto.String("bonanza.encoding.protorecord.messagetype"),
			Syntax:  proto.String("proto3"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Type"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("package"),
					Number:   proto.Int32(1),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					JsonName: proto.String("package"),
				}, {
					Name:     proto.String("messages"),
					Number:   proto.Int32(2),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".bonanza.encoding.protorecord.messagetype.Type.Message"),
					JsonName: proto.String("messages"),
				}},
				NestedType: []*descriptorpb.DescriptorProto{{
					Name: proto.String("Message"),
					Field: []*descriptorpb.FieldDescriptorProto{{
						Name:     proto.String("name"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("name"),
					}, {
						Name:     proto.String("arguments"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".bonanza.encoding.protorecord.messagetype.Type"),
						JsonName: proto.String("arguments"),
					}},
				}},
			}},
		},
		{
			Name:       proto.String("bonanza.build/pkg/proto/encoding/protorecord/protorecord.proto"),
			Package:    proto.String("bonanza.encoding.protorecord"),
			Dependency: []string{"google/protobuf/descriptor.proto", "google/protobuf/empty.proto"},
			Syntax:     proto.String("proto3"),
			Extension: []*descriptorpb.FieldDescriptorProto{
				{
					Name:     proto.String("deferred_payload"),
					Number:   proto.Int32(66946),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".google.protobuf.Empty"),
					Extendee: proto.String(".google.protobuf.FieldOptions"),
				},
			},
		},
		{
			Name:       proto.String("example/options.proto"),
			Package:    proto.String("example.options"),
			Dependency: []string{"google/protobuf/descriptor.proto", "bonanza.build/pkg/proto/encoding/protorecord/messagetype/messagetype.proto"},
			Syntax:     proto.String("proto3"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("Description"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name:     proto.String("template"),
					Number:   proto.Int32(1),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
					JsonName: proto.String("template"),
				}, {
					Name:     proto.String("format"),
					Number:   proto.Int32(2),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".bonanza.encoding.protorecord.messagetype.Type"),
					JsonName: proto.String("format"),
				}, {
					Name:     proto.String("formats"),
					Number:   proto.Int32(3),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".bonanza.encoding.protorecord.messagetype.Type"),
					JsonName: proto.String("formats"),
				}},
			}},
			Extension: []*descriptorpb.FieldDescriptorProto{
				{
					Name:     proto.String("field_description"),
					Number:   proto.Int32(60000),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".example.options.Description"),
					Extendee: proto.String(".google.protobuf.FieldOptions"),
				},
				{
					Name:     proto.String("message_description"),
					Number:   proto.Int32(60001),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".example.options.Description"),
					Extendee: proto.String(".google.protobuf.MessageOptions"),
				},
				{
					Name:     proto.String("field_type"),
					Number:   proto.Int32(60002),
					Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
					Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
					TypeName: proto.String(".bonanza.encoding.protorecord.messagetype.Type"),
					Extendee: proto.String(".google.protobuf.FieldOptions"),
				},
			},
		},
	} {
		file, err := protodesc.NewFile(descriptor, files)
		require.NoError(t, err)
		require.NoError(t, files.RegisterFile(file))
		extensions := file.Extensions()
		for i := range extensions.Len() {
			require.NoError(t, types.RegisterExtension(dynamicpb.NewExtensionType(extensions.Get(i))))
		}
	}
	return types
}

func convert(t *testing.T, frontend *codegen.PrFrontend, filePath, source string, imports map[string]*schema.File) (*schema.File, error) {
	syntax, err := pr.Parse(filePath, []byte(source))
	require.NoError(t, err)
	return frontend.ConvertFile(syntax, filePath, protogen.GoImportPath("example.com/"+syntax.Package), imports)
}

// typeString returns the canonical string form of a value of type
// bonanza.encoding.protorecord.messagetype.Type that is stored in a
// dynamic message.
func typeString(v protoreflect.Value) string {
	m := v.Message()
	if parameter := m.Descriptor().Fields().ByName("parameter"); parameter != nil && m.Has(parameter) {
		return fmt.Sprintf("$%d", m.Get(parameter).Uint())
	}
	name := m.Get(m.Descriptor().Fields().ByName("package")).String()
	messages := m.Get(m.Descriptor().Fields().ByName("messages")).List()
	for i := range messages.Len() {
		message := messages.Get(i).Message()
		name += "." + message.Get(message.Descriptor().Fields().ByName("name")).String()
		if arguments := message.Get(message.Descriptor().Fields().ByName("arguments")).List(); arguments.Len() > 0 {
			name += "<"
			for j := range arguments.Len() {
				if j > 0 {
					name += ","
				}
				name += typeString(arguments.Get(j))
			}
			name += ">"
		}
	}
	return name
}

func TestPrFrontend(t *testing.T) {
	frontend := codegen.NewPrFrontend(newOptionTypes(t))

	common, err := convert(t, frontend, "example/common.pr", `
package example.common;

message Thing {}
`, nil)
	require.NoError(t, err)

	t.Run("Complete", func(t *testing.T) {
		file, err := convert(t, frontend, "example/v1/v1.pr", `
package example.v1;

import "example/common.pr";

message Outer {
  option (options.message_description) = {
    template: "outer"
    format: Inner
    formats: [Outer, .example.common.Thing]
  };

  repeated common.Thing things = 1;
  uint32 count = 2 [features.field_presence = EXPLICIT];
  uint32 implicit_count = 3;
  repeated Inner inners = 4;
  bytes payload = 5 [(bonanza.encoding.protorecord.deferred_payload) = {}];
  string descriptor = 6 [(.example.options.field_description) = { template: "x" }];
  Kind kind = 7;

  oneof level {
    Inner inner = 8;
    string name = 9;
  }

  message Inner {}

  enum Kind {
    UNKNOWN = 0;
    KNOWN = 1;
  }
}

link Link;
`, map[string]*schema.File{"example/common.pr": common})
		require.NoError(t, err)

		require.Equal(t, "example.v1", file.Package)
		require.Equal(t, "example/v1/v1", file.GeneratedFilenamePrefix)
		require.Equal(t, protogen.GoPackageName("example.v1"), file.GoPackageName)
		require.Equal(t, []*schema.File{common}, file.Imports)
		require.Len(t, file.Messages, 2)

		outer := file.Messages[0]
		require.Equal(t, "example.v1.Outer", outer.FullName)
		require.Equal(t, "Outer", outer.GoIdent.GoName)
		require.Len(t, outer.Options, 1)
		require.Equal(t, "example.options.message_description", outer.Options[0].Name)
		description := outer.Options[0].Value
		descriptionFields := description.Descriptor().Fields()
		require.Equal(t, "outer", description.Get(descriptionFields.ByName("template")).String())
		formatName := typeString
		require.Equal(t, "example.v1.Outer.Inner", formatName(description.Get(descriptionFields.ByName("format"))))
		formats := description.Get(descriptionFields.ByName("formats")).List()
		require.Equal(t, 2, formats.Len())
		require.Equal(t, "example.v1.Outer", formatName(formats.Get(0)))
		require.Equal(t, "example.common.Thing", formatName(formats.Get(1)))

		require.Len(t, outer.Messages, 1)
		inner := outer.Messages[0]
		require.Equal(t, "example.v1.Outer.Inner", inner.FullName)
		require.Equal(t, "Outer_Inner", inner.GoIdent.GoName)

		require.Len(t, outer.Enums, 1)
		require.Equal(t, "Outer_Kind", outer.Enums[0].GoIdent.GoName)
		require.Equal(t, "Outer_KNOWN", outer.Enums[0].Values[1].GoIdent.GoName)

		fields := outer.Fields
		require.Len(t, fields, 9)
		require.True(t, fields[0].IsList)
		require.False(t, fields[0].HasPresence)
		require.Equal(t, common.Messages[0], fields[0].Message)
		require.True(t, fields[1].HasPresence)
		require.False(t, fields[2].HasPresence)
		require.Equal(t, "implicitCount", fields[2].JSONName)
		require.Equal(t, "ImplicitCount", fields[2].GoName)
		require.True(t, fields[3].IsList)
		require.Equal(t, inner, fields[3].Message)
		require.True(t, fields[4].DeferredPayload)
		require.Empty(t, fields[4].Options)
		require.Equal(t, "Descriptor_", fields[5].GoName)
		require.Len(t, fields[5].Options, 1)
		require.Equal(t, "example.options.field_description", fields[5].Options[0].Name)
		require.Equal(t, outer.Enums[0], fields[6].Enum)

		require.Len(t, outer.Oneofs, 1)
		require.Equal(t, "Level", outer.Oneofs[0].GoName)
		require.Equal(t, []*schema.Field{fields[7], fields[8]}, outer.Oneofs[0].Fields)
		require.True(t, fields[8].HasPresence)

		require.True(t, file.Messages[1].IsLink)
		require.Empty(t, file.Messages[1].Options)
	})

	t.Run("Templates", func(t *testing.T) {
		file, err := convert(t, frontend, "example/v1/v1.pr", `package example.v1;

message Pair<TFirst, TSecond> {
  TFirst first = 1;
  TSecond second = 2;
}

message Tree<TLeaf> {
  message Parent {
    option (options.message_description) = {
      format: Tree<TLeaf>
      formats: [TLeaf, Parent, Pair<Leaf, TLeaf>]
    };

    repeated Tree<TLeaf> children = 1;
  }

  // Only depends on the type parameters through its options.
  message Options {
    option (options.message_description) = { format: TLeaf };
  }
  oneof level {
    TLeaf leaf = 1;
    Parent parent = 2;
  }
  repeated Parent parents = 3;
}

alias StringTree = Tree<Leaf>;

message Leaf {}

message Container {
  option (options.message_description) = {
    format: StringTree.Parent
    formats: [Pair<Leaf, Tree<Leaf>>, .example.v1.Tree<.example.v1.Leaf>, Leaf]
  };

  StringTree tree = 1;
  StringTree.Parent parent = 2;
  Pair<Leaf, Tree<Leaf>> pair = 3;
}
`, map[string]*schema.File{})
		require.NoError(t, err)

		pair, tree, leaf, container := file.Messages[0], file.Messages[1], file.Messages[2], file.Messages[3]
		require.Len(t, pair.TypeParameters, 2)
		require.Equal(t, pair.TypeParameters[1], pair.Fields[1].TypeParameter)
		require.Nil(t, pair.Fields[1].Message)
		require.Equal(t, protoreflect.MessageKind, pair.Fields[1].Kind)

		// Messages nested in templates share their type
		// parameters. References to them from within the
		// template have the template's type parameters as
		// arguments.
		parent := tree.Messages[0]
		require.Equal(t, "example.v1.Tree.Parent", parent.FullName)
		require.Equal(t, tree, parent.Template())
		parentField := tree.Fields[1]
		require.Equal(t, parent, parentField.Message)
		require.Equal(t, []*schema.TypeExpression{{Parameter: tree.TypeParameters[0]}}, parentField.TypeArguments)
		require.Equal(t, tree, parent.Fields[0].Message)
		require.Equal(t, parentField.TypeArguments, tree.Fields[2].TypeArguments)

		// Aliases are resolved to the type expression they
		// stand for.
		require.Len(t, file.Aliases, 1)
		require.Equal(t, "example.v1.StringTree", file.Aliases[0].FullName)
		leafArguments := []*schema.TypeExpression{{Message: leaf}}
		require.Equal(t, &schema.TypeExpression{Message: tree, Arguments: leafArguments}, file.Aliases[0].Type)
		require.Equal(t, tree, container.Fields[0].Message)
		require.Equal(t, leafArguments, container.Fields[0].TypeArguments)
		require.Equal(t, parent, container.Fields[1].Message)
		require.Equal(t, leafArguments, container.Fields[1].TypeArguments)
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Tree<example.v1.Leaf>>", codegen.TypeExpressionString(container.Fields[2].Type()))
		require.Equal(t, "example.v1.Tree<example.v1.Leaf>.Parent", codegen.TypeExpressionString(container.Fields[1].Type()))

		// Type expressions in option values of templates may
		// refer to type parameters. The resulting values are
		// encoded as bonanza.encoding.protorecord.descriptor.TypeExpression.
		require.Len(t, parent.Options, 1)
		parentDescription := parent.Options[0].Value
		parentFields := parentDescription.Descriptor().Fields()
		require.Equal(t, "example.v1.Tree<$0>", typeString(parentDescription.Get(parentFields.ByName("format"))))
		parentFormats := parentDescription.Get(parentFields.ByName("formats")).List()
		require.Equal(t, 3, parentFormats.Len())
		require.Equal(t, "$0", typeString(parentFormats.Get(0)))
		require.Equal(t, "example.v1.Tree<$0>.Parent", typeString(parentFormats.Get(1)))
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,$0>", typeString(parentFormats.Get(2)))

		encoded, err := codegen.MarshalRecord(parentDescription.Get(parentFields.ByName("format")).Message())
		require.NoError(t, err)
		expression, err := protorecord.Parse[descriptor_pb.TypeExpressionView](encoded, 0)
		require.NoError(t, err)
		require.Equal(t, "example.v1", expression.GetPackage())
		treeMessage := expression.GetMessages().At(0)
		require.Equal(t, "Tree", treeMessage.GetName())
		require.True(t, treeMessage.GetArguments().At(0).HasParameter())
		require.Equal(t, uint32(0), treeMessage.GetArguments().At(0).GetParameter())

		// Type expressions in option values outside of
		// templates may refer to aliases and instances of
		// templates.
		require.Len(t, container.Options, 1)
		description := container.Options[0].Value
		descriptionFields := description.Descriptor().Fields()
		require.Equal(t, "example.v1.Tree<example.v1.Leaf>.Parent", typeString(description.Get(descriptionFields.ByName("format"))))
		formats := description.Get(descriptionFields.ByName("formats")).List()
		require.Equal(t, 3, formats.Len())
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Tree<example.v1.Leaf>>", typeString(formats.Get(0)))
		require.Equal(t, "example.v1.Tree<example.v1.Leaf>", typeString(formats.Get(1)))
		require.Equal(t, "example.v1.Leaf", typeString(formats.Get(2)))
	})

	t.Run("TypeOptions", func(t *testing.T) {
		// Options of type
		// bonanza.encoding.protorecord.messagetype.Type may be
		// assigned a type expression directly, as opposed to a
		// message literal.
		file, err := convert(t, frontend, "example/v1/v1.pr", `package example.v1;

message Tree<TLeaf> {
  Tree<TLeaf> child = 1 [(options.field_type) = Tree<TLeaf>];
  TLeaf leaf = 2 [(options.field_type) = TLeaf];
}

message Leaf {
  Leaf a = 1 [(options.field_type) = Tree<Leaf>];
  Leaf b = 2 [(options.field_type) = Leaf];
  Leaf c = 3 [(options.field_type) = .example.v1.Leaf];
}
`, map[string]*schema.File{})
		require.NoError(t, err)

		tree, leaf := file.Messages[0], file.Messages[1]
		optionType := func(field *schema.Field) protoreflect.Message {
			require.Len(t, field.Options, 1)
			require.Equal(t, "example.options.field_type", field.Options[0].Name)
			return field.Options[0].Value
		}

		// Within templates, the value may refer to type
		// parameters. As the option itself is the type
		// expression, its location is the empty path.
		child := optionType(tree.Fields[0])
		require.Equal(t, "example.v1.Tree<$0>", typeString(protoreflect.ValueOfMessage(child)))
		require.Equal(t, [][]codegen.OptionLocationStep{{}}, codegen.TypeExpressionLocations(child))
		leafType := optionType(tree.Fields[1])
		require.Equal(t, "$0", typeString(protoreflect.ValueOfMessage(leafType)))
		require.Equal(t, [][]codegen.OptionLocationStep{{}}, codegen.TypeExpressionLocations(leafType))

		// Outside of templates, values are concrete types.
		for i, expected := range []string{
			"example.v1.Tree<example.v1.Leaf>",
			"example.v1.Leaf",
			"example.v1.Leaf",
		} {
			value := optionType(leaf.Fields[i])
			require.Equal(t, expected, typeString(protoreflect.ValueOfMessage(value)))
			require.Empty(t, codegen.TypeExpressionLocations(value))
		}
	})

	t.Run("ParameterizedAliases", func(t *testing.T) {
		file, err := convert(t, frontend, "example/v1/v1.pr", `package example.v1;

message Pair<TFirst, TSecond> {
  TFirst first = 1;
  TSecond second = 2;
}

message Wrapper<T> {
  T value = 1;
}

alias WrappedPair<TFirst, TSecond> = Pair<TFirst, Wrapper<TSecond>>;
alias LeafPair<T> = WrappedPair<Leaf, T>;

message Leaf {}

message Container {
  WrappedPair<Leaf, Container> a = 1;
  LeafPair<Container> b = 2;
}
`, map[string]*schema.File{})
		require.NoError(t, err)

		// Aliases refer to their own type parameters.
		require.Len(t, file.Aliases, 2)
		wrappedPair := file.Aliases[0]
		require.Equal(t, "example.v1.Pair<TFirst,example.v1.Wrapper<TSecond>>", codegen.TypeExpressionString(wrappedPair.Type))
		require.Equal(t, wrappedPair, wrappedPair.TypeParameters[1].Alias)
		require.Nil(t, wrappedPair.TypeParameters[1].Template)
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Wrapper<T>>", codegen.TypeExpressionString(file.Aliases[1].Type))

		// Uses of aliases have their type arguments
		// substituted, also if aliases refer to each other.
		container := file.Messages[3]
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Wrapper<example.v1.Container>>", codegen.TypeExpressionString(container.Fields[0].Type()))
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Wrapper<example.v1.Container>>", codegen.TypeExpressionString(container.Fields[1].Type()))
	})

	t.Run("NestedAliases", func(t *testing.T) {
		file, err := convert(t, frontend, "example/v1/v1.pr", `package example.v1;

message Pair<TFirst, TSecond> {
  TFirst first = 1;
  TSecond second = 2;
}

message Leaf {}

message Outer {
  alias Pairs = Pair<Leaf, Inner>;
  alias WrappedPair<T> = Pair<T, Inner>;

  message Inner {
    Pairs a = 1;
  }

  Pairs b = 1;
  WrappedPair<Leaf> c = 2;
}

message Other {
  Outer.Pairs a = 1;
  Outer.WrappedPair<Other> b = 2;
}
`, map[string]*schema.File{})
		require.NoError(t, err)

		// Nested aliases are declared as part of the message
		// in which they are nested, and are named after it.
		outer := file.Messages[2]
		require.Empty(t, file.Aliases)
		require.Len(t, outer.Aliases, 2)
		pairs := outer.Aliases[0]
		require.Equal(t, "example.v1.Outer.Pairs", pairs.FullName)
		require.Equal(t, outer, pairs.Parent)
		require.Equal(t, "Outer_Pairs", pairs.GoIdent.GoName)
		require.Equal(t, outer.Aliases, codegen.AllAliases(file))

		// Names in the type expressions of nested aliases are
		// resolved relative to the message in which they are
		// nested. Nested aliases can be referred to from within
		// the message, and by qualifying them.
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Outer.Inner>", codegen.TypeExpressionString(pairs.Type))
		inner := outer.Messages[0]
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Outer.Inner>", codegen.TypeExpressionString(inner.Fields[0].Type()))
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Outer.Inner>", codegen.TypeExpressionString(outer.Fields[0].Type()))
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Outer.Inner>", codegen.TypeExpressionString(outer.Fields[1].Type()))
		other := file.Messages[3]
		require.Equal(t, "example.v1.Pair<example.v1.Leaf,example.v1.Outer.Inner>", codegen.TypeExpressionString(other.Fields[0].Type()))
		require.Equal(t, "example.v1.Pair<example.v1.Other,example.v1.Outer.Inner>", codegen.TypeExpressionString(other.Fields[1].Type()))

		// Nested aliases declared in imported files can be used
		// as well.
		importer, err := convert(t, frontend, "example/v2/v2.pr", `package example.v2;

import "example/v1/v1.pr";

message Foo {
  example.v1.Outer.WrappedPair<Foo> a = 1;
}
`, map[string]*schema.File{"example/v1/v1.pr": file})
		require.NoError(t, err)
		require.Equal(t, "example.v1.Pair<example.v2.Foo,example.v1.Outer.Inner>", codegen.TypeExpressionString(importer.Messages[0].Fields[0].Type()))
	})

	// Options declared in .pr files must have types declared in
	// .proto files, as their values are parsed using protobuf-go.
	emptyFile := &schema.File{Path: "google/protobuf/empty.proto", Package: "google.protobuf"}
	emptyFile.Messages = []*schema.Message{{
		File:     emptyFile,
		FullName: "google.protobuf.Empty",
		Desc:     (&emptypb.Empty{}).ProtoReflect().Descriptor(),
	}}

	t.Run("Extend", func(t *testing.T) {
		declaring, err := convert(t, frontend, "example/opts/opts.pr", `package example.opts;

import "google/protobuf/empty.proto";

extend google.protobuf.FieldOptions {
  google.protobuf.Empty field_marker = 70000;
}

extend .google.protobuf.MessageOptions {
  google.protobuf.Empty message_marker = 70001;
}

message Foo {
  option (message_marker) = {};

  string a = 1 [(field_marker) = {}];
}
`, map[string]*schema.File{"google/protobuf/empty.proto": emptyFile})
		require.NoError(t, err)

		require.Len(t, declaring.Extensions, 2)
		fieldMarker := declaring.Extensions[0]
		require.Equal(t, "example.opts.field_marker", fieldMarker.FullName)
		require.Equal(t, "E_FieldMarker", fieldMarker.GoIdent.GoName)
		require.Equal(t, "google.protobuf.FieldOptions", fieldMarker.Extendee)
		require.Equal(t, protoreflect.MessageKind, fieldMarker.Kind)
		require.False(t, fieldMarker.IsList)
		require.Equal(t, emptyFile.Messages[0], fieldMarker.Message)
		require.Equal(t, "google.protobuf.MessageOptions", declaring.Extensions[1].Extendee)

		// Options may be set in the file declaring them.
		foo := declaring.Messages[0]
		require.Len(t, foo.Options, 1)
		require.Equal(t, "example.opts.message_marker", foo.Options[0].Name)
		require.Len(t, foo.Fields[0].Options, 1)
		require.Equal(t, "example.opts.field_marker", foo.Fields[0].Options[0].Name)

		// Files importing the file may use them as well.
		importing, err := convert(t, frontend, "example/user/user.pr", `package example.user;

import "example/opts/opts.pr";

message Bar {
  string b = 1 [(opts.field_marker) = {}];
}
`, map[string]*schema.File{"example/opts/opts.pr": declaring})
		require.NoError(t, err)
		require.Equal(t, "example.opts.field_marker", importing.Messages[0].Fields[0].Options[0].Name)
	})

	t.Run("Errors", func(t *testing.T) {
		for name, test := range map[string]struct {
			source string
			err    string
		}{
			"ExtendUnsupportedMessage": {
				"package example.v1;\nextend example.v1.Foo { google.protobuf.Empty a = 70100; }\nmessage Foo {}",
				"example/v1/v1.pr:2:8: only google.protobuf.MessageOptions and google.protobuf.FieldOptions can be extended, not example.v1.Foo",
			},
			"OptionOfScalarType": {
				"package example.v1;\nextend google.protobuf.FieldOptions { string a = 70101; }",
				"example/v1/v1.pr:2:39: unknown type string",
			},
			"OptionOfPrType": {
				"package example.v1;\nextend google.protobuf.FieldOptions { Foo a = 70102; }\nmessage Foo {}",
				"example/v1/v1.pr:2:39: option example.v1.a has type Foo, while the types of options must be messages declared in .proto files",
			},
			"RepeatedOption": {
				"package example.v1;\nimport \"google/protobuf/empty.proto\";\nextend google.protobuf.FieldOptions { repeated google.protobuf.Empty a = 70104; }",
				"example/v1/v1.pr:3:39: option example.v1.a is repeated, while only singular options are supported",
			},
			"OptionNameClash": {
				"package example.v1;\nimport \"google/protobuf/empty.proto\";\nextend google.protobuf.FieldOptions { google.protobuf.Empty Foo = 70103; }\nmessage Foo {}",
				"example/v1/v1.pr:3:39: example.v1.Foo is already declared",
			},
			"UnknownType": {
				"package example.v1;\nmessage Foo { Bar bar = 1; }",
				"example/v1/v1.pr:2:15: unknown type Bar",
			},
			"UnimportedType": {
				"package example.v1;\nmessage Foo { common.Thing thing = 1; }",
				"example/v1/v1.pr:2:15: unknown type common.Thing",
			},
			"DuplicateFieldNumber": {
				"package example.v1;\nmessage Foo { string a = 1; string b = 1; }",
				"example/v1/v1.pr:2:29: message example.v1.Foo already has a field with number 1",
			},
			"FieldNumberTooLarge": {
				"package example.v1;\nmessage Foo { string a = 63; }",
				"example/v1/v1.pr:2:15: field a has number 63, while field numbers must be between 1 and 62",
			},
			"PresenceOnMessageField": {
				"package example.v1;\nmessage Foo { Foo a = 1 [features.field_presence = EXPLICIT]; }",
				"example/v1/v1.pr:2:26: field presence can only be set on singular scalar fields that are not members of oneofs",
			},
			"UnsupportedBuiltinOption": {
				"package example.v1;\nmessage Foo { string a = 1 [deprecated = true]; }",
				"example/v1/v1.pr:2:29: option deprecated is not supported",
			},
			"UnknownOption": {
				"package example.v1;\nmessage Foo { string a = 1 [(foo) = {}]; }",
				"example/v1/v1.pr:2:29: unknown option foo",
			},
			"OptionOnWrongDeclaration": {
				"package example.v1;\nmessage Foo { option (options.field_description) = {}; }",
				"example/v1/v1.pr:2:22: option example.options.field_description extends google.protobuf.FieldOptions, while it is set on a declaration that requires an extension of google.protobuf.MessageOptions",
			},
			"TypeAssignedToNonTypeOption": {
				"package example.v1;\nmessage Foo { string a = 1 [(options.field_description) = Foo]; }",
				"example/v1/v1.pr:2:59: value of option example.options.field_description must be a message literal",
			},
			"IntegerAssignedToTypeOption": {
				"package example.v1;\nmessage Foo { string a = 1 [(options.field_type) = 5]; }",
				"example/v1/v1.pr:2:52: value of option example.options.field_type must be a type or a message literal",
			},
			"UnknownTypeAssignedToTypeOption": {
				"package example.v1;\nmessage Foo { string a = 1 [(options.field_type) = Bar<Foo>]; }",
				"example/v1/v1.pr:2:52: unknown type Bar",
			},
			"InvalidOptionValue": {
				"package example.v1;\nmessage Foo { option (options.message_description) = { foo: 1 }; }",
				"example/v1/v1.pr:2:54: invalid value of option example.options.message_description: unknown field foo of message example.options.Description",
			},
			"UnknownTypeNameInOption": {
				"package example.v1;\nmessage Foo { option (options.message_description) = { format: Bar }; }",
				"example/v1/v1.pr:2:64: unknown type Bar",
			},
			"NonZeroFirstEnumValue": {
				"package example.v1;\nenum Foo { A = 1; }",
				"example/v1/v1.pr:2:1: the first value of enum example.v1.Foo must be zero",
			},
			"DuplicateDeclaration": {
				"package example.v1;\nmessage Foo {}\nenum Foo { A = 0; }",
				"example/v1/v1.pr:3:1: example.v1.Foo is already declared",
			},
			"MissingTypeArguments": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { Pair a = 1; }",
				"example/v1/v1.pr:3:15: template example.v1.Pair requires type arguments",
			},
			"TooFewTypeArguments": {
				"package example.v1;\nmessage Pair<T, U> { T a = 1; }\nmessage Foo { Pair<Foo> a = 1; }",
				"example/v1/v1.pr:3:15: template example.v1.Pair has 2 type parameters, while 1 type arguments are provided",
			},
			"TypeArgumentsOfNonTemplate": {
				"package example.v1;\nmessage Foo { Foo<Foo> a = 1; }",
				"example/v1/v1.pr:2:15: message example.v1.Foo is not a template, meaning it cannot have type arguments",
			},
			"ScalarTypeArgument": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { Pair<string> a = 1; }",
				"example/v1/v1.pr:3:20: unknown type string",
			},
			"NestedTemplate": {
				"package example.v1;\nmessage Pair<T> { T a = 1; message Inner<U> { U b = 1; } }",
				"example/v1/v1.pr:2:28: message example.v1.Pair.Inner is nested in template example.v1.Pair, meaning it cannot declare type parameters of its own",
			},
			"LowerCaseTypeParameter": {
				"package example.v1;\nmessage Pair<t> { t a = 1; }",
				"example/v1/v1.pr:2:14: type parameter t of template example.v1.Pair must start with an upper case letter",
			},
			"LinkInTemplate": {
				"package example.v1;\nmessage Pair<T> { T a = 1; link Reference; }",
				"example/v1/v1.pr:2:28: link example.v1.Pair.Reference cannot be nested in template example.v1.Pair, and needs to be declared outside of it",
			},
			"LinkAsTypeArgument": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nlink Reference;\nmessage Foo { Pair<Reference> a = 1; }",
				"example/v1/v1.pr:4:20: example.v1.Reference is a link, which cannot be used as a type argument",
			},
			"LinkAsAliasTypeArgument": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nalias P<T> = Pair<T>;\nlink Reference;\nmessage Foo { P<Reference> a = 1; }",
				"example/v1/v1.pr:5:17: example.v1.Reference is a link, which cannot be used as a type argument",
			},
			"DuplicateLink": {
				"package example.v1;\nmessage Foo {}\nlink Foo;",
				"example/v1/v1.pr:3:1: example.v1.Foo is already declared",
			},
			"EnumInTemplate": {
				"package example.v1;\nmessage Pair<T> { T a = 1; enum Kind { A = 0; } }",
				"example/v1/v1.pr:2:28: enum example.v1.Pair.Kind cannot be nested in template example.v1.Pair",
			},
			"NestedMessageNotDependingOnTypeParameters": {
				"package example.v1;\nmessage Pair<T> { T a = 1; message Inner { string b = 1; } }",
				"example/v1/v1.pr:2:28: message example.v1.Pair.Inner is nested in template example.v1.Pair, but does not depend on its type parameters",
			},
			"NestedMessageOutsideTemplate": {
				"package example.v1;\nmessage Pair<T> { message Inner { T b = 1; } Inner a = 1; }\nmessage Foo { Pair.Inner a = 1; }",
				"example/v1/v1.pr:3:15: message example.v1.Pair.Inner is nested in template example.v1.Pair, meaning it can only be referred to through an instance of the template",
			},
			"AliasOfPlainMessage": {
				"package example.v1;\nmessage Foo {}\nalias Bar = Foo;",
				"example/v1/v1.pr:3:13: alias example.v1.Bar refers to example.v1.Foo, while aliases can only be declared for instances of templates",
			},
			"AliasInTemplate": {
				"package example.v1;\nmessage Pair<T> { T a = 1; alias Self = Pair<T>; }",
				"example/v1/v1.pr:2:28: alias example.v1.Pair.Self cannot be nested in template example.v1.Pair, and needs to be declared outside of it",
			},
			"AliasInMessageNestedInTemplate": {
				"package example.v1;\nmessage Pair<T> { message Inner { T b = 1; alias Self = Pair<T>; } }",
				"example/v1/v1.pr:2:44: alias example.v1.Pair.Inner.Self cannot be nested in template example.v1.Pair, and needs to be declared outside of it",
			},
			"DuplicateNestedAlias": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { message Bar {} alias Bar = Pair<Foo>; }",
				"example/v1/v1.pr:3:30: example.v1.Foo.Bar is already declared",
			},
			"AliasOfTypeParameter": {
				"package example.v1;\nalias Foo<T> = T;",
				"example/v1/v1.pr:2:16: alias example.v1.Foo refers to type parameter T, while aliases can only be declared for instances of templates",
			},
			"LowerCaseAliasTypeParameter": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nalias Foo<t> = Pair<t>;",
				"example/v1/v1.pr:3:11: type parameter t of alias example.v1.Foo must start with an upper case letter",
			},
			"AliasWithoutTypeArguments": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nalias Foo<T> = Pair<T>;\nmessage Bar { Foo a = 1; }",
				"example/v1/v1.pr:4:15: alias example.v1.Foo requires type arguments",
			},
			"WrongAliasTypeArgumentCount": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nalias Foo<T> = Pair<T>;\nmessage Bar { Foo<Bar, Bar> a = 1; }",
				"example/v1/v1.pr:4:15: alias example.v1.Foo has 1 type parameters, while 2 type arguments are provided",
			},
			"AliasCycle": {
				"package example.v1;\nalias A = B;\nalias B = A;",
				"example/v1/v1.pr:2:1: alias example.v1.A refers to itself",
			},
			"TemplateInOption": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { option (options.message_description) = { format: Pair }; }",
				"example/v1/v1.pr:3:64: template example.v1.Pair requires type arguments",
			},
			"TypeParameterInOptionOutsideTemplate": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { option (options.message_description) = { format: T }; }",
				"example/v1/v1.pr:3:64: unknown type T",
			},
			"WrongTypeArgumentCountInOption": {
				"package example.v1;\nmessage Pair<T> { T a = 1; }\nmessage Foo { option (options.message_description) = {\n  format: Pair<Foo, Foo>\n}; }",
				"example/v1/v1.pr:4:11: template example.v1.Pair has 1 type parameters, while 2 type arguments are provided",
			},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := convert(t, frontend, "example/v1/v1.pr", test.source, map[string]*schema.File{"google/protobuf/empty.proto": emptyFile})
				require.Error(t, err)
				require.True(t, strings.HasPrefix(err.Error(), test.err), "Error %q does not start with %q", err, test.err)
			})
		}
	})
}
