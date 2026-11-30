package protorecord

// MessageView is the constraint for type parameters of the views and
// builders generated for templates. Type parameters of templates stand
// for messages, and are lowered to Go type parameters that stand for
// views of these messages. MessageView provides what generic views and
// builders need from them.
//
// As the methods of the views are called against values of the type
// parameter, as opposed to pointers to them, views provide ParseView()
// in addition to Parse().
type MessageView[TView any] interface {
	RepeatedElement[TView]
	UnknownFieldsReporter
	IsSet() bool
	ParseView(b []byte, depth, linkTableSize int) (TView, error)
}

// ViewFromValidatedMessage creates a view of a message that has already
// been validated. It is used by generated code to create views of type
// parameters of templates.
func ViewFromValidatedMessage[TView ViewConstructor[TView]](m Message) TView {
	var view TView
	return view.FromValidatedMessage(m)
}

// ValidateMessageViewField validates the elements of a field holding
// one or more messages whose type is a type parameter of a template. It
// is identical to ValidateMessageField, except that it parses messages
// using ParseView(). It is used by generated code.
func ValidateMessageViewField[TView MessageView[TView]](payload []byte, kind LinkKind, depth, linkTableSize int) error {
	return ValidateFieldElements(payload, kind, func(i int, element []byte, flagged bool) error {
		var zero TView
		view, err := zero.ParseView(element, depth, linkTableSize)
		if err != nil {
			return err
		}
		if flagged != view.ContainsLinks() {
			return ErrLinkFlagMismatch
		}
		return nil
	})
}
