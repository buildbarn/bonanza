# Design: B-trees as first-class citizens of storage schemas

Status: partially implemented. The compiler, templates, the migration
of all B-trees to the `Node` template and the `Spillable` template
(steps 1 to 4 of the [Migration plan](#migration-plan)) are done. All
callers of `inlinedtree` have been migrated to `Spillable`, the
children of `PathPattern` and the overrides of `PackageGroup` are now
stored in B-trees, and `pkg/model/core/inlinedtree` and
`btree.MaybeMergeNodes()` have been removed, meaning that all B-trees
remain in normal form. Cumulative values are not implemented yet.

## Motivation

Many messages that Bonanza stores in objects contain lists that can
grow without bounds: the elements of Starlark lists and dicts, the
entries of directories, the arguments and environment variables of
commands, the targets of a package, the evaluations stored in a
graphlet, and so on. These lists are stored as B-trees, whose nodes
are spread out across objects that refer to each other.

Before this design was implemented, every one of these B-trees was
written out by hand, both in the `.proto` files and in Go. There were
roughly 45 of them: 30 in `analysis.proto`, 7 in `starlark.proto`, and
the remainder in `command.proto`, `evaluation.proto` and
`filesystem.proto`. Each of them followed the same pattern:

```proto
message List {
  message Element {
    message Parent {
      bonanza.model.core.DecodableReference reference = 1
          [(bonanza.model.core.object_format) = {
            proto_list: {
              package: "bonanza.model.starlark"
              messages: { name: "List" }
              messages: { name: "Element" }
            };
          }];

      uint64 count = 2;
    }

    oneof level {
      Value leaf = 1;
      Parent parent = 2;
    }
  }

  repeated Element elements = 1;
}
```

On the Go side, every B-tree needed the same set of hand-written pieces:

- A node type that embeds the builder of the element, together with the
  information needed to compute parent nodes, as builders can't be read
  back. Examples are `model_starlark.ListElement` (`count`, `isParent`)
  and the `directoryEntry` type in `pkg/model/filesystem` (`info`,
  `escapementLevels`).
- A `btree.ParentNodeComputer` that aggregates the summary of the
  children (e.g., `ComputeListElementParentNode()`), wrapped in
  `btree.Capturing()`.
- A call to `btree.NewHeightAwareBuilder()`, `btree.NewProllyChunkerFactory()`
  and `btree.NewObjectCreatingNodeMerger()`, including an `isParent`
  function.
- A `MessageObjectReader` for the node type, constructed using
  `model_parser.LookupParsedObjectReader()`,
  `model_parser.NewChainedObjectParser()`,
  `model_parser.NewEncodedObjectParser()` and
  `model_parser.NewProtoListObjectParser()`.
- At every place the B-tree is read, a traverser for `btree.AllLeaves()`
  or a comparison function for `btree.Find()` that switches on the
  `level` oneof.
- If the root of the B-tree is part of a message that also contains
  other fields, an `inlinedtree.Candidate` whose `ParentAppender` calls
  `btree.MaybeMergeNodes()`.

This is a lot of boilerplate, and as it is repeated so often, it is
easy to get subtly wrong (e.g., forgetting to account for a parent
node's summary in a lookup). Lists that should be B-trees but aren't
yet tend to be stored using `inlinedtree`, which has the problem that it
spills candidates into objects of their own, potentially creating many
small objects. `PathPattern` is an example of this.

Messages are no longer stored using the Protobuf wire format, but using
our own record layout, with our own code generators
(`protoc-gen-go-view` and `protoc-gen-go-builder`). This put us in a
position to extend the schema language, so that a B-tree can be
declared as easily as a repeated field.

Attempts to do so within the `.proto` syntax showed that it is a poor
fit. Expressing generic types requires placeholder messages carrying
options, instances declared through options, field options carrying
type arguments, and restrictions whose only purpose is to work around
the syntax (see
[Encoding templates as `.proto` options](#encoding-templates-as-proto-options)).
This design therefore introduces a schema language of our own for
storage schemas, `.pr` (see [`pr_schema_language.md`](pr_schema_language.md)),
next to `.proto`, which remains in use for files we don't control and
for messages that are also used as regular Protobuf messages.

## Goals

- Declaring a B-tree in a schema should take a few lines: the type of
  the leaves, and the summary that is stored in parent nodes.
- `pkg/encoding/protorecord` and its code generators should remain
  independent of the object store and the data model. They should not
  know what a B-tree or a reference is.
- The schema should only describe what is stored. How summaries are
  computed is not part of the schema, and remains written in Go.
- The structural code that was written by hand for every
  B-tree (node types holding side-car data, the construction of parent
  messages, traversers, `isParent` functions, readers and
  `object_format` annotations) should be written once.
- It should be possible to binary search the entries of a B-tree node
  by cumulative values (e.g., the index of a list element, or an offset
  within a file), without every B-tree needing its own native
  representation like `FileContentsList`.
- B-tree node types should remain shareable between messages and files.
  `ValueList` is used by `List`, `Depset`, `FilesToRunProvider`,
  `TargetActionDefinition` and more, and `EnvironmentVariableList` by
  both `Command` and `TargetActionDefinition`. Subtrees can only be
  reused if their node types are identical.
- Code generators should not depend on the syntax in which schemas are
  written, so that storage schemas can move from `.proto` to a language
  of our own, one file at a time.
- Files that we don't control (`descriptor.proto` and the well-known
  types), and files containing messages that are also used as regular
  Protobuf messages, should keep being processed by `protoc`, so that
  they are interpreted exactly as they were before.
- Ultimately, it should be possible to remove `pkg/model/core/inlinedtree`.

## Non-goals (for now)

- Changing the B-tree algorithms themselves. The prolly chunker and the
  height-aware builder in `pkg/model/core/btree` are reused as is.
- Backward compatibility of stored data. Migrating a B-tree may change
  its encoding.
- Compatibility of the schema language with `.proto`. It stays close to
  `.proto` where that works well, but doesn't carry over its
  annoyances (see [The schema language](#the-schema-language)).

## Overview

The design consists of the following layers:

```
 .pr files ──► schema language front end ─────┐
                                              ├──► schema IR ──┬──► views, builders,
 .proto files ──► protoc ──► .proto front end ┘   (per file)   │    generic Go types
                    │                                          │
                    │                                          └──► runtime descriptors
                    │                                               (_reflection.pb.go)
                    └──► protoc-gen-go (dual-use .proto files only)
```

1. **A schema intermediate representation (IR)**, produced for every
   schema file, regardless of the language it is written in. Code
   generators and runtime descriptors are derived from it, and
   dependencies between files are resolved through it.
2. **Two front ends.** `.proto` files remain processed by `protoc`, and
   are converted to the IR. Storage schemas can move to a schema
   language of our own, which supports templates natively.
3. **Message templates**, a general purpose feature of the schema
   language and the IR. A message may declare type parameters, and be
   instantiated with type arguments. Templates are lowered to generic Go
   types, meaning that every template is generated once, regardless of
   how many times it is instantiated. Types are named using **type
   expressions**, which have a canonical string form.
4. **Templates for the data model**, declared in schemas owned by the
   model layer: `Node`, the node type of a B-tree, and `Spillable`, a
   field that is either stored inline or in an object containing a
   message of the same type as the one containing the field (not
   implemented yet).
   Together with the `object_type` option, whose value is a type
   expression, this is all that is needed to describe B-trees in
   schemas.
5. **Go support** in `pkg/model/core/btree`:
   - As templates are lowered to generic Go types, B-trees can be
     processed by code that is written once.
   - How summaries are computed is provided by hand-written
     **summarizers**, which take the place of the former hand-written
     `ParentNodeComputer`s.
   - **Cumulative values** are computed when objects are parsed, so
     that B-tree nodes can be binary searched by position (not
     implemented yet).
   - A function for building a message that **fits within a given
     size**, by spilling `Spillable` fields, including fields holding
     the roots of B-trees, replaces `inlinedtree`.

Layer 5 does not depend on the schema syntax. It was nevertheless
implemented after the compiler and templates, so that B-trees only
needed to be migrated once (see [Migration plan](#migration-plan)).

## Schema intermediate representation

### Why an IR

Originally, `protoc-gen-go-view` and `protoc-gen-go-builder` were
`protoc` plugins that received `FileDescriptorProto` messages through
`protogen`, and generated code from them directly. The descriptors that
are embedded
into `_reflection.pb.go` files are a separate, deliberately minimal
representation (see `codegen.FileDescriptorData`): they only contain
what is needed to decode and display messages, such as JSON names,
field numbers, kinds and custom options.

If code generation is driven by `protoc`'s descriptors, a schema
language of our own would either need to produce `FileDescriptorProto`
messages, which can't express templates, or the code generators would
need to support two inputs. Instead, both front ends produce the same
IR, which is what all code generators consume.

### Contents

The IR consists of Go types, declared in package
`pkg/encoding/protorecord/schema`. It only exists in memory while
generating code, and is never serialized. A `schema.File` is a superset
of the runtime descriptors, containing everything the code generators
need:

- The path of the file, its package, the Go package in which code is
  generated, and the files that are imported.
- Messages, including nested ones, with their names, fields, oneofs,
  field presence, options and comments.
- Enums and their values.
- Templates, their type parameters, and aliases (see
  [Message templates](#message-templates)).
- For files that are also compiled by `protoc-gen-go`, the names of the
  Go identifiers it generates, so that views and builders can be
  converted from and to regular messages.

Runtime descriptors are a projection of the IR, computed by `codegen`
(see `codegen.FileDescriptorData`). They support templates, but
otherwise remain as small as they were.

The IR is the contract between the front ends and the code generators.
As all of them are built from the same repository, it doesn't need to
remain stable over time, but it does determine what can be expressed
in either language.

### Dependencies and build rules

`.pr` files are compiled by `cmd/prc`, which is the counterpart of
`protoc` combined with `protoc-gen-go-view` and
`protoc-gen-go-builder`. Imported files may be written in either
language:

- Imported `.pr` files are provided as source files, which `prc`
  parses as well.
- Imported `.proto` files are provided as descriptor sets, as produced
  by `protoc` for Bazel's `proto_library` rules, which `prc` converts
  to the IR using the `.proto` front end.

`.proto` files can't import `.pr` files, as `protoc` doesn't know about
them. This is not a limitation in practice, as the only `.proto` files
are the ones listed in [The `.proto` front end](#the-proto-front-end),
which have no need for the types declared in `.pr` files.

The Bazel rules for `.pr` files are declared in `tools/pr/defs.bzl`.
`pr_library` collects a `.pr` file, the `.pr` files it imports
transitively, and the descriptor sets of all `.proto` files that they
import. `go_pr_library` invokes `prc` to generate views and builders.
The Gazelle extension in `tools/gazelle/pr` generates these targets.

## Front ends

### The `.proto` front end

The `.proto` front end (`codegen/proto_frontend.go`) converts the
`FileDescriptorProto` messages produced by `protoc` to the IR. It is
used both by `protoc-gen-go-view` and `protoc-gen-go-builder`, which
remain `protoc` plugins for `.proto` files, and by `prc` for the
descriptor sets of imported `.proto` files. It supports exactly the
features of `.proto` that were supported before, and rejects anything
else. It is used for:

- **Files we don't control.** `google/protobuf/descriptor.proto`, which
  declares the messages that custom options extend, uses proto2 features
  (e.g., `optional` labels, default values and extension ranges). The
  well-known types are maintained as part of Protobuf. Having `protoc`
  process them means that they are interpreted exactly as they were
  before.
- **Files containing messages that are also used as regular Protobuf
  messages.** `pkg/proto/model/encoding` contains the configuration of
  binary encoders, and `pkg/proto/storage/object` contains
  `ReferenceFormat`, `Namespace` and the messages of the gRPC service of
  the storage layer. These are also compiled by `protoc-gen-go`. Both
  are free of links and have no need for templates.
- **Files declaring custom options**, such as `protorecord.proto` and
  `core.pr` (which declares `object_type`). Options remain
  declared by extending `google.protobuf.MessageOptions` and
  `google.protobuf.FieldOptions`, and can be used from files written in
  either language.
- **Storage schemas that don't need templates.** Schemas such as those
  in `pkg/proto/model/tag` and
  `pkg/proto/model/evaluation/description` have not been converted.
  Converting a file to the schema language is only needed once it uses
  features that `.proto` lacks.

### The schema language

Storage schemas are written in a language of our own, using the file
extension `.pr`. It is specified in
[`pr_schema_language.md`](pr_schema_language.md). As it is only used for
our own files, it can use whatever syntax is most convenient. It stays
close to `.proto` where `.proto` works well, so that it remains familiar
and converting a file is mostly mechanical. It doesn't need to accept
every `.proto` file, nor does it carry over the parts of `.proto` that
are inconvenient:

- **Per-file boilerplate.** `.proto` files start with
  `edition = "2024";`, `option features.field_presence = IMPLICIT;` and
  `option go_package = "..."`. In `.pr` files, implicit presence is the
  default, and the Go package is provided by the build rule.
- **Visibility.** Edition 2024 makes nested messages local to their
  file, requiring `export` on nested messages that are used from other
  files. In `.pr` files, all messages and enums are visible from other
  packages.
- **Options.** In `.proto` files, type names in options are written as
  strings (e.g.,
  `[(bonanza.model.core.object_type) = { package: "..." messages: { name: "..." } }]`).
  In `.pr` files, type expressions are written as types instead (e.g.,
  `[(bonanza.model.core.object_type) = List<Node<TLeaf, TSummary>>]`).
  Most uses of `object_type` disappeared anyway, as they are part of
  the `Node` template.

Other parts, such as imports by pathname, name resolution, and the
syntax for explicit presence, were deliberately kept the same as in
`.proto` (see the "Decisions" section of
[`pr_schema_language.md`](pr_schema_language.md)).

On top of that, the language adds templates, aliases and type
expressions (see [Message templates](#message-templates)). For example:

```
package bonanza.model.starlark;

import "bonanza.build/pkg/proto/model/core/btree/btree.pr";

// Summary of the leaves contained in parent nodes of ValueList.
message ValueListSummary {
  // The total number of leaf elements in the list that is referenced.
  uint64 count = 1;
}

// A list of Starlark values, stored as a B-tree.
alias ValueList = bonanza.model.core.btree.Node<Value, ValueListSummary>;

message Struct {
  message Fields {
    // The names of the fields in the struct, listed in alphabetical
    // order.
    repeated string keys = 1;

    // List of values of the fields, stored in the same order as the
    // keys.
    repeated ValueList values = 2;
  }

  Fields fields = 1;
  Provider.InstanceProperties provider_instance_properties = 2;
}
```

The language has its own parser (`pkg/encoding/protorecord/pr`), whose
syntax tree is converted to the IR by `codegen/pr_frontend.go`. Files
can be converted one at a time, as `.pr` files can import `.proto`
files. Converting a file doesn't change the storage format of its
messages. A formatter has not been written yet. As the IR contains
everything needed to print a file, a formatter could also convert
`.proto` files to the schema language, by printing the IR produced by
the `.proto` front end. The existing schemas were converted using a
one-off script instead.

## Message templates

This section describes features of the schema language and the IR.
Templates are not supported in `.proto` files. Nothing in this section
is specific to B-trees or to the object store.

### Declaring a template

A template is a message that declares one or more type parameters:

```
message Pair<TFirst, TSecond> {
  TFirst first = 1;
  TSecond second = 2;
}
```

Type parameters stand for messages. Scalars can be passed by using a
wrapper message, such as `google.protobuf.StringValue`. Type parameters
may be used as the types of fields, as type arguments, and in type
expressions in option values.

Boxing scalars this way is cheap in the record layout. A wrapper
message holding a non-empty string is stored as a record with a single
field, adding a one-byte presence mask, while one holding an empty
string takes up no space at all. In exchange, generic Go code only has
to deal with views and builders of messages: getters of fields whose
type is a type parameter always return views, and repeated fields whose
type is a type parameter are always stored in the list layout, as
opposed to the packed layout used for most repeated scalars. Supporting
scalar type arguments would require the generated code to abstract over
how values are decoded and which layout is used. As nearly all leaves
of existing B-trees are messages, this is not considered worth it. It
can be added later without affecting how existing templates are
stored.

### Nested declarations

Templates may contain nested messages, which are part of the template
and get copied into every instance. They are needed for templates like
`Node` (see [`Node`](#node)), whose `Parent` message uses one of the
type parameters. They are subject to the following restrictions:

- **Nested messages share the type parameters of the template.** They
  can't declare type parameters of their own. Templates nested inside
  templates would require names like `Node<A,B>.Parent<C>`, while
  there are no use cases for them. The way types are named doesn't
  rule this out: `Type` attaches type arguments to every level of
  nesting separately (see [Type expressions](#type-expressions)), so
  this restriction can be lifted later without changing how types are
  stored.
- **Nested declarations must depend on the type parameters.** A nested
  message depends on the type parameters if one of its fields, or a type
  expression in one of its options, refers to a type parameter, to the
  template itself, or to another nested message that depends on the
  type parameters. As everything nested in a template is copied into
  every instance, a declaration that doesn't depend on the type
  parameters would be duplicated, yielding distinct Go types for what
  is the same message. Such declarations must be moved outside of the
  template. This means that enums can't be nested in templates at all.
- **Nested messages are only accessible through instances.** The nested
  messages of an instance are concrete types (e.g., `ValueList.Parent`,
  known at runtime as `bonanza.model.core.btree.Node<...>.Parent`), while
  those of a template are not.

Templates may themselves be nested in messages that aren't templates.

### Instances and aliases

A template is instantiated by writing a type expression, such as
`Node<Value, ValueListSummary>`. Type expressions can be used wherever
a type is expected: as the types of fields, as type arguments, and in
option values.

Instances don't need to be declared. As templates are lowered to
generic Go types (see [Lowering to Go](#lowering-to-go)), an instance
corresponds to an instantiation of a generic Go type, which is the same
type regardless of the package in which it is used.

To keep schemas and Go code readable, an alias can be declared for an
instance:

```
alias ValueList = bonanza.model.core.btree.Node<Value, ValueListSummary>;
```

An alias is not a type of its own. Writing `ValueList` is equivalent to
writing the type expression, and the alias is lowered to Go type
aliases (e.g., `type ValueListView = model_core_btree_pb.NodeView[ValueView,
ValueListSummaryView]`). It does not affect the name under which the
instance is known in stored data (see
[Canonical names](#canonical-names)).

Aliases may also be nested in messages that are not templates, which
keeps aliases that are only used by a single message next to it. They
are lowered to Go type aliases named like nested messages (e.g.,
`Graphlet_EvaluationsView`).

Aliases may declare type parameters of their own, which can be used in
the type expression:

```
alias SpillableList<TOuter, TElement> =
    Spillable<TOuter, bonanza.encoding.protorecord.list.List<TElement>>;
```

Such an alias must be used with type arguments, and writing
`SpillableList<Graphlet, Evaluations>` is equivalent to writing the
type expression with the type arguments substituted. The type
expression must be an instance of a template, as is the case for
aliases without type parameters. Aliases with type parameters are
lowered to generic Go type aliases (e.g., `type
SpillableListView[TOuter ..., TElement ...] = SpillableView[TOuter,
list.ListView[TElement]]`).

### Type expressions

In the IR and in stored data, types are named using a message declared
in `pkg/proto/encoding/protorecord/messagetype/messagetype.proto`:

```proto
// A type, optionally instantiated with type arguments.
message Type {
  // The name of the package declaring the message.
  string package = 1;

  message Message {
    // The name of the message, relative to the message in which it
    // is nested, if any.
    string name = 1;

    // If the message is a template, the arguments for its type
    // parameters, in the order in which they are declared.
    repeated Type arguments = 2;
  }

  // The message, preceded by the messages in which it is nested, from
  // outermost to innermost.
  repeated Message messages = 2;
}
```

The name of the type is split into the package and one element per
level of nesting, and every list of type arguments is attached to the
template it belongs to. `Node<A,B>.Parent` is thus expressed as
package `bonanza.model.core.btree`, followed by `Node` with two arguments
and `Parent`. Storing the arguments next to the full name of `Parent`
instead (i.e., as `{ name: "bonanza.model.core.btree.Node.Parent",
arguments: [...] }`) would mean that the type expression can't be
converted to its string form without consulting the schema, as it's
not apparent which part of the name refers to the template. Storing the
package separately makes the boundary between the package and the
message explicit as well, which can't be derived from a full name
either.

As every element of `messages` corresponds to exactly one level of
nesting, and only templates have arguments, every type has exactly one
representation. A message that is not an instance, such as
`bonanza.model.starlark.Struct.Fields`, is expressed as a package
followed by the names of the message and the messages enclosing it
(`Struct` and `Fields`). Types are not encoded as compactly as a plain
full name would be, but the record layout is compact enough for this
not to matter.

A type expression has a canonical string form, in which the package
and the names of the messages are separated by dots, and the arguments
of templates are listed between angle brackets, separated by commas,
without any whitespace:

```
bonanza.model.core.btree.Node<bonanza.model.starlark.Value,bonanza.model.starlark.ValueListSummary>.Parent
```

As templates can't be nested in templates, only one message of a type
expression can have arguments in practice. The representation leaves
room for lifting that restriction later.

### Expansion

Some consumers of schemas need instances in expanded form, i.e., as
ordinary messages in which type parameters have been replaced by type
arguments. Examples are `reflection.Registry` (see
[Runtime descriptors and reflection](#runtime-descriptors-and-reflection)),
`bonanza_browser`, and code generators for languages without generics.
Expansion copies the fields and nested messages of the template, and
applies the following substitutions:

- Type parameters are replaced by the corresponding arguments, both in
  the types of fields and in type expressions contained in option
  values.
- References to the template itself, instantiated with its own type
  parameters, are replaced by the instance. This allows templates to be
  recursive, both through fields and through options (e.g., an
  `object_type` referring to a list of nodes of the same B-tree).

Type expressions in option values are found generically, by walking
the values of all options and substituting every value of type
`bonanza.encoding.protorecord.messagetype.Type`. Code that performs expansion
doesn't need to know which option a value belongs to.

`Type` only describes concrete types, which is what is stored in data.
Option values of templates may also refer to type parameters, which
requires an abstract type. This is
`bonanza.encoding.protorecord.descriptor.TypeExpression`, which is
declared next to the schema of descriptors, as descriptors are the only
place where it is stored. Its encoding is identical to that of `Type`,
except for an additional field holding the index of a type parameter.
Type expressions that don't refer to type parameters are therefore
valid `Type` messages, meaning that the option values of templates
are stored with their declared types, in which `Type` values are
replaced by `TypeExpression`s. Options whose type is `Type` itself
(e.g., `object_type`) are replaced as a whole. Expansion replaces every
`TypeExpression` referring to a type parameter by the `Type` of the
corresponding type argument, after which the option value is a valid
concrete value.

The compiler parses option values set in templates against variants of
the descriptors of the options, in which `Type` has the additional
field. These variants are derived mechanically, by copying the files
declaring the options and adding the field to `Type`.

An expanded instance is an ordinary message, meaning that the record
layout and link detection work without changes. The IR itself stores
templates and aliases unexpanded.

### Lowering to Go

Go doesn't support nested type declarations, which is why the code
generators already lower nested messages to top-level types whose names
are derived from the enclosing messages (e.g., `Struct_FieldsView`). Go
does support generics, which allows templates to be lowered without
generating code for every instance:

- Every template is lowered to generic Go types, whose type parameters
  correspond to those of the template. `Node<TLeaf, TSummary>` becomes
  `model_core_btree_pb.NodeView[TLeafView, TSummaryView]` and
  `model_core_btree_pb.NodeBuilder[TLeafView, TSummaryView]`.
- Nested messages of a template are lowered to top-level generic types
  as well, carrying all type parameters of the template:
  `Node<TLeaf, TSummary>.Parent` becomes
  `model_core_btree_pb.Node_ParentView[TLeafView, TSummaryView]`. Nested messages
  are thus no harder to support than separate templates.
- Fields whose type is an instance use the instantiated generic type,
  e.g., `model_core_btree_pb.NodeView[model_starlark_pb.ValueView,
  model_starlark_pb.ValueListSummaryView]`. Instantiations of
  instantiations (e.g., `Spillable<Graphlet, Pair<A, B>>`) map onto
  nested Go instantiations.
- Constants of oneofs are declared once per template (e.g.,
  `model_core_btree_pb.Node_Leaf_case`), meaning that generic code can use
  `WhichLevel()`.

Type parameters of generated Go types are constrained by interfaces
provided by `protorecord` (similar to `protorecord.RepeatedMessageElement`),
which provide what generic views and builders need from the views and
builders of their arguments: constructing views from validated
messages, locating links, and obtaining message types.

`Type()` of a generic view returns a
`bonanza.encoding.protorecord.messagetype.Type` describing the
canonical form of the instance's type expression, which is computed
from the types of its type arguments. For this reason, type parameters
are constrained by `messagetype.TemplateArgument`, which extends
`protorecord.TemplateArgument` with `Type()`. As Go has no storage that is
specific to an instantiation of a generic type, this message either
needs to be constructed on every call, or cached in a map keyed by the
instantiation. It is currently constructed on every call. Views provide
`Type()` instead of a method returning a string, so that callers can
see that it is not necessarily cheap. `messagetype.TypeView.String()`
returns the canonical string form, which is also what
`messagetype.Name()` returns.

### Canonical names

Messages are identified by name in stored data. The most important
example is the `type` field of `TopLevelAny`, which is stored as part of
`TopLevelAny` messages (and thereby part of evaluation keys, whose
references are hashes) and in actions sent to workers. If the same
type could be named in more than one way, values that should be equal
would hash differently. Every instance therefore has exactly one name
by which it is known at runtime: the canonical form of its type
expression.

- `Type()` of the views and builders of an instance returns the
  canonical form of its type expression, not its alias. This means
  that `list_pb.ListView[...]{}.Type()` yields the canonical form
  automatically.
- Type expressions in option values are stored in the IR in resolved
  form, never mentioning aliases.
- Nested messages of instances are named by appending the names of
  the nested messages to the type expression of the instance.

### Runtime descriptors and reflection

Runtime descriptors describe templates, as opposed to describing
instances:

- `MessageRecord` holds the number of type parameters of templates.
  Type parameters are referred to by index, as their names are only
  needed when compiling schemas.
- Fields of templates whose type is a type parameter hold its index.
- Fields whose type is an instance refer to the template (or the
  message nested in it) in the same way as other fields, together with
  references to the type arguments. Like the types of fields, type
  arguments are referenced by file and index, as opposed to by name.
  Expanding instances therefore only requires descriptors, and not a
  registry.
- Values of options set on templates hold `TypeExpression`s (see
  [Expansion](#expansion)). The locations of the ones that refer to
  type parameters are stored next to the value, as values of options
  can't be traversed without their schemas.

Templates and messages nested in them can't be used directly, and are
therefore not registered by `reflection.Registry` under their own
names. Instances are expanded on demand, by creating a descriptor of a
synthetic file containing the instance and the messages nested in it,
in which type parameters have been replaced by type arguments.
Expansions are cached process-wide, as descriptors are generated at
compile time and shared by all registries. Expansion takes place
either when `FieldDescriptor.Message()` is called on a field whose type
is an instance, or when `Registry.FindMessageByName()` is called with
the canonical form of a type expression. This means that
`bonanza_browser` and `model_core.NewDynamicMessageUnmarshalerFromName()` can process
instances of templates whose arguments are known to the registry.

Aliases are not recorded in descriptors yet, meaning that tools display
instances using the canonical form of their types.

## A generics-aware `object_type`

The type of the message contained in a referenced object is declared
using the `object_type` field option, whose value is a
`bonanza.encoding.protorecord.messagetype.Type`. In `.pr` files it is
written as a type expression:

```
bonanza.model.core.DecodableReference reference = 1
    [(bonanza.model.core.object_type) = bonanza.encoding.protorecord.list.List<Element>];
```

Every object contains a single message. Payloads containing a list of
messages contain a message of type
`bonanza.encoding.protorecord.list.List<T>`, whose only field holds the
elements. Chunks of files contain a `google.protobuf.BytesValue`. As a
record containing a single field doesn't store the offsets of its
fields, this only adds a single byte (the presence mask) to every
chunk.

The same message is used to describe types in stored data, such as the
`type` field of `TopLevelAny` and the `action_type` field of actions
using the "executewithstorage" protocol.

As `Type` is declared by `protorecord`, expansion substitutes type
parameters in `object_type` options without knowing about them.

Most Go code compares types using their canonical string form (e.g.,
when selecting the computer function for an evaluation key). Where a
comparable value holding the message is needed (e.g., the type of the
action of `executewithstorage.Action`),
`protorecord.Key[messagetype.TypeView]` is used. A key holds the
marshaled form of a message as a string. As the encoding of messages is
canonical, keys are equal if and only if the messages are. Only messages
without links and without fields unknown to the schema can be converted
to keys: `protorecord.Built` tracks this using a flag that propagates from
fields to the messages containing them, and views provide
`HasUnknownFields()`.

`bonanza_browser` identifies the type of an object by the canonical
string form of its type, which it resolves through the registry.
References to objects whose type is unknown (e.g., those contained in
a `bonanza.model.core.Opaque`) are displayed in raw form.

This change is independent of templates. As a first step, `Type` only
held the full name of a message, and the `object_format` option (whose
value was a message with a oneof containing either a `Type` or a
marker for raw data) was changed to use it. The package, the list of
messages and type arguments were added together with templates. Once
all objects contained a single message, `object_format` was replaced
by `object_type`.

## B-trees and spillable messages as templates

### `Node`

The node type of B-trees is declared once, in a schema owned by the
model layer:

```
package bonanza.model.core.btree;

message Node<TLeaf, TSummary> {
  message Parent {
    // Reference to an object containing the children of this node.
    bonanza.model.core.DecodableReference reference = 1 [
      (bonanza.model.core.object_type) = bonanza.encoding.protorecord.list.List<Node<TLeaf, TSummary>>
    ];

    // Summary of the leaves contained in the children.
    TSummary summary = 2;
  }

  oneof level {
    // A leaf of the B-tree.
    TLeaf leaf = 1;

    // A reference to an object containing additional nodes.
    Parent parent = 2;
  }
}
```

B-trees are then declared by instantiating the template, typically
through an alias, as shown in [The schema language](#the-schema-language). As every field
that refers to `ValueList` uses the same node type, subtrees can be
shared between `List`, `Struct`, `Depset`, `FilesToRunProvider` and
`TargetActionDefinition`.

Some details:

- **B-trees without a summary** pass `google.protobuf.Empty` as
  `TSummary`. As builders leave the field unset, this costs nothing.
- **Leaves of multiple kinds** are passed as a message containing a
  oneof (e.g., `DirectoryLeaf` and `FilePart`). Compared to the
  hand-written B-trees, in which leaf kinds were members of the `level`
  oneof directly, this adds a level of nesting.
- **Scalar leaves** (e.g., the strings of `Command.ArgumentNode` and
  `TestSuite.tests`) are passed using wrapper messages, such as
  `google.protobuf.StringValue`.

The last two changed the encoding of some B-trees slightly, which is
acceptable, as stored data doesn't need to remain compatible.

### Summaries

The `TSummary` message only describes the data that is stored in
parent nodes. It does not declare how that data is computed. Summaries
are computed by Go code, as was the case before, through a summarizer
that is written by hand for every B-tree (see
[Nodes and summarizers](#nodes-and-summarizers)).

B-trees use the following kinds of summaries:

| Summary | Examples |
| --- | --- |
| None | `TargetActionDefinition.ArgsNode`, `Dict.EntryNode`, `Keys`, `QueryTargetList`, `TestSuite.TestNode`, `MacroExpansionContext.Definition.MacroInstanceNode`, `Command.ArgumentNode` |
| First key | `ModuleExtensionRepos.Value.RepoNode`, `ConfiguredTarget.Value.ActionNode`, `BuildSettingOverrideList`, `ConfiguredTarget.Value.OutputNode`, `ModuleExtensionRepoMapping.Value.RepoMappingNode`, `Evaluations` |
| First and last key | `TargetList`, `TargetLabelList` |
| Counts | `ValueList`, `CompiledProgram.FunctionNode` (together with a first key) |
| Counts per kind of leaf, sizes, and maxima with special values | `DirectoryEntry`, `FileContents` |

Most of these could be expressed declaratively (e.g., as reductions
like `count`, `sum` or `first` attached to fields of the summary). This
is deliberately not done:

- The summaries that are hardest to write are the ones a declarative
  language would not cover anyway: `utf8_stat` is combined using
  `utf8stat.Combine()`, and `maximum_symlink_escapement_levels` treats an
  unset value as unbounded. An escape hatch to Go would be needed
  regardless.
- The summaries that are easy to declare are also easy to write in Go.
  Once the structural boilerplate is gone, a summarizer for a count or
  a first key is a few lines.
- It keeps the schema limited to describing what is stored.

### `Spillable`

Fields that are either stored inline or in a separate object (e.g.,
`Graphlet.evaluation_inline` and `Graphlet.evaluation_external`, before
they were converted, and `PackageGroup.Subpackages.overrides_inline` and
`PackageGroup.Subpackages.overrides_external`), and fields holding the
roots of B-trees that may need to be moved out of a message, can be
expressed using a second template, declared in a schema owned by the
model layer:

```
package bonanza.model.core.spill;

message Spillable<TOuter, TInner> {
  oneof location {
    // The value of the field, stored inline.
    TInner inline = 1;

    // Reference to an object containing a message of type TOuter,
    // in which the value of the field is stored inline.
    bonanza.model.core.DecodableReference spilled = 2 [
      (bonanza.model.core.object_type) = TOuter
    ];
  }
}
```

`TOuter` is the message containing the field, and `TInner` is the type
of the field's value. For example:

```
message Graphlet {
  bonanza.model.core.spill.Spillable<Graphlet, Evaluation> evaluation = 1;
  bonanza.model.core.spill.SpillableList<
    Graphlet,
    Evaluations
  > dependency_evaluations = 2;
}
```

The roots of B-trees are stored in repeated fields, which can't be
members of oneofs. Fields holding the root of a B-tree that may need to
be spilled therefore use `List<T>` as the type of the value, where `T`
is the node type of the B-tree. As this is common, `spill.pr` declares
the alias `SpillableList<TOuter, TElement>` for
`Spillable<TOuter, List<TElement>>`. B-trees stored elsewhere, such as
in the leaves of other B-trees, remain plain repeated fields.

A message whose only unbounded field is the root of a single B-tree
doesn't need `Spillable`, as the root of a B-tree is either smaller
than the minimum object size, or consists of a single node. An example
is
`LookupResult.missing_dependencies`.

A field that has no value is left unset. If a `Spillable` is set,
exactly one of its members must be set, meaning that readers reject a
`Spillable` that is set without either `inline` or `spilled` being
set. `Spillable` thus doesn't introduce any additional ways of
encoding a value.

`List<T>` does, as it has explicit presence: an empty list may be
stored, or the field may be left unset. Whether these mean different
things is up to the field, as is the case for any field of type
`List<T>`. Fields holding the roots of B-trees only use `List<T>`
because repeated fields can't be passed as type arguments. Like plain
repeated fields, they represent an empty list by leaving the field
unset, so that each value has exactly one encoding, which is required
as objects are content addressed.

A spilled field does not refer to an object containing just the
field's value. It refers to an object containing a message of the same
type as the one containing the field, in which the field is stored
inline. This permits multiple spilled fields of a message to be stored
in a single object, instead of each of them being stored in a small
object of its own, which is the main weakness of `inlinedtree`. Objects
containing spilled fields are referred to as *spill objects* below.

Spilling never adds more than one level of indirection:

- A message is either stored with all of its fields inline, or some of
  its `Spillable` fields refer to spill objects.
- In a spill object, the fields that were spilled into it are stored
  inline, and all other fields are left unset. Spill objects thus never
  refer to other spill objects.

One level is always sufficient. Once all `Spillable` fields of a
message are spilled, the message only holds references, and the value
of each field fits in an object of its own. For the roots of B-trees,
this is guaranteed by `FinalizeList()`, which yields roots that are
smaller than the minimum object size. For other values, it is already a
requirement today. Reading a field therefore requires at most one
additional object to be loaded.

Spilling never changes the value of a field. In particular, the root of
a B-tree is moved into the spill object as is. This differs from the
way `inlinedtree` stores the roots of B-trees out of line today, which
is by collapsing them into a single parent node using
`btree.MaybeMergeNodes()`. That adds a parent node that `FinalizeList()`
never produced, meaning that the same list can be stored in two
different shapes. As fields are copied into other messages (e.g., using
`model_core.Patch()`) in the shape they have, equal lists end up being
encoded differently, which prevents objects from being deduplicated and
causes keys containing them to differ. With spilling, B-trees always
remain in normal form.

Nothing in the schema enforces that `TOuter` is the message containing
the field. As the code generators don't know what `Spillable` means,
this is checked by a test in the model layer, which uses
`reflection.Registry` to find all fields whose types are instances of
`Spillable`, and compares `TOuter` against the message containing them.

`Spillable` is used by `spill.Build()` and `spill.Get()` (see
[Fitting messages into objects](#fitting-messages-into-objects)).

## Go code

### Layering

The generated code for `pkg/proto/...` can't depend on
`pkg/model/core/btree`. `btree` itself depends on generated code (its
tests use `model_filesystem_pb`, through `NodeForTesting`), and
depending on `pkg/model/core` from generated code would make every
`pkg/proto` package depend on the object store. Generated code
therefore only consists of views and builders (generic ones in the case
of templates), while all logic lives in `pkg/model/core/btree`.

All B-trees fit the `Node` template, including the ones whose
structure is less regular (see
[B-trees with an irregular structure](#b-trees-with-an-irregular-structure)).
`pkg/model/core/btree` therefore only supports B-trees of this kind. As
all instances of `Node` are instantiations of the same generic Go types
(see [Lowering to Go](#lowering-to-go)), functions in
`pkg/model/core/btree` are generic over the views of the leaves and
summaries, inferring them from their arguments:

```go
func AllLeaves[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TReference any,
](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]],
	root model_core.Message[protorecord.RepeatedMessage[model_core_btree_pb.NodeView[TLeafView, TSummaryView]], TReference],
	errOut *error,
) iter.Seq[model_core.Message[TLeafView, TReference]]
```

### Nodes and summarizers

Nodes under construction no longer need a hand-written type per
B-tree, like `model_starlark.ListElement` (`count`, `isParent`) or
`directoryEntry` in `pkg/model/filesystem` (`info`,
`escapementLevels`) used to be. As builders can't be read back, the
summary of a node is kept next to it, using a single generic type in
`pkg/model/core/btree`:

```go
type Node[
	TLeafView messagetype.TemplateArgument[TLeafView],
	TSummaryView messagetype.TemplateArgument[TSummaryView],
	TSummary any,
] struct {
	protorecord.Built[model_core_btree_pb.NodeView[TLeafView, TSummaryView]]
	Summary TSummary

	isParent bool
}
```

Nodes are created using `NewLeaf()`, or using `NewNodeFromView()` when
copying an existing node. The latter obtains the summary using the
summarizer.

How summaries are computed is provided by a summarizer, written in Go
for every B-tree. It replaces the logic of the former hand-written
`ParentNodeComputer`s, without the plumbing that surrounds it
(capturing objects, constructing `Parent` messages, and adding
references to patchers):

```go
// Summarizer computes the summaries of a B-tree. TSummary is a native
// representation of the summary, chosen by the implementation.
type Summarizer[TLeafView, TSummaryView, TSummary any] interface {
	// Combine the summaries of the children of a parent node.
	// Combining must be associative, as the shape of a B-tree
	// depends on where the chunker places cuts.
	Combine(children []TSummary) (TSummary, error)
	// Convert a summary to the message stored in a parent node.
	Build(TSummary) protorecord.Built[TSummaryView]

	// Read the summary of a leaf, or of a parent node from the
	// message stored in it.
	LeafFromView(TLeafView) (TSummary, error)
	ParentFromView(TSummaryView) (TSummary, error)
}
```

For example, the summarizer of `ValueList` is:

```go
type ValueListSummarizer struct{}

func (ValueListSummarizer) Combine(children []uint64) (uint64, error) {
	count := uint64(0)
	for _, child := range children {
		count = addListElementCounts(count, child)
	}
	return count, nil
}

func (ValueListSummarizer) Build(count uint64) protorecord.Built[model_starlark_pb.ValueListSummaryView] {
	return (&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(count).Build()
}

func (ValueListSummarizer) LeafFromView(model_starlark_pb.ValueView) (uint64, error) {
	return 1, nil
}

func (ValueListSummarizer) ParentFromView(summary model_starlark_pb.ValueListSummaryView) (uint64, error) {
	return summary.GetCount(), nil
}
```

When constructing a B-tree, the summary of a leaf is provided by the
caller when pushing it, as the caller already has the data the summary
is derived from, while builders can't be read back.
`pkg/model/core/btree` provides two summarizers for common cases:
`NoSummarizer`, for B-trees whose summary is `google.protobuf.Empty`,
and `FirstKeySummarizer`, for B-trees whose parent nodes hold the key
of their first leaf.

### Using B-trees

```go
// Reading.
leaves := btree.AllLeaves(ctx, reader, model_core.Nested(list, list.Message.GetElements()), &errIter)
target, err := btree.Find(
	ctx, reader, targets, targetListSummarizer{},
	/* compareLeaf = */ func(leaf model_starlark_pb.TargetView) int { ... },
	/* compareSummary = */ func(s targetListSummary) int { ... },
)

// Writing.
builder := btree.NewBuilder(ctx, btreeOptions, model_starlark.ValueListSummarizer{})
err := builder.PushLeaf(leaf, 1)
root, err := builder.FinalizeList()
```

As before, comparison functions are written in Go. They no longer need
to switch on the `level` oneof, as leaves and summaries of parents are
passed to separate functions. `btree.FindWithPredecessors()` also
reports the summaries of all nodes preceding the leaf, which can be
used to compute its index. Once cumulative values are implemented,
accessors like `At()` and `Len()` for a specific B-tree can become thin
wrappers around `Seek()` (see [Cumulative values](#cumulative-values)),
written next to the summarizer.

`btree.AllLeavesSkippingDuplicateParents()` is a variant of
`AllLeaves()` that only traverses the first occurrence of every parent
object, which is used for depsets.

### Runtime context

Some of the properties of a B-tree can't be derived from the schema,
as they depend on where the B-tree is stored:

- **The encoder.** Objects that are reachable from a `Command` must be
  encoded using the action encoder, as workers can't decode anything
  else. This applies even if the B-tree is constructed as part of an
  analysis object, as is the case for the `env` and
  `output_path_pattern` fields of `TargetActionDefinition`, which get
  copied into `Command` messages.
- **The chunking parameters.** For directories, these are part of the
  data that is exchanged between clients and workers
  (`DirectoryCreationParameters.directories_parameters`), as workers
  need to construct identical B-trees. Objects belonging to actions use
  hardcoded parameters (`chunking.NewParameters(1<<16, 8<<16, ...)`),
  while analysis objects use the parameters provided to the computer.
- **The capturer** that stores created objects.

The builder therefore takes options consisting of these values:

```go
type Options[TMetadata model_core.ReferenceMetadata] struct {
	Capturer           model_core.CreatedObjectCapturer[TMetadata]
	Encoder            model_encoding.DeterministicBinaryEncoder
	ReferenceFormat    object.ReferenceFormat
	ChunkingParameters chunking.Parameters
}
```

As these options don't depend on the operation that is being
performed, the `context.Context` is provided to `btree.NewBuilder()`
separately. It is used until the builder is finalized or discarded.

Similarly, readers depend on the decoder. A reader for any B-tree could
be constructed generically, given a parsed object pool and an encoder,
meaning that the per-type readers in structs like
`analysis.ActionReaders` could be replaced by a single generic
constructor. This has not been implemented yet. Readers are still
constructed per B-tree, using
`model_parser.LookupParsedObjectReader()`,
`model_parser.NewChainedObjectParser()`,
`model_parser.NewEncodedObjectParser()` and
`model_parser.NewProtoObjectParser()` for `list_pb.ListView[...]`.

Whether encoders should be named in the schema (e.g., as *encoding
domains* such as `action`, `analysis` and `directory`) is left as an
open question. As B-trees are shared between domains (e.g., `ValueList`
is used both in analysis objects and in `TargetActionDefinition.inputs`),
the domain would need to be declared on fields, not on instances.

## Cumulative values

This section has not been implemented yet.

### The problem

Summaries stored in parent nodes describe the subtree below the parent
in isolation: the number of elements it contains, or the number of
bytes of file data. Many lookups need the opposite: the position of an
entry relative to the start of the list containing it, so that the
entry containing a given index or offset can be found using a binary
search.

As nodes don't store these values, every lookup by position currently
sums the summaries of the preceding entries, at every level of the
B-tree:

- Indexing Starlark lists and the fields of structs
  (`value_decoding.go` and `struct.go` in `pkg/model/starlark`) loops
  over the entries of each node, subtracting `count` until the
  requested index lies within an entry.
- Looking up the line number of a function (`function.go`) passes a
  callback to `btree.FindWithPredecessors()` that sums
  `function_count` of all preceding entries.
- Reading files works around the issue by having a dedicated native
  representation. `NewFileContentsListObjectParser()` parses objects
  containing `FileContents` messages into a `FileContentsList`, which
  is a slice of `FileContentsEntry` holding cumulative sizes
  (`endBytes`) and the distance to the next entry that may contain a
  hole (`contiguousCount`). As the result is cached in the parsed
  object pool, the conversion is only performed once per object.
  `FileContentsIterator` and `FileReader` then use `sort.Search()`.

This means that lookups by position take time linear in the size of
nodes, unless a B-tree gets its own hand-written equivalent of
`FileContentsList`.

### Option A: storing cumulative values in objects

The most direct solution would be to store cumulative values in the
objects themselves, either in every node (e.g., an `end_count` field
next to `count`), or as an index stored at the end of every object.
This doesn't work well:

- **Objects get larger.** Integers are stored using the fewest bytes
  that hold their value, and a value that is cumulative from the start
  of an object is generally larger than the summary of a single entry.
- **Content-defined chunking.** The prolly chunker decides where to
  place cuts based on hashes of the nodes' contents. It is designed
  such that the position of a cut doesn't depend on where the previous
  cut was placed. If nodes contained values relative to the start of
  their object, their contents, and thus their hashes, would depend on
  the previous cut. Only hashing the part of nodes that doesn't depend
  on their position would be possible, but complicates the chunker.
- **Sizes are needed before positions are known.** The chunker uses the
  sizes of nodes to decide where to place cuts. As the size of an
  integer depends on its value, the size of a node containing a
  cumulative value is only known once the cut preceding it is known.
- **The top level of a B-tree gets moved around.** Roots are embedded
  into other messages: the contents of a subdirectory are embedded
  into the B-tree of its parent directory, `PrependDirectory()` wraps a
  path pattern, elements of Starlark lists are copied into other lists
  and depsets using `EmbedView()`, and spilling moves roots into spill
  objects. Every move would require cumulative values to be
  recomputed, which prevents copying nodes verbatim.
- **Redundant data needs to be validated.** Views reject data that is
  not in canonical form. Cumulative values that are stored would need
  to be checked against the summaries of the entries, which takes
  linear time regardless.

An index stored at the end of every object avoids some of these
problems, as nodes remain unchanged. It still doesn't help roots that
are stored inline, requires validation, and increases the size of
objects, while providing little over option B.

### Option B: computing cumulative values when parsing objects (proposed)

Parsing an object already takes linear time, as views validate the
entire object up front. Computing a prefix sum of the summaries of the
entries in the same pass only adds a constant factor. As parsed
objects are cached in the parsed object pool, this cost is paid once
per object, like it is for `FileContentsList` today.

Not every part of a summary is useful as a cumulative value. Keys,
such as `first_name`, are compared directly, and storing them for
every entry would waste memory. A B-tree that is searched by position
therefore provides an additional, hand-written function that projects
a summary onto a position, and a function for adding positions:

```go
// Positioner derives positions from summaries, so that the entries of
// a B-tree can be found by position using a binary search. Positions
// must not decrease when adding them.
type Positioner[TSummary, TPosition any] interface {
	Position(TSummary) TPosition
	Add(a, b TPosition) TPosition
}
```

For `ValueList`, the position is the number of elements (a `uint64`).
For `FileContents`, it would be a struct holding the number of bytes
and the number of holes. B-trees that aren't searched by position use
an empty struct, meaning that no memory is used.

`pkg/model/core/btree` gains a generic object parser for objects
containing nodes of a B-tree:

```go
// CumulativeList is the parsed form of an object containing nodes of
// a B-tree. In addition to the nodes, it holds positions that are
// cumulative from the start of the object.
type CumulativeList[TView, TPosition any] struct {
	Nodes protorecord.RepeatedMessage[TView]
	// Element i holds the combined positions of Nodes[:i]. It is
	// thus one element longer than Nodes.
	positions []TPosition
}

func NewCumulativeListObjectParser[TReference, ...](
	summarizer Summarizer[TLeafView, TSummaryView, TSummary],
	positioner Positioner[TSummary, TPosition],
) parser.ObjectParser[TReference, CumulativeList[TView, TPosition]]
```

On top of `CumulativeList`, `pkg/model/core/btree` provides functions
for seeking:

```go
// Seek descends into the B-tree, at every level using a binary search
// to find the entry containing the requested position. It returns the
// leaf, and the position at which it starts.
leaf, start, err := btree.Seek(
	ctx, reader, root, model_starlark.ValueListSummarizer{}, valueListPositioner{},
	/* isAfter = */ func(end uint64) bool { return index < end },
)
```

and an iterator that yields leaves starting at a given position, which
is what `FileContentsIterator` implements by hand today. The top level
of a B-tree is not stored in an object of its own, meaning that its
cumulative values are computed every time it is searched. As the top
level is smaller than the minimum object size, this is cheap.

Computing summaries of leaves is simpler when reading than when
writing: views can be read, meaning that `LeafFromView()` can extract
the data it needs from the leaf directly.

### Fitting this into object parsing

Apart from `FileContentsList`, objects are not parsed into native data
structures. Reading an object goes through a chain of object parsers,
which is typically:

1. `model_parser.NewEncodedObjectParser()`, which decodes the object
   (e.g., decrypts and decompresses it).
2. `model_parser.NewProtoObjectParser()` for `list_pb.ListView[...]`,
   which calls `model_core.ViewUnmarshaler.Unmarshal()`. This validates the
   `List<T>` message and every element contained in it, and returns a
   view that refers to the decoded data. The elements are accessed as a
   `protorecord.RepeatedMessage` of views by calling `GetElements()`
   (or by using `model_parser.DereferenceList()`).

The result is cached in the `ParsedObjectPool`, keyed by the reference
and the keys of all parsers in the chain. Views are created on access,
and nothing besides the decoded data is retained.

Cumulative values fit into this chain as a different final parser,
taking the place of `NewProtoObjectParser()`. This is exactly what
`NewFileContentsListObjectParser()` already does: it calls
`Proto.Unmarshal()`, and then derives additional data from the
views. The generic parser can avoid the second pass: validating the
`List<T>` message already parses every element as a view. A variant of
`Unmarshal()` can pass that view on, so that the summary of
the element is extracted and added to the running total while the
element is being validated. Apart from the memory used by the
cumulative values, there is no additional cost.

For this to work well, the following needs to hold:

- **One parser per B-tree.** The pool caches objects per parser chain.
  If some readers of a B-tree used the cumulative parser and others the
  plain list parser, the same object would be decoded, validated and
  cached twice. Readers for B-trees should therefore only be created
  through the generic reader constructor (see
  [Runtime context](#runtime-context)), which always uses the
  cumulative parser.
- **One type for all node lists.** Functions like `btree.AllLeaves()`
  and `btree.Find()` currently take a reader that yields a
  `protorecord.RepeatedMessage`. They should take a reader that yields a
  `CumulativeList` instead, and use its `Nodes` field. For B-trees that
  aren't searched by position, `TPosition` is an empty struct and no
  values are stored, so the same code path is used for all B-trees.
  The top level of a B-tree, which is stored inline and doesn't go
  through a reader, is converted to a `CumulativeList` when it is
  first searched.
- **Accurate accounting in the pool.** `ParsedObjectPool` bounds its
  size using the sizes of the objects, assuming that parsed objects
  take up as much memory as their contents. With cumulative values,
  each entry needs space for a position (e.g., 8 bytes for a count),
  which may exceed the size of the entry itself (e.g., for lists of
  small integers). Object parsers should be able to report the size of
  their result, so that the pool can account for it.

An alternative is to compute cumulative values lazily, the first time
an object is searched, and to store them in the cached `CumulativeList`
(e.g., using `sync.Once`, as cached objects are shared between
goroutines). This saves memory for objects that are only iterated,
such as Starlark lists that are never indexed, but requires a second
pass over the entries, and makes the size of a cached object change
after it has been added to the pool. Computing values while validating
is proposed to start with, as B-trees have to opt in by providing a
positioner anyway.

### Skipping entries

`FileContentsEntry.contiguousCount` permits `FileReader` to skip to the
next entry that may contain a hole when implementing `SEEK_HOLE`. This
can be expressed using cumulative values as well. If the position of
`FileContents` includes the number of holes contained in each entry,
the next entry that contains a hole is the first one whose cumulative
number of holes exceeds that of the current entry, which can also be
found using a binary search. This replaces the boolean `sparse` field
of `FileSummary` by a count.

### Applying this to file contents

As `FileContents` is an instance of `Node` (see
[B-trees with an irregular structure](#b-trees-with-an-irregular-structure)),
it can switch to `CumulativeList` like any other B-tree, removing
`FileContentsList`, `FileContentsEntry`'s cumulative fields and
`NewFileContentsListObjectParser()`. Only its positioner needs to be
written by hand.

## Fitting messages into objects

This section has been implemented, and all callers of `inlinedtree`
have been migrated. `inlinedtree.Build()` was used for two purposes:

1. Deciding whether the root of a B-tree is inlined into the parent
   message, or collapsed into a single parent node that refers to an
   object containing the root (through `btree.MaybeMergeNodes()`).
2. Deciding whether a singular message field is inlined, or stored in
   a separate object.

Both are taken over by spilling `Spillable` fields. Collapsing the
roots of B-trees is no longer needed, meaning that `MaybeMergeNodes()`
has been removed as well.

### Building

`pkg/model/core/spill` provides a function for building a message
containing `Spillable` fields. As builders can't be read back, the
values of the `Spillable` fields are provided separately, together with
the generated setters of the fields:

```go
graphlet, err := spill.Build(
	ctx,
	spillOptions,
	// The message, with all fields that are not spillable set.
	model_core.NewPatchedMessage(&model_evaluation_pb.GraphletBuilder{}, patcher),
	spill.NewField((*model_evaluation_pb.GraphletBuilder).SetEvaluation, evaluation),
	spill.NewListField((*model_evaluation_pb.GraphletBuilder).SetDependencyEvaluations, dependencyEvaluations),
)
```

`spill.NewField()` takes the generated setter of a field, followed by
its value, mirroring a call to the setter. Fields may be provided in
any order: `spill.Build()` determines the number of each field using
`protorecord.FieldNumberForSetter()`, which calls the setter on an
empty builder and inspects the record header, and sorts the fields by
number, so that their order can't affect how they are placed in spill
objects. The value is provided as a
`model_core.PatchedMessage` of a `protorecord.Built`, meaning that its
size is known without marshaling it. The type of the setter permits
`TOuter` and `TInner` to be inferred, and as the builder's `Build()`
method yields a view of type `TOuter`, the compiler checks that `TOuter`
is the message containing the field. This permits both members of the
`oneof` to be constructed without reflection, and without the code
generators providing anything specific to spilling. If the value is not
set, the field is left unset.

`spill.NewListField()` is used for fields holding the root of a B-tree,
whose type is `SpillableList<TOuter, TElement>`. It takes the nodes
of the root, and wraps them in a `List`. If there are no nodes, the
field is left unset, so that empty B-trees are always encoded the same
way.

Ownership of the message is transferred to `spill.Build()`, which
returns it with the `Spillable` fields set. The options provided to it
contain the minimum size of objects, which is typically that of the
chunking parameters used to construct B-trees. Other chunking
parameters, such as the horizon, don't apply, as spill objects are
formed by cutting at fixed positions (see below). Similar to how the
nodes of B-trees are formed, the minimum size determines which fields
are spilled. Messages are considered too large if they are at least
twice the minimum size, which is also the limit that chunking imposes
on the size of objects.

Before applying these rules, fields that take up no more space inline
than when spilled are stored inline, and are treated as fields that
aren't spillable from then on, as spilling them would only make the
message larger and add an indirection. Both sizes include the encoding
of the `Spillable`, but not the reference to the spill object, as that
is shared by all fields stored in it. The remaining fields are spilled
as follows:

1. If the message is smaller than the minimum size with all fields
   stored inline, nothing is spilled. This is the common case, which
   `spill.Build()` checks first, before determining field numbers or
   sizes of individual fields.
2. Let `H` be the greatest height among the values of the fields. If
   the message is smaller than the minimum size when only the fields
   whose values have height `H` are stored inline, all other fields are
   spilled. This is only done if the fields that are spilled are
   themselves at least the minimum size, so that no small spill objects
   are created.
3. Otherwise, all fields are spilled. If the fields that are spilled
   are smaller than the minimum size, they are only spilled if the
   message would otherwise be too large.

Messages containing spilled fields are thus generally smaller than the
minimum size, and spill objects at least the minimum size. Fields that
aren't spillable may still cause a message to be too large, in which
case it is returned regardless.

The spilled fields are placed in spill objects, in order of field
number. All spilled fields start out in a single spill object, which
is then repeatedly split by cutting between two consecutive spilled
fields, but only if both resulting spill objects are at least the
minimum size. Cuts are attempted in a fixed order of field numbers:
first at field number 32, followed by 16 and 48, followed by 8, 40, 24
and 56, and so on (i.e., the order in which `bits.Reverse()`
enumerates them). A cut between two consecutive spilled fields is
attempted at the first field number in this order that lies between
them. As cuts only split spill objects, each cut only needs to be
attempted once.

This makes the placement of cuts depend on field numbers, as opposed
to the sizes of all preceding fields, as would be the case if spill
objects were filled one by one. Changes to the size of a field thus
tend to leave the spill objects that don't contain it unchanged,
which is beneficial for deduplication. No upper bound on the size of
spill objects is enforced. A spill object can only be twice the minimum
size or larger if no cut leaves both halves at least the minimum size,
meaning its size is dominated by a small number of large fields, and
cutting it would not reduce its size substantially. In practice, all
spilled fields of a message fit in a single spill object. Each spilled
field is set to a reference to the spill object containing it. Fields
stored in the same spill object share a single outgoing reference,
meaning that each of them only adds a link index and decoding
parameters to the message.

The process is fully deterministic, which is required, as objects are
content addressed and messages may be part of evaluation keys.

The size of the message only needs to be computed by encoding it once:
with all fields stored inline, which is needed for the common case
anyway. All other sizes are derived from it, without encoding any
messages:

- Spilling a field replaces its `Spillable` by one containing a
  reference, while leaving the set of fields in the message unchanged.
  The presence mask stays the same, and the width of the cumulative
  sizes can only decrease. The size of the message with a given set of
  fields spilled is thus at most the size with all fields stored
  inline, minus the difference in size between their inline and
  spilled `Spillable`s.
- Spill objects contain arbitrary subsets of the fields, which affects
  the size of the presence mask and the number of cumulative sizes.
  `protorecord.WorstCaseMessageFieldSizeBytes()` returns an upper bound on
  the number of bytes that a field contributes to a record, given its
  field number, the size of its payload, and an upper bound on the size
  of the record, which determines the width of the cumulative sizes.
  The size of the message with all fields stored inline is used.
  Spill objects are almost always smaller than it. They can only be
  larger if the message contains fields that aren't spillable with
  empty payloads, as leaving those out may cause the presence mask to
  grow by up to two bytes per field. This only affects the result if
  it causes a spill object to need wider cumulative sizes, in which
  case its computed size may be a few bytes too low. The size of a spill
  object is computed by summing these bounds for the fields it
  contains. Spill objects may thus be a few bytes per field smaller
  than computed, meaning that they may end up slightly smaller than the
  minimum size, which is acceptable.

Spill objects are built using new builders of the same type, containing
only the fields that are spilled into them. The patchers of the values
of spilled fields are merged into those of the spill objects, while the
patcher of the message and those of fields stored inline end up in the
message.

The second case is similar to how `inlinedtree.Build()` prefers keeping
the fields with the greatest height inline. Spilling a field whose
value has height `H` puts it in a spill object of height `H + 1`,
increasing the height of the message by one. Spilling a field whose
value has a lower height doesn't change the height of the message. If
storing the fields of height `H` inline leaves the message at least the
minimum size, the height increases regardless, meaning there is no
longer any reason to prefer spilling fields of lower height. Keeping
heights low matters, as references can only express heights of up to
255, and messages such as graphlets are nested into each other: if
every level of nesting added a level of spill objects, the height of
deep dependency chains would grow accordingly.

### Reading

Reading a `Spillable` field is the same for all messages: if the value
is stored inline, it is returned. Otherwise the spill object is loaded,
and the value is read from the same field of the message contained in
it:

```go
evaluation, err := spill.Get(ctx, graphletReader, graphlet, model_evaluation_pb.GraphletView.GetEvaluation)
```

As spill objects contain messages of the same type as the one
containing the field, a single reader per message type suffices. If the
field is unset, `Get()` returns an unset message. If the field in the
spill object is not stored inline, `Get()` returns an error, as spill
objects never refer to other spill objects.

For fields of type `SpillableList`, `spill.GetList()` returns the
elements of the list instead, which is what callers typically need to
traverse the B-tree. If the field is unset, no elements are returned:

```go
dependencyEvaluations, err := spill.GetList(ctx, graphletReader, graphlet, model_evaluation_pb.GraphletView.GetDependencyEvaluations)
```

### Copying

A spilled field refers to an object of type `TOuter`, in which the
value is stored in the same field. Copying a message as a whole (e.g.,
using `model_core.Patch()`) is therefore always safe, as the copy
refers to the same spill objects, which still contain the values in the
same fields.

Copying an individual `Spillable` field into another field is not, as
the field the value is copied into may belong to a different message
type, or be a different field of the same type. The former is rejected
by the compiler, as the setter of the field requires `TOuter` to match.
To also reject the latter, `Spillable` sets option
`bonanza.encoding.protorecord.not_directly_embeddable`, meaning that
its views can't be provided to `model_core.Patch()` on their own. The value is therefore
obtained using `spill.Get()`, which loads it from the spill object if
needed, and embedded using `model_core.Patch()`. The result can be
provided to `spill.Build()` of the message it is copied into, which may
spill it again in its own way:

```go
evaluation, err := spill.Get(ctx, graphletReader, graphlet, model_evaluation_pb.GraphletView.GetEvaluation)
if err != nil {
	return err
}
lookupResult, err := spill.Build(
	ctx,
	spillOptions,
	model_core.NewPatchedMessage(&model_evaluation_cache_pb.LookupResultBuilder{}, patcher),
	spill.NewField((*model_evaluation_cache_pb.LookupResultBuilder).SetEvaluation, model_core.Patch(objectCapturer, evaluation)),
)
```

If the value is stored inline already, no objects need to be loaded.

Once all callers of `inlinedtree.Build()` have been migrated,
`pkg/model/core/inlinedtree` can be removed. This has been done.

## B-trees with an irregular structure

The following B-trees have structural properties that set them apart
from the others. They were initially expected to remain hand-written,
but fit the `Node` template as well:

- **Directories** (`DirectoryEntry`). The B-tree consists of two
  sections: the contents of subdirectories, followed by the nodes.
  Both are leaves of the B-tree, distinguished by a oneof in the
  leaf message. The summary holds the counts that are needed to relate
  the position of a node among the subdirectories to the position of
  its contents in the first section.
- **File contents** (`FileContents`). Leaves are chunks or holes, both
  carrying their size and a summary of their data, while parent nodes
  carry the same information for all leaves contained in them. Whether
  a parent node contains holes is derived from its leaves.
- **Depsets**. Their B-trees share parent nodes with other depsets, and
  are traversed using `btree.AllLeavesSkippingDuplicateParents()`.

As a result, all B-trees are instances of `Node`, and
`pkg/model/core/btree` only supports B-trees of this kind.

## Migration plan

The work is ordered such that the compiler and templates are in place
before B-trees are migrated to them. Each B-tree can be migrated on its
own, as there is no need to retain compatibility with existing data.
Steps 1 to 4 are done, except for the items that are explicitly marked
as remaining.

1. **A compiler on par with what existed before.** Add the IR, the
   `.proto` front end, and Bazel rules. Change the code generators to
   consume the IR, and derive runtime descriptors from it. No `.proto`
   files need to change, and the generated code should be identical to
   what was generated before. Add the front end for the schema
   language, supporting the same features as `.proto`, without
   templates. *Remaining:* the formatter.
2. **Templates.** Add `bonanza.encoding.protorecord.messagetype.Type` and its
   canonical form, and change `bonanza.model.format.Format` and
   `model_format.Format` to use it. Add templates, aliases and type
   expressions in option values to the schema language and the IR,
   lower templates to generic Go types, and add support for templates
   and expansion to runtime descriptors and `reflection.Registry`.
3. **B-trees.** Add the `Node` template, and add `btree.Node`,
   `Summarizer` and `NewBuilder()` to `pkg/model/core/btree`. Migrate
   `List.Element` (a count) and `Package.Value.Target` (first and last
   keys) first, turning their `ParentNodeComputer`s into summarizers
   and converting the affected files to the schema language. Then
   migrate the remaining B-trees. *Remaining:* the generic reader
   constructor.
4. **Fitting messages into objects.** Add the `Spillable` template,
   `spill.Build()` and `spill.Get()`, together with
   `protorecord.FieldNumberForSetter()` and
   `protorecord.WorstCaseMessageFieldSizeBytes()`. Migrate the callers of
   `inlinedtree.Build()`, replacing pairs of inline and external
   fields, and fields holding the roots of B-trees that may need to be
   moved out of a message, by `Spillable` fields. Remove `pkg/model/core/inlinedtree` and
   `btree.MaybeMergeNodes()`.
5. **Cumulative values.** Add `Positioner`,
   `NewCumulativeListObjectParser()` and `Seek()`, computing cumulative
   values eagerly. Use them for indexing Starlark lists and structs,
   and for the line numbers of functions.
6. **File contents.** Switch `FileContents` over to `CumulativeList`,
   and remove `FileContentsList`. The B-trees listed in
   [B-trees with an irregular structure](#b-trees-with-an-irregular-structure)
   are already migrated as part of step 3.

## Risks and open questions

- **Cost of a schema language.** A parser, a formatter, Bazel rules
  and documentation need to be maintained, and editors don't support
  the language. This is mitigated by staying
  close to `.proto`, and by only using the language for storage
  schemas.
- **Consistency between the front ends.** Both front ends must produce
  the same IR for equivalent constructs (e.g., JSON names and field
  presence). Once the formatter can convert `.proto` files, this can be
  tested by converting a file and comparing the IR produced for both
  versions.
- **Complexity of generic code generation.** Generating generic views
  and builders requires the code generators to handle fields whose
  types are type parameters, and constraints that provide what views
  and builders need from their arguments. Expansion, which is still
  needed for reflection, is a small compiler pass that needs good error
  messages.
- **Performance of generic Go code.** Go compiles generic code by
  sharing it between instantiations of the same shape, calling methods
  of type parameters through dictionaries. Accessing leaves and
  summaries of generic views may therefore be slower than accessing
  fields of non-generic views. This should be measured on heavily used
  B-trees, such as those of Starlark values.
- **Canonical names in stored data.** Formats stored in data must
  always use the canonical form of type expressions, meaning type
  arguments must be stored in resolved form, never mentioning aliases.
  Producing them from `Type()` guarantees this for formats created by Go
  code.
- **Encoding domains.** Whether encoders should be declared in the
  schema or remain purely a runtime concern needs to be decided (see
  [Runtime context](#runtime-context)).
- **Leaf summaries.** Requiring callers to provide summaries of leaves
  when constructing B-trees leaves room for mistakes, such as providing
  a key that differs from the one stored in the leaf, or a summary that
  differs from what `LeafFromView()` returns. Tests of summarizers
  should check that both agree, for which a helper can be provided by
  `pkg/model/core/btree`.
- **Memory used by cumulative values.** Every position adds a value per
  entry to the parsed form of objects in the parsed object pool. This
  is why B-trees need to opt in by providing a positioner, and why
  `ParsedObjectPool` needs to account for the size of parsed objects
  (see [Fitting this into object parsing](#fitting-this-into-object-parsing)).
- **Limits of `spill.Build()`.** Like `inlinedtree.Build()`, it can
  only spill top-level fields of the message being built, as nested
  messages are frozen when they are set. Messages whose unbounded
  fields are nested deeper need to be built in multiple steps.
- **Dependence on chunking parameters.** Which fields are spilled
  depends on the chunking parameters that are provided to
  `spill.Build()`. Messages that are embedded into others, such as
  keys, should therefore be built with the same chunking parameters,
  so that equal messages are encoded identically, regardless of where
  they are embedded.

## Alternatives considered

### Encoding templates as `.proto` options

Templates can be expressed in `.proto` syntax without extending it:
type parameters as nested placeholder messages carrying an option,
instances as empty messages carrying an option that names the template
and its arguments, and type expressions as `Type` messages in option
values. This keeps `protoc` and its tooling, but runs into a series of
problems that each require further options or restrictions:

- Field types can only name concrete messages, meaning that a field of
  type `Spillable<TLeaf>` within a template needs a field option
  carrying the type arguments.
- Type expressions have to be spelled out as nested `Type` messages,
  even for plain message names, which is verbose and error-prone.
- `protoc` can't check any of it, meaning that all validation (e.g.,
  the number of type arguments) happens in the code generators.

The schema language makes all of these unnecessary.

### A single language that is a superset of `.proto`

An earlier version of this design used a single compiler of our own,
accepting a superset of the subset of `.proto` used by Bonanza, with
`protoc` only being used for files whose messages are also used as
regular Protobuf messages. This avoids having two front ends, but
requires our compiler to interpret `.proto` files exactly like `protoc`
does, including files we don't control: `descriptor.proto` uses proto2
features Bonanza doesn't need otherwise, and the well-known types are
maintained as part of Protobuf. It would also force the schema language
to carry over all of `.proto`'s syntax, including the parts that are
inconvenient. Having `protoc` process `.proto` files avoids both.

### Lowering node messages in the code generators

An earlier version of this design marked messages as B-tree nodes using
an option, and had `codegen` add the `Parent` message and the `parent`
member of the `level` oneof. This requires the code generators to know
about `bonanza.model.core.DecodableReference` and
`bonanza.model.core.object_type`, coupling `protorecord` to the data
model. Every further pattern (e.g., spillable messages) would have
needed another option with dedicated support in the code generators.
Templates move this knowledge into schemas owned by the model layer.

### Forbidding nested messages in templates

Forbidding nested messages would allow `Type` to consist of a name and
a list of arguments, instead of a list of messages. `Node` would then need a
separate `NodeParent<TLeaf, TSummary>` template, with both templates
referring to each other, and every B-tree declaring an alias for both.
As nested messages are natural in the schema language, are lowered to
Go as easily as separate templates (see
[Lowering to Go](#lowering-to-go)), and a list of messages makes type
expressions self-describing, this was not pursued.

### Spilling fields until a message fits within a maximum size

An earlier version of `spill.Build()` took a maximum size, and spilled
fields starting with the largest until the message fit. This causes
messages that contain spilled fields to have a size close to the
maximum, and the remainder of their fields to be split between the
message and the spill object in a way that is sensitive to small
changes in the sizes of fields. Basing the decision on the minimum size
is in line with how B-trees are constructed, and yields messages that
either contain no spilled fields, or are small.

Using a content-defined chunker such as the one of B-trees to place
fields in spill objects was considered, but provides no benefit, as
messages only have a small number of `Spillable` fields, and in practice
all of them fit in a single spill object.

### Spilling fields into objects of their own

An earlier version of this design declared `Spillable<T>`, whose
`external` member referred to an object containing just the value of
type `T`. This is what `inlinedtree` does today. A message whose fields
are too large to be stored inline together would then be split into an
object for every spilled field, potentially creating many small
objects. Referring to an object containing a message of the outer type
permits all spilled fields to share an object, at the cost of every
`Spillable` field naming its outer type as a type argument.

Letting spill objects refer to other spill objects, forming a chain of
messages of the same type, was also considered. As a single level is
always sufficient, this was not pursued: it would add cases to readers
and builders, while making lookups slower.

Giving `Spillable` a summary, like the parent nodes of B-trees, was
considered as well. When the root of a B-tree is collapsed into a
parent node, its summary permits questions such as the length of a list
to be answered without loading any objects. With spilling, this
requires the spill object to be loaded. Lookups that descend into a
B-tree need to load an object either way, spilling is uncommon, and all
spilled fields of a message share a spill object. As most `Spillable`
fields have nothing to summarize, and every instance would need a
summarizer, this was not pursued. Messages that need such information
without loading the spill object can store it in a field of their own.

### Generating Go code for every instance

Instead of lowering templates to generic Go types, every instance could
be expanded and generated as Go types of its own, named after an alias.
This avoids generic Go code, but requires every instance to have
exactly one alias that determines the package containing its Go types,
which can only be checked within the import graph of the file being
compiled. Generic code in `pkg/model/core/btree` would also need
generated interfaces that the types of every instance satisfy, and
couldn't use `WhichLevel()`, as the constants of oneofs would differ
between instances. This remains an option if the performance of
generic Go code turns out to be insufficient.

### Generating `.proto` files for dual-use packages

Instead of keeping `pkg/proto/model/encoding` and
`pkg/proto/storage/object` in `.proto`, the schema language could be
the single source of truth, generating `.proto` files for packages
that are also used as regular Protobuf messages. This requires keeping
a Protobuf-compatible subset of the language in sync with Protobuf,
including the mapping of options and field presence. With only two
link-free packages affected, keeping them in `.proto` and resolving
dependencies through the IR is simpler.

### Other alternatives

- **An option on repeated fields.** Placing an option on a field like
  `repeated Value elements = 1` gives every field its own node type,
  which makes it impossible to share subtrees between `List`, `Depset`,
  `FilesToRunProvider` and `TargetActionDefinition`.
- **Declaring summaries in the schema.** Reductions such as `count`,
  `sum` and `first` could be attached to the fields of summaries,
  allowing summarizers to be generated. This was rejected, as the
  summaries that are hard to write would still need Go code, while the
  ones that are easy to declare are also easy to write in Go (see
  [Summaries](#summaries)).
- **Storing cumulative values in objects.** This would avoid
  computing them when parsing objects, but makes objects larger, and
  conflicts with content-defined chunking and with embedding the top
  level of B-trees into other messages (see
  [Option A](#option-a-storing-cumulative-values-in-objects)).
- **Making B-trees part of the record layout.** The record layout could
  gain a field layout for B-tree roots, allowing views to traverse B-trees
  transparently. This would require views to perform I/O, which they
  currently never do, and it would make `pkg/encoding/protorecord`
  depend on the object store.
- **A Go library without schema support.** Generic helpers in
  `pkg/model/core/btree`, combined with hand-written tree types, would
  remove much of the boilerplate in Go, but the schemas would stay as
  they are.
