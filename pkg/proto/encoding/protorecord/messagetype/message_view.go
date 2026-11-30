package messagetype

import (
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
)

// MessageView is the constraint for type parameters of the views and
// builders generated for templates. It extends protorecord.MessageView
// with Type(), so that the views of instances of templates can describe
// their type, which depends on the types of their type arguments.
type MessageView[TView any] interface {
	protorecord.MessageView[TView]
	Type() protorecord.Built[TypeView]
}

// NewInstanceType creates a Type describing an instance of a template,
// given the full name of the template and the types of its type
// arguments. If nested is not empty, the Type describes a message
// nested in the instance, whose name relative to the template is
// provided (e.g., "Parent"). It is used by the Type() methods of the
// views generated for templates.
func NewInstanceType(name string, arguments []protorecord.Built[TypeView], nested string) protorecord.Built[TypeView] {
	b := (&TypeBuilder{}).
		SetName(name).
		SetArguments(arguments)
	if nested != "" {
		b.AddNested((&Type_SegmentBuilder{}).SetName(nested).Build())
	}
	return b.Build()
}

// String returns the canonical string form of a type, in which the
// arguments of every segment are listed between angle brackets,
// separated by commas, and segments are separated by dots, without any
// whitespace (e.g., "bonanza.model.core.btree.Node<a.Value,a.Summary>.Parent").
func (v TypeView) String() string {
	var b strings.Builder
	appendType(&b, v)
	return b.String()
}

func appendArguments(b *strings.Builder, arguments protorecord.Repeated[TypeView]) {
	if arguments.IsEmpty() {
		return
	}
	b.WriteByte('<')
	for i, argument := range arguments.All() {
		if i > 0 {
			b.WriteByte(',')
		}
		appendType(b, argument)
	}
	b.WriteByte('>')
}

func appendType(b *strings.Builder, v TypeView) {
	b.WriteString(v.GetName())
	appendArguments(b, v.GetArguments())
	for segment := range v.GetNested().Values() {
		b.WriteByte('.')
		b.WriteString(segment.GetName())
		appendArguments(b, segment.GetArguments())
	}
}
