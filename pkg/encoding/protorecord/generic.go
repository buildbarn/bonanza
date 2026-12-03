package protorecord

// TemplateArgument is the constraint for type parameters of the views
// and builders generated for templates. Type parameters of templates
// stand for messages, and are lowered to Go type parameters that stand
// for views of these messages. TemplateArgument provides what generic
// views and builders need from them.
type TemplateArgument[TView any] interface {
	RepeatedMessageElement[TView]
	ParsableView[TView]
	UnknownFieldsReporter
	IsSet() bool
}

// ViewFromValidatedRegion creates a view of a message contained in a
// region of a buffer that has already been validated. It is used by
// generated code to create views of type parameters of templates.
func ViewFromValidatedRegion[TView ValidatedViewConstructor[TView]](r Region) TView {
	var view TView
	return view.FromValidatedRegion(r)
}
