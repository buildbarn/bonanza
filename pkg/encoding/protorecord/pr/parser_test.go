package pr_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord/pr"

	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Run("Complete", func(t *testing.T) {
		file, err := pr.Parse("example.pr", []byte(`// Example file.
package example.v1;

import "bonanza.build/pkg/proto/model/core/core.pr";
import "google/protobuf/empty.proto";

// A message.
// With two lines of documentation.
message Outer {
  option (core.key_description) = { template: "Has } in a string", nested { a: 1 } };

  // A field.
  repeated string names = 1;
  uint32 count = 2 [features.field_presence = EXPLICIT];
  repeated Outer children = 3;

  oneof level {
    google.protobuf.Empty empty = 4;
    .example.v1.Outer.Inner inner = 5 [(core.object_type) = list.List<Outer>.Element, (foo) = 7];
  }

  message Inner {}

  enum Kind {
    UNKNOWN = 0;
    NEGATIVE = -1;
  }
}

enum TopLevel {
  ZERO = 0; // Trailing comment, not documentation.
}
`))
		require.NoError(t, err)
		require.Equal(t, []string{" Example file."}, file.Doc)
		require.Equal(t, "example.v1", file.Package)
		require.Len(t, file.Imports, 2)
		require.Equal(t, "google/protobuf/empty.proto", file.Imports[1].Path)
		require.Len(t, file.Declarations, 2)

		outer := file.Declarations[0].(*pr.Message)
		require.Equal(t, "Outer", outer.Name)
		require.Equal(t, []string{" A message.", " With two lines of documentation."}, outer.Doc)
		require.Len(t, outer.Elements, 7)

		option := outer.Elements[0].(*pr.Option)
		require.Equal(t, "core.key_description", option.Name.Extension)
		require.Equal(t, pr.ValueKindMessage, option.Value.Kind)
		require.Equal(t, ` template: "Has } in a string", nested { a: 1 } `, option.Value.Text)

		names := outer.Elements[1].(*pr.Field)
		require.True(t, names.Repeated)
		require.Equal(t, "string", names.Type.Name)
		require.Equal(t, int64(1), names.Number)
		require.Equal(t, []string{" A field."}, names.Doc)

		count := outer.Elements[2].(*pr.Field)
		require.Len(t, count.Options, 1)
		require.Equal(t, "features.field_presence", count.Options[0].Name.Builtin)
		require.Equal(t, pr.Value{Position: count.Options[0].Value.Position, Kind: pr.ValueKindIdentifier, Text: "EXPLICIT"}, count.Options[0].Value)

		children := outer.Elements[3].(*pr.Field)
		require.True(t, children.Repeated)
		require.Equal(t, "Outer", children.Type.Name)

		level := outer.Elements[4].(*pr.Oneof)
		require.Len(t, level.Fields, 2)
		require.Equal(t, ".example.v1.Outer.Inner", level.Fields[1].Type.Name)
		require.Len(t, level.Fields[1].Options, 2)
		// Values of options may be type expressions.
		objectType := level.Fields[1].Options[0].Value
		require.Equal(t, pr.ValueKindType, objectType.Kind)
		require.Equal(t, "list.List<Outer>.Element", objectType.Text)
		require.Equal(t, "list.List", objectType.Type.Name)
		require.Len(t, objectType.Type.Arguments, 1)
		require.Equal(t, "Outer", objectType.Type.Arguments[0].Name)
		require.Equal(t, "Element", objectType.Type.Suffix)
		require.Equal(t, pr.ValueKindInteger, level.Fields[1].Options[1].Value.Kind)

		kind := outer.Elements[6].(*pr.Enum)
		require.Equal(t, int64(-1), kind.Values[1].Number)

		topLevel := file.Declarations[1].(*pr.Enum)
		require.Nil(t, topLevel.Values[0].Doc)
	})

	t.Run("Templates", func(t *testing.T) {
		file, err := pr.Parse("example.pr", []byte(`package example.v1;

message Node<TLeaf, TSummary> {
  repeated Pair<TLeaf, .example.v1.Pair<TSummary, TLeaf>> by_name = 1;
}

alias ValueList = btree.Node<Value, ValueListSummary>.Parent;
`))
		require.NoError(t, err)
		require.Len(t, file.Declarations, 2)

		btree := file.Declarations[0].(*pr.Message)
		require.Len(t, btree.TypeParameters, 2)
		require.Equal(t, "TSummary", btree.TypeParameters[1].Name)
		byName := btree.Elements[0].(*pr.Field)
		require.Equal(t, "Pair<TLeaf, .example.v1.Pair<TSummary, TLeaf>>", byName.Type.String())
		require.Equal(t, ".example.v1.Pair", byName.Type.Arguments[1].Name)

		alias := file.Declarations[1].(*pr.Alias)
		require.Equal(t, "ValueList", alias.Name)
		require.Equal(t, "btree.Node", alias.Type.Name)
		require.Len(t, alias.Type.Arguments, 2)
		require.Equal(t, "Parent", alias.Type.Suffix)
	})

	t.Run("NestedAliases", func(t *testing.T) {
		file, err := pr.Parse("example.pr", []byte(`package example.v1;

message Graphlet {
  // Evaluations of the graphlet.
  alias Evaluations<T> = List<T>;

  Evaluations<Graphlet> evaluations = 1;
}
`))
		require.NoError(t, err)
		require.Len(t, file.Declarations, 1)

		graphlet := file.Declarations[0].(*pr.Message)
		require.Len(t, graphlet.Elements, 2)
		alias := graphlet.Elements[0].(*pr.Alias)
		require.Equal(t, "Evaluations", alias.Name)
		require.Equal(t, []string{" Evaluations of the graphlet."}, alias.Doc)
		require.Len(t, alias.TypeParameters, 1)
		require.Equal(t, "List<T>", alias.Type.String())
		field := graphlet.Elements[1].(*pr.Field)
		require.Equal(t, "Evaluations<Graphlet>", field.Type.String())
	})

	t.Run("Links", func(t *testing.T) {
		file, err := pr.Parse("example.pr", []byte(`package example.v1;

// A link to another object.
link Reference;

message Outer {
  link Nested;

  Reference reference = 1;
}
`))
		require.NoError(t, err)
		require.Len(t, file.Declarations, 2)

		link := file.Declarations[0].(*pr.Link)
		require.Equal(t, "Reference", link.Name)
		require.Equal(t, []string{" A link to another object."}, link.Doc)
		outer := file.Declarations[1].(*pr.Message)
		require.Len(t, outer.Elements, 2)
		require.Equal(t, "Nested", outer.Elements[0].(*pr.Link).Name)
	})

	t.Run("Extend", func(t *testing.T) {
		file, err := pr.Parse("example.pr", []byte(`package example.v1;

// Options of fields.
extend google.protobuf.FieldOptions {
  // The type of the referenced object.
  bonanza.encoding.protorecord.messagetype.Type object_type = 66941;
}
`))
		require.NoError(t, err)
		require.Len(t, file.Declarations, 1)

		extend := file.Declarations[0].(*pr.Extend)
		require.Equal(t, []string{" Options of fields."}, extend.Doc)
		require.Equal(t, "google.protobuf.FieldOptions", extend.Extendee.String())
		require.Len(t, extend.Fields, 1)
		require.Equal(t, "object_type", extend.Fields[0].Name)
		require.Equal(t, int64(66941), extend.Fields[0].Number)
		require.Equal(t, []string{" The type of the referenced object."}, extend.Fields[0].Doc)
	})

	t.Run("Errors", func(t *testing.T) {
		for name, test := range map[string]struct {
			source string
			err    string
		}{
			"MissingPackage":       {"message Foo {}", `example.pr:1:1: expected "package", got "message"`},
			"UnterminatedMessage":  {"package foo;\nmessage Foo {\n", `example.pr:3:1: expected "}", got end of file`},
			"UnterminatedString":   {"package foo;\nimport \"foo;\n", `example.pr:2:8: unterminated string literal`},
			"UnterminatedLiteral":  {"package foo;\nmessage Foo { option (a) = { b: 1 ", `example.pr:2:28: unterminated message literal`},
			"RepeatedOneofMember":  {"package foo;\nmessage Foo { oneof a { repeated string b = 1; } }", `example.pr:2:25: members of oneofs cannot be repeated fields`},
			"MapField":             {"package foo;\nmessage Foo { map<string, string> a = 1; }", `example.pr:2:15: map fields are not supported, as repeated fields of messages sorted by key can be used instead`},
			"UnexpectedCharacter":  {"package foo;\nmessage Foo { string a = 1 @ }", `example.pr:2:28: unexpected character '@'`},
			"TopLevelField":        {"package foo;\nstring a = 1;", `example.pr:2:1: expected message, enum, alias, link or extend declaration, got "string"`},
			"NestedExtend":         {"package foo;\nmessage Foo { extend Bar {} }", `example.pr:2:15: extend blocks can only be declared at the top level of a file`},
			"LinkWithBody":         {"package foo;\nlink Foo {}", `example.pr:2:10: expected ";", got "{"`},
			"MissingFieldNumber":   {"package foo;\nmessage Foo { string a; }", `example.pr:2:23: expected "=", got ";"`},
			"FieldNumberTooLarge":  {"package foo;\nmessage Foo { string a = 99999999999; }", `example.pr:2:26: invalid integer 99999999999`},
			"MissingImportedPath":  {"package foo;\nimport foo;", `example.pr:2:8: expected pathname of imported file, got "foo"`},
			"MissingOptionValue":   {"package foo;\nmessage Foo { option (a) = ; }", `example.pr:2:28: expected option value, got ";"`},
			"EmptyTypeParameters":  {"package foo;\nmessage Foo<> {}", `example.pr:2:13: expected identifier, got ">"`},
			"UnterminatedTypeArgs": {"package foo;\nmessage Foo { Bar<Baz a = 1; }", `example.pr:2:23: expected ">", got "a"`},
			"AliasWithoutType":     {"package foo;\nalias Foo = ;", `example.pr:2:13: expected identifier, got ";"`},
			"MissingClosingParens": {"package foo;\nmessage Foo { option (a = {}; }", `example.pr:2:25: expected ")", got "="`},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := pr.Parse("example.pr", []byte(test.source))
				require.EqualError(t, err, test.err)
			})
		}
	})
}
