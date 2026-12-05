package messagetype

import (
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
)

// TemplateArgument is the constraint for type parameters of the views
// and builders generated for templates. It extends
// protorecord.TemplateArgument with Type(), so that the views of
// instances of templates can describe their type, which depends on the
// types of their type arguments.
type TemplateArgument[TView any] interface {
	protorecord.TemplateArgument[TView]
	Type() protorecord.Built[TypeView]
}

// NewType creates a Type, given the name of the package declaring the
// message, and the message preceded by the messages in which it is
// nested. It is used by the Type() methods of generated views.
func NewType(packageName string, messages ...protorecord.Built[Type_MessageView]) protorecord.Built[TypeView] {
	return (&TypeBuilder{}).
		SetPackage(packageName).
		SetMessages(protorecord.BuildRepeatedMessage(messages...)).
		Build()
}

// NewMessage creates an element of the list of messages of a Type. If
// the message is a template, the types of its type arguments need to
// be provided.
func NewMessage(name string, arguments ...protorecord.Built[TypeView]) protorecord.Built[Type_MessageView] {
	return (&Type_MessageBuilder{}).
		SetName(name).
		SetArguments(protorecord.BuildRepeatedMessage(arguments...)).
		Build()
}

// String returns the canonical string form of a type, in which the type
// arguments of messages are listed between angle brackets, separated by
// commas, without any whitespace (e.g.,
// "bonanza.model.core.btree.Node<a.Value,a.Summary>.Parent"). For messages
// that aren't instances of templates, this is the full name of the
// message.
func (v TypeView) String() string {
	var b strings.Builder
	appendType(&b, v, true)
	return b.String()
}

// ShortString returns the string form of a type in which the names of
// packages are omitted, both of the type itself and its type arguments
// (e.g., "Node<Value,Summary>.Parent"). As types in different packages
// may have the same name, this form is ambiguous. It is intended to be
// displayed to users.
func (v TypeView) ShortString() string {
	var b strings.Builder
	appendType(&b, v, false)
	return b.String()
}

func appendType(b *strings.Builder, v TypeView, includePackage bool) {
	if includePackage {
		b.WriteString(v.GetPackage())
	}
	for i, message := range v.GetMessages().All() {
		if i > 0 || (includePackage && v.GetPackage() != "") {
			b.WriteByte('.')
		}
		b.WriteString(message.GetName())
		if arguments := message.GetArguments(); !arguments.IsEmpty() {
			b.WriteByte('<')
			for j, argument := range arguments.All() {
				if j > 0 {
					b.WriteByte(',')
				}
				appendType(b, argument, includePackage)
			}
			b.WriteByte('>')
		}
	}
}

// Name returns the canonical string form of a type, as returned by
// TypeView.String(). It can be applied to the values returned by the
// Type() methods of generated views.
func Name(t protorecord.Built[TypeView]) string {
	return protorecord.ToView(t).String()
}
