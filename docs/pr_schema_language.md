# The `.pr` schema language

Status: draft, for review

This document describes the syntax of `.pr` files, the schema language
proposed in [B-trees as first-class citizens of storage schemas](btree_schemas.md).
`.pr` files describe messages that are stored using the record layout.
They are compiled by a compiler of our own into the same intermediate
representation (IR) as `.proto` files, from which views, builders and
descriptors are generated.

## Principles

- **Stay close to `.proto`.** Anyone who can read today's schemas should
  be able to read `.pr` files. Constructs that work well in `.proto`
  (messages, fields with explicit numbers, oneofs, enums, text format
  literals) are kept as they are.
- **Drop what is inconvenient.** `.pr` files are only used for our own
  storage schemas, so there is no need to carry over boilerplate or
  features that exist for compatibility with other Protobuf
  implementations.
- **Only support what we use.** The schemas in `pkg/proto/model` use
  editions, nested messages, oneofs, enums, custom options set using
  text format literals, `export` and explicit field presence. They
  don't use services, `reserved`, groups, extension ranges, default
  values or maps. `.pr` supports the former, and leaves out the latter.
  Maps can be expressed as repeated fields of messages holding a key
  and a value, sorted by key.
- **One canonical formatting.** A formatter produces the canonical
  layout of every file, like `gofmt` does for Go.

## Overview

The following example is a fragment of `starlark.proto`, written as a
`.pr` file:

```
// Messages for storing Starlark values.
package bonanza.model.starlark;

import "bonanza.build/pkg/proto/encoding/protorecord/list/list.pr";
import "bonanza.build/pkg/proto/model/core/core.pr";
import "bonanza.build/pkg/proto/model/filesystem/filesystem.proto";
import "google/protobuf/empty.proto";

message Depset {
  // Elements contained in the depset.
  repeated List.Element elements = 1;

  enum Order {
    // Order is unspecified (but deterministic).
    DEFAULT = 0;

    // A left-to-right post-ordering.
    POSTORDER = 1;
  }

  Order order = 2;
}

message List {
  message Element {
    message Parent {
      core.DecodableReference reference = 1 [
        (core.object_type) = encoding.protorecord.list.List<List.Element>
      ];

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

Compared to `.proto`, the differences are:

- No `edition`, `syntax`, `option features.field_presence` or
  `option go_package` statements.
- Singular scalar fields have implicit presence by default.

Names are resolved in the same way as in `.proto`, meaning that a
type declared in package `bonanza.model.core` can be referred to as
`core.DecodableReference` from package `bonanza.model.starlark`.

The sections below describe each part of the language.

## Lexical structure

- **Comments** start with `//` and run until the end of the line. Block
  comments (`/* ... */`) are not supported. Comments directly preceding
  a declaration, without an empty line in between, are its
  documentation, which is preserved by the formatter and included in
  the IR.
- **Identifiers** consist of letters, digits and underscores, and don't
  start with a digit.
- **Integer literals** are written in decimal. Negative values are
  permitted for enum values.
- **String literals** are enclosed in double quotes, and use the same
  escape sequences as Go's interpreted string literals.
- **Keywords** are `package`, `import`, `message`, `enum`, `alias`,
  `link`, `extend`, `oneof`, `repeated`, `map`, `option`, `true` and `false`,
  together with the names of the scalar types. Keywords can't be used
  as identifiers, except as names of fields.

## Packages and files

Every `.pr` file starts with a `package` statement, as in `.proto`:

```
package bonanza.model.starlark;
```

The package is part of the full names of all messages declared in the
file, which are stored in data (e.g., as type names in
`bonanza.model.core.TopLevelAny`). Declaring it explicitly ensures that
these names don't change if a file is moved.

Every directory contains at most one `.pr` file. Packages are not split
across files.

The Go import path of the generated code is not declared in the file.
It is provided by the build rule, which derives it from the directory,
as is already done for `go_library` targets.

## Imports

An `import` statement makes the declarations of another file available.
As in `.proto`, files are imported by pathname, as there is no direct
mapping between `.proto` files and the packages they declare (e.g.,
all of `google/protobuf/*.proto` declare package `google.protobuf`):

```
import "bonanza.build/pkg/proto/model/core/core.pr";
import "bonanza.build/pkg/proto/model/btree/btree.pr";
import "google/protobuf/empty.proto";
```

Imported files may be either `.pr` or `.proto` files. Pathnames are
resolved in the same way as for `.proto` files, using the import prefix
configured for the repository (`bonanza.build`). As is the case for
`.proto`, imports don't introduce names of their own, and there are no
aliases. They merely make the declarations of the imported file visible
to name resolution.

Imports must not form cycles, as is already the case for Bazel targets.

## Name resolution

Names of types and options are resolved in the same way as in `.proto`.
A name is first looked up in the innermost scope containing the
reference, then in the scopes enclosing it, up to the package and the
packages containing it. Fully qualified names, starting with a dot, are
looked up from the root. For example, from package
`bonanza.model.starlark`, `core.DecodableReference` resolves to
`bonanza.model.core.DecodableReference`, and `storage.object.Namespace`
to `bonanza.storage.object.Namespace`.

All messages, enums, aliases and links are visible from other packages. There is no
equivalent of `export` and `local`.

## Messages and fields

Messages are declared as in `.proto`. A message may contain fields,
oneofs, nested messages, nested enums, nested aliases, nested links and
options, in any order. The
formatter does not reorder them.

Fields are declared as:

```
[repeated] Type name = number [options];
```

- Field numbers must be between 1 and 62, as the generated code tests
  for the presence of fields using a 64-bit integer (see the protorecord
  README).
- Scalar types are those of `.proto`: `bool`, `int32`, `int64`,
  `uint32`, `uint64`, `sint32`, `sint64`, `fixed32`, `fixed64`,
  `sfixed32`, `sfixed64`, `float`, `double`, `string` and `bytes`.

### Field presence

Singular scalar fields have implicit presence by default: a field
holding its zero value is omitted. This corresponds to
`option features.field_presence = IMPLICIT;`, which all existing
schemas declare, and which therefore doesn't need to be declared in
`.pr` files. Fields with explicit presence are declared using the same
feature as in `.proto`:

```
uint32 maximum_symlink_escapement_levels = 6 [features.field_presence = EXPLICIT];
```

Protobuf editions don't support the `optional` keyword, so neither does
`.pr`. `features.field_presence` is the only feature that is supported,
and it can only be set on fields. Singular message fields always have
explicit presence, and repeated fields have no presence, as is the case
today.

## Oneofs

Oneofs are declared as in `.proto`. Members may not be repeated.

Members that carry no data are declared using `google.protobuf.Empty`,
as in `.proto` (e.g., `FileContents.hole` and `Format.raw`). Such members
are stored as an empty payload. Should a more convenient API for them be
desired (e.g., setters without arguments), it can be provided by the
code generators, without changes to the language.

## Enums

Enums are declared as in `.proto`. The first value must be zero.
Aliases (`allow_alias`) are not supported.

As in `.proto`, the names of values are scoped to the message or package
containing the enum, meaning that two enums declared in the same scope
can't have values with the same name. This matches the names of the
generated Go constants, which are prefixed with the name of the
enclosing message, not the name of the enum (e.g., `Depset_DEFAULT` for
value `DEFAULT` of `Depset.Order`).

## Links

Links refer to other objects. A link is stored as exactly 4 bytes,
holding the index of an outgoing reference of the object containing it
(see the protorecord README). Types of links are declared as follows:

```
// Reference to another object.
link Reference;
```

Links may be declared at the top level of a file, or be nested in
messages, but not in templates. They can be used as the types of
singular, repeated and oneof fields, but not as type arguments of
templates. The generated Go code represents links as integers holding
their index (e.g., `type Reference int`), as opposed to views and
builders (see the protorecord README).

Links can only be declared in `.pr` files. As `.proto` files can't
import `.pr` files, they can't contain links.

## Options

Options are set on messages and fields using the same syntax as
`.proto`:

```
message Key {
  option (evaluation.key_description) = { template: "Obtaining action encoders" };
}

core.DecodableReference reference = 1 [
  (core.object_type) = encoding.protorecord.list.List<List.Element>
];
```

Option names are resolved like the names of types, and refer to
extensions of `google.protobuf.MessageOptions` or
`google.protobuf.FieldOptions` declared in the file itself or in
imported files.

Options are declared using `extend` blocks at the top level of a file,
as in `.proto`:

```
extend google.protobuf.FieldOptions {
  // The type of the message contained in the referenced object.
  bonanza.encoding.protorecord.messagetype.Type object_type = 66941;
}
```

As values of options are parsed using protobuf-go, the types of options
declared in `.pr` files must be messages declared in `.proto` files.
Options can't be repeated. The number of an option is not stored in
any data, as descriptors refer to options by name. It is still required,
as options need to be registered as Protobuf extensions while
compiling.

Values of options are written as text format literals, as in `.proto`.
Fields of literals are separated by whitespace or commas. Options and
fields of type `bonanza.encoding.protorecord.messagetype.Type` may be
assigned a type expression instead of a message literal (e.g.,
`(core.object_type) = encoding.protorecord.list.List<List.Element>` or
`{ type: btree.Node<Value, ValueListSummary> }`).
The expression is resolved in the same way as the types of fields, and
is converted to a `Type` message holding the package, the names of the
messages making up the name of the type, and the types of any type
arguments. Within templates, type expressions may refer to type
parameters, in which case the value is stored as a
`bonanza.encoding.protorecord.descriptor.TypeExpression` (see
[Expansion](btree_schemas.md#expansion)). Built-in
options of `.proto` (e.g., `deprecated`, `debug_redact`) are not
supported, as storage schemas don't use them.

## Templates and aliases

Templates and aliases are described in
[Message templates](btree_schemas.md#message-templates). Their syntax
is:

```
message Node<TLeaf, TSummary> {
  message Parent {
    core.DecodableReference reference = 1 [
      (core.object_type) = encoding.protorecord.list.List<Node<TLeaf, TSummary>>
    ];
    TSummary summary = 2;
  }

  oneof level {
    TLeaf leaf = 1;
    Parent parent = 2;
  }
}

alias ValueList = btree.Node<Value, ValueListSummary>;
```

Type parameters are declared between angle brackets after the name of
a template, and must start with an upper case letter, as they are
lowered to Go type parameters. Instances are written as the name of a
template followed by type arguments between angle brackets. Messages
nested in an instance are referred to by appending their names (e.g.,
`btree.Node<Value, ValueListSummary>.Parent`, or `ValueList.Parent`
if an alias is declared for the instance). From within a template,
messages nested in it can be referred to by name, in which case the
template's own type parameters are used as arguments. Aliases can only
be declared for instances.

Aliases can be declared at the top level of a file, or be nested in
messages, in which case they are named and looked up like nested
messages (e.g., `Graphlet.Evaluations` for an alias `Evaluations`
nested in `Graphlet`), and the names in their type expressions are
resolved relative to the message. Aliases cannot be nested in
templates, as they would implicitly need to take the template's type
parameters, and could only be referred to through instances of the
template.

Aliases may declare type parameters, using the same syntax as
templates. These may be used in the type expression, and type
arguments must be provided whenever the alias is used:

```
alias SpillableList<TOuter, TElement> =
    Spillable<TOuter, bonanza.encoding.encoding.protorecord.list.List<TElement>>;

message Graphlet {
  SpillableList<Graphlet, Evaluations> dependency_evaluations = 2;
}
```

An alias can be used by other files, but a file that does so must also
import the file declaring the template, and those declaring the type
arguments. As generated code refers to these types directly, they must
be declared in direct dependencies, as is the case for all other types.

In option values, fields of type `bonanza.encoding.protorecord.messagetype.Type` are
written as type expressions, as opposed to text format literals.

## Formatting

The formatter rewrites files into their canonical layout:

- Two spaces of indentation.
- One declaration per line, except for options that fit on the line of
  the field they are attached to.
- Empty lines are preserved between declarations, but collapsed to at
  most one.
- Imports are sorted.

The formatter can also convert `.proto` files to `.pr` files, by
printing the IR produced by the `.proto` front end, together with the
comments of the original file.

## Decisions

The following choices were made deliberately, after considering
alternatives:

- **A `package` statement, as in `.proto`.** Deriving the package from
  the directory containing the file was considered, but would cause the
  full names of messages, which are stored in data, to change when a
  file is moved. It would also require the compiler and the build to be
  configured with a mapping from directories to packages.
- **Imports by pathname.** There is no direct mapping between `.proto`
  files and the packages they declare, so files are imported by
  pathname, as in `.proto`.
- **No import aliases, and `.proto`'s name resolution.** Both keep
  `.pr` files consistent with `.proto` files.
- **Enum values are scoped like in `.proto`.** Scoping values to their
  enum would be more convenient, but requires the generated Go
  constants to be prefixed with the name of the enum (e.g.,
  `Depset_Order_DEFAULT` instead of `Depset_DEFAULT`), changing the
  generated code of converted files.
- **Option names in parentheses.** This is the syntax of `.proto`, which
  is reasonable as it is.
- **Explicit presence using `features.field_presence`.** A keyword
  such as `optional` would be shorter, but editions of `.proto` don't
  support it either. Only the default changes: presence is implicit,
  unless declared otherwise.
- **No oneof members without a type.** Members of type
  `google.protobuf.Empty` are already stored as an empty payload, and a
  more convenient API can be provided by the code generators.
- **A dedicated declaration for links.** Links used to be declared in
  `.proto` files as messages without fields, having an option set. As
  their encoding has nothing in common with that of messages, `.pr`
  declares them separately. A built-in `link` type was considered as well, but would
  not allow distinguishing different kinds of links by name.
- **One file per package.** Splitting large schemas across files may be
  reconsidered later.
