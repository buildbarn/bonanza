// Package pr contains a parser of the .pr schema language, which is
// described in docs/pr_schema_language.md. The parser yields an
// abstract syntax tree, which is converted to the intermediate
// representation of package schema by package codegen.
package pr

import (
	"fmt"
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
	// Top-level messages and enums, in declaration order.
	Declarations []Declaration
}

// Import statement.
type Import struct {
	Position Position
	Path     string
}

// Declaration is a message or an enum.
type Declaration interface {
	isDeclaration()
}

// MessageElement is an element contained in a message: a field, a map
// field, a oneof, a nested message, a nested enum, or an option.
type MessageElement interface {
	isMessageElement()
}

// Message declaration.
type Message struct {
	Position Position
	Doc      []string
	Name     string
	Elements []MessageElement
}

func (*Message) isDeclaration()    {}
func (*Message) isMessageElement() {}

// TypeReference refers to a scalar type, or to a message or enum by
// name. Names may contain dots, and may start with a dot to denote that
// they are fully qualified.
type TypeReference struct {
	Position Position
	Name     string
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

// MapField is a field of a message whose type is a map.
type MapField struct {
	Position  Position
	Doc       []string
	KeyType   TypeReference
	ValueType TypeReference
	Name      string
	Number    int64
	Options   []*Option
}

func (*MapField) isMessageElement() {}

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
)

// Value assigned to an option.
type Value struct {
	Position Position
	Kind     ValueKind
	// For identifiers, the identifier. For strings, the unquoted
	// string. For integers, the literal as written. For messages,
	// the text format contents between the braces.
	Text string
}
