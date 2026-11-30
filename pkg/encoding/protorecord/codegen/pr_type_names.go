package codegen

import (
	"fmt"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// typeMessageName is the full name of the message that is used to refer
// to message types in data. In .pr files, fields of this type may be
// assigned a type name in option values, as opposed to a message
// literal.
const typeMessageName = "bonanza.encoding.protorecord.messagetype.Type"

// textToken is a token of a message in text format.
type textToken struct {
	text  string
	start int
	end   int
}

type textTokenizer struct {
	text   string
	offset int
}

func isTextNameCharacter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '.' || c == '-' || c == '+'
}

// next returns the next token, skipping whitespace and comments. At the
// end of the text, a token with empty text is returned.
func (t *textTokenizer) next() (textToken, error) {
	for t.offset < len(t.text) {
		switch c := t.text[t.offset]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			t.offset++
		case c == '#':
			for t.offset < len(t.text) && t.text[t.offset] != '\n' {
				t.offset++
			}
		default:
			start := t.offset
			switch {
			case c == '"' || c == '\'':
				t.offset++
				for t.offset < len(t.text) && t.text[t.offset] != c {
					if t.text[t.offset] == '\\' {
						t.offset++
					}
					t.offset++
				}
				if t.offset >= len(t.text) {
					return textToken{}, fmt.Errorf("unterminated string literal")
				}
				t.offset++
			case isTextNameCharacter(c):
				for t.offset < len(t.text) && isTextNameCharacter(t.text[t.offset]) {
					t.offset++
				}
			default:
				t.offset++
			}
			return textToken{text: t.text[start:t.offset], start: start, end: t.offset}, nil
		}
	}
	return textToken{start: t.offset, end: t.offset}, nil
}

func (t *textTokenizer) peek() (textToken, error) {
	offset := t.offset
	token, err := t.next()
	t.offset = offset
	return token, err
}

// typeNameRewriter rewrites message literals in text format, replacing
// type names assigned to fields of type bonanza.encoding.protorecord.messagetype.Type
// by message literals describing the resolved type. The function that
// resolves type names returns these literals.
type typeNameRewriter struct {
	tokenizer textTokenizer
	resolve   func(expression string, offset int) (string, error)
	output    strings.Builder
	copied    int
}

// rewriteTypeNames rewrites a message literal in text format, whose
// contents are of a given message type.
//
// The function that resolves type expressions is called with the
// expression and its offset in the text.
func rewriteTypeNames(text string, descriptor protoreflect.MessageDescriptor, resolve func(expression string, offset int) (string, error)) (string, error) {
	r := typeNameRewriter{
		tokenizer: textTokenizer{text: text},
		resolve:   resolve,
	}
	if err := r.rewriteMessage(descriptor, ""); err != nil {
		return "", err
	}
	r.output.WriteString(text[r.copied:])
	return r.output.String(), nil
}

func (r *typeNameRewriter) replace(token textToken, replacement string) {
	r.output.WriteString(r.tokenizer.text[r.copied:token.start])
	r.output.WriteString(replacement)
	r.copied = token.end
}

// rewriteMessage rewrites the fields of a message, until the provided
// closing token is reached. The descriptor is nil if the type of the
// message is not known (e.g., for extensions), in which case the
// message is copied as is.
func (r *typeNameRewriter) rewriteMessage(descriptor protoreflect.MessageDescriptor, closing string) error {
	for {
		token, err := r.tokenizer.next()
		if err != nil {
			return err
		}
		switch token.text {
		case closing:
			return nil
		case "":
			return fmt.Errorf("unexpected end of message literal")
		case ",", ";":
			continue
		}

		// Determine the type of the field.
		var field protoreflect.FieldDescriptor
		if token.text == "[" {
			// Extension or Any type URL, whose type is not
			// known. Skip over its name.
			for token.text != "]" {
				if token, err = r.tokenizer.next(); err != nil {
					return err
				}
				if token.text == "" {
					return fmt.Errorf("unterminated extension name")
				}
			}
		} else if descriptor != nil {
			field = descriptor.Fields().ByTextName(token.text)
			if field == nil {
				return fmt.Errorf("unknown field %s of message %s", token.text, descriptor.FullName())
			}
		}

		if next, err := r.tokenizer.peek(); err != nil {
			return err
		} else if next.text == ":" {
			if _, err := r.tokenizer.next(); err != nil {
				return err
			}
		}
		next, err := r.tokenizer.peek()
		if err != nil {
			return err
		}
		if next.text == "[" {
			// List of values.
			if _, err := r.tokenizer.next(); err != nil {
				return err
			}
			for {
				next, err := r.tokenizer.peek()
				if err != nil {
					return err
				}
				if next.text == "]" {
					if _, err := r.tokenizer.next(); err != nil {
						return err
					}
					break
				}
				if next.text == "," {
					if _, err := r.tokenizer.next(); err != nil {
						return err
					}
					continue
				}
				if err := r.rewriteValue(field); err != nil {
					return err
				}
			}
		} else if err := r.rewriteValue(field); err != nil {
			return err
		}
	}
}

// rewriteValue rewrites a single value assigned to a field.
func (r *typeNameRewriter) rewriteValue(field protoreflect.FieldDescriptor) error {
	token, err := r.tokenizer.next()
	if err != nil {
		return err
	}
	var message protoreflect.MessageDescriptor
	if field != nil {
		message = field.Message()
	}
	switch token.text {
	case "{":
		return r.rewriteMessage(message, "}")
	case "<":
		return r.rewriteMessage(message, ">")
	case "":
		return fmt.Errorf("unexpected end of message literal")
	}
	if message != nil && message.FullName() == typeMessageName && token.text[0] != '"' && token.text[0] != '\'' {
		// Type expression assigned to a field of type
		// bonanza.encoding.protorecord.messagetype.Type. In
		// addition to a name, it may contain type arguments
		// enclosed in angle brackets, followed by the names of
		// nested messages.
		expression := token
		if next, err := r.tokenizer.peek(); err != nil {
			return err
		} else if next.text == "<" {
			for depth := 0; ; {
				token, err := r.tokenizer.next()
				if err != nil {
					return err
				}
				switch token.text {
				case "<":
					depth++
				case ">":
					depth--
				case "":
					return fmt.Errorf("unterminated type arguments of %s", expression.text)
				}
				expression.end = token.end
				if depth == 0 {
					break
				}
			}
			if next, err := r.tokenizer.peek(); err != nil {
				return err
			} else if strings.HasPrefix(next.text, ".") {
				if _, err := r.tokenizer.next(); err != nil {
					return err
				}
				expression.end = next.end
			}
		}
		literal, err := r.resolve(r.tokenizer.text[expression.start:expression.end], expression.start)
		if err != nil {
			return err
		}
		r.replace(expression, literal)
	}
	return nil
}
