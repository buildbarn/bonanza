// Package pr contains a parser of the .pr schema language, which is
// described in docs/pr_schema_language.md. The parser yields an
// abstract syntax tree, which is converted to the intermediate
// representation of package schema by package codegen.
package pr

import (
	"fmt"
	"strings"
)

// Position of a token in a .pr file. Lines and columns start at one.
type Position struct {
	Filename string
	Line     int
	Column   int
}

func (p Position) String() string {
	return fmt.Sprintf("%s:%d:%d", p.Filename, p.Line, p.Column)
}

// Errorf creates an error that is prefixed with a position.
func (p Position) Errorf(format string, args ...any) error {
	return fmt.Errorf("%s: %s", p, fmt.Sprintf(format, args...))
}

// File is the root of the syntax tree of a .pr file.
type File struct {
	// Comment lines preceding the package statement, without the
	// leading "//".
	Doc     []string
	Package string
	Imports []*Import
	// Top-level messages, enums, aliases, links and extensions, in
	// declaration order.
	Declarations []Declaration
}

// Import statement.
type Import struct {
	Position Position
	Path     string
}

// Declaration is a message, an enum, an alias, a link or an extend
// block.
type Declaration interface {
	isDeclaration()
}

// MessageElement is an element contained in a message: a field, a
// oneof, a nested message, a nested enum, a nested alias, a nested
// link, or an option.
type MessageElement interface {
	isMessageElement()
}

// Message declaration. Messages declaring type parameters are
// templates.
type Message struct {
	Position       Position
	Doc            []string
	Name           string
	TypeParameters []*TypeParameter
	Elements       []MessageElement
}

// TypeParameter is a type parameter declared by a template or an
// alias.
type TypeParameter struct {
	Position Position
	Name     string
}

// Alias declaration, declaring a name for a type expression. Aliases
// declaring type parameters may use them in the type expression, and
// require type arguments to be provided when used. Aliases may be
// declared at the top level of a file, or be nested in messages.
type Alias struct {
	Position       Position
	Doc            []string
	Name           string
	TypeParameters []*TypeParameter
	Type           TypeReference
}

func (*Alias) isDeclaration()    {}
func (*Alias) isMessageElement() {}

func (*Message) isDeclaration()    {}
func (*Message) isMessageElement() {}

// Link declaration, declaring a type whose values are links to other
// objects. Values of links are stored as 4-byte indices, as opposed to
// records. Links may be declared at the top level of a file, or be
// nested in messages.
type Link struct {
	Position Position
	Doc      []string
	Name     string
}

func (*Link) isDeclaration()    {}
func (*Link) isMessageElement() {}

// Extend block, declaring custom options by extending
// google.protobuf.MessageOptions or google.protobuf.FieldOptions.
// Extend blocks may only be declared at the top level of a file.
type Extend struct {
	Position Position
	Doc      []string
	Extendee TypeReference
	Fields   []*Field
}

func (*Extend) isDeclaration() {}

// TypeReference refers to a scalar type, to a message, enum or alias by
// name, or to an instance of a template. Names may contain dots, and may
// start with a dot to denote that they are fully qualified.
//
// Instances of templates are written as the name of the template,
// followed by type arguments enclosed in angle brackets. Messages nested
// in an instance can be referred to by appending their names to the
// type arguments (e.g., "Node<A, B>.Parent"), which are stored in
// Suffix.
type TypeReference struct {
	Position  Position
	Name      string
	Arguments []TypeReference
	Suffix    string
}

// IsPlainName returns whether the type reference consists of a name
// only, without type arguments.
func (r *TypeReference) IsPlainName() bool {
	return len(r.Arguments) == 0
}

func (r *TypeReference) String() string {
	if len(r.Arguments) == 0 {
		return r.Name
	}
	var b strings.Builder
	b.WriteString(r.Name)
	b.WriteByte('<')
	for i, argument := range r.Arguments {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(argument.String())
	}
	b.WriteByte('>')
	if r.Suffix != "" {
		b.WriteByte('.')
		b.WriteString(r.Suffix)
	}
	return b.String()
}

// Field of a message, or member of a oneof.
type Field struct {
	Position Position
	Doc      []string
	Repeated bool
	Type     TypeReference
	Name     string
	Number   int64
	Options  []*Option
}

func (*Field) isMessageElement() {}

// Oneof declaration.
type Oneof struct {
	Position Position
	Doc      []string
	Name     string
	Fields   []*Field
}

func (*Oneof) isMessageElement() {}

// Enum declaration.
type Enum struct {
	Position Position
	Doc      []string
	Name     string
	Values   []*EnumValue
}

func (*Enum) isDeclaration()    {}
func (*Enum) isMessageElement() {}

// EnumValue is a value of an enum.
type EnumValue struct {
	Position Position
	Doc      []string
	Name     string
	Number   int64
}

// OptionName is the name of an option. Custom options declared as
// extensions are written in parentheses, and have Extension set.
// Built-in options (e.g., "features.field_presence") have Builtin set.
type OptionName struct {
	Extension string
	Builtin   string
}

func (n OptionName) String() string {
	if n.Extension != "" {
		return "(" + n.Extension + ")"
	}
	return n.Builtin
}

// Option set on a message or field.
type Option struct {
	Position Position
	Name     OptionName
	Value    Value
}

func (*Option) isMessageElement() {}

// ValueKind indicates the kind of a value assigned to an option.
type ValueKind int

const (
	// ValueKindIdentifier is an identifier, such as the name of an
	// enum value, or true or false.
	ValueKindIdentifier ValueKind = iota
	// ValueKindString is a string literal.
	ValueKindString
	// ValueKindInteger is an integer literal.
	ValueKindInteger
	// ValueKindMessage is a message in text format, enclosed in
	// braces.
	ValueKindMessage
	// ValueKindType is a type expression that is not a plain
	// identifier, such as a qualified name of a message, or an
	// instance of a template. It can be assigned to options of type
	// bonanza.encoding.protorecord.messagetype.Type.
	ValueKindType
)

// Value assigned to an option.
type Value struct {
	Position Position
	Kind     ValueKind
	// For identifiers, the identifier. For strings, the unquoted
	// string. For integers, the literal as written. For messages,
	// the text format contents between the braces. For types, the
	// type expression as written.
	Text string
	// For types, the parsed type expression.
	Type TypeReference
}
