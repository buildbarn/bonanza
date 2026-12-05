package pr

import (
	"strconv"
	"strings"
)

type tokenKind int

const (
	tokenEOF tokenKind = iota
	tokenIdentifier
	tokenInteger
	tokenString
	tokenPunctuation
)

type token struct {
	kind     tokenKind
	text     string
	position Position
	// Comment lines that directly precede the token, each on a line
	// of its own.
	doc []string
}

type comment struct {
	line    int
	ownLine bool
	text    string
}

type lexer struct {
	filename string
	src      string
	offset   int
	line     int
	column   int
	// Line of the last token that was returned, used to determine
	// whether comments are on a line of their own.
	lastTokenLine int
	comments      []comment
}

func (l *lexer) position() Position {
	return Position{Filename: l.filename, Line: l.line, Column: l.column}
}

func (l *lexer) advance(n int) {
	for _, c := range l.src[l.offset : l.offset+n] {
		if c == '\n' {
			l.line++
			l.column = 1
		} else {
			l.column++
		}
	}
	l.offset += n
}

func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// skipSpaceAndComments skips over whitespace and comments, recording
// the comments that are encountered.
func (l *lexer) skipSpaceAndComments() {
	for l.offset < len(l.src) {
		switch c := l.src[l.offset]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			l.advance(1)
		case strings.HasPrefix(l.src[l.offset:], "//"):
			end := strings.IndexByte(l.src[l.offset:], '\n')
			if end < 0 {
				end = len(l.src) - l.offset
			}
			l.comments = append(l.comments, comment{
				line:    l.line,
				ownLine: l.line != l.lastTokenLine,
				text:    strings.TrimPrefix(l.src[l.offset:l.offset+end], "//"),
			})
			l.advance(end)
		default:
			return
		}
	}
}

// takeDoc returns the block of comments that directly precedes a token
// on a given line, and discards all comments that have been recorded.
func (l *lexer) takeDoc(line int) []string {
	end := len(l.comments)
	start := end
	for start > 0 && l.comments[start-1].ownLine && l.comments[start-1].line == line-(end-start)-1 {
		start--
	}
	var doc []string
	for _, c := range l.comments[start:end] {
		doc = append(doc, c.text)
	}
	l.comments = l.comments[:0]
	return doc
}

func (l *lexer) next() (token, error) {
	l.skipSpaceAndComments()
	position := l.position()
	if l.offset >= len(l.src) {
		return token{kind: tokenEOF, position: position}, nil
	}
	doc := l.takeDoc(position.Line)
	l.lastTokenLine = position.Line
	c := l.src[l.offset]
	switch {
	case isLetter(c):
		end := l.offset + 1
		for end < len(l.src) && (isLetter(l.src[end]) || isDigit(l.src[end])) {
			end++
		}
		text := l.src[l.offset:end]
		l.advance(end - l.offset)
		return token{kind: tokenIdentifier, text: text, position: position, doc: doc}, nil
	case isDigit(c):
		end := l.offset + 1
		for end < len(l.src) && (isLetter(l.src[end]) || isDigit(l.src[end])) {
			end++
		}
		text := l.src[l.offset:end]
		l.advance(end - l.offset)
		return token{kind: tokenInteger, text: text, position: position, doc: doc}, nil
	case c == '"':
		end := l.offset + 1
		for {
			if end >= len(l.src) || l.src[end] == '\n' {
				return token{}, position.Errorf("unterminated string literal")
			}
			if l.src[end] == '\\' {
				end += 2
				continue
			}
			if l.src[end] == '"' {
				end++
				break
			}
			end++
		}
		text, err := strconv.Unquote(l.src[l.offset:end])
		if err != nil {
			return token{}, position.Errorf("invalid string literal: %s", err)
		}
		l.advance(end - l.offset)
		return token{kind: tokenString, text: text, position: position, doc: doc}, nil
	case strings.IndexByte("{}[]()<>;,=.-", c) >= 0:
		l.advance(1)
		return token{kind: tokenPunctuation, text: string(c), position: position, doc: doc}, nil
	default:
		return token{}, position.Errorf("unexpected character %q", c)
	}
}

// scanMessageLiteral scans the contents of a message literal in text
// format, whose opening brace has already been consumed. The contents
// are returned as written, without the closing brace.
func (l *lexer) scanMessageLiteral(opening Position) (string, error) {
	start := l.offset
	depth := 0
	for l.offset < len(l.src) {
		switch c := l.src[l.offset]; c {
		case '{', '<':
			depth++
			l.advance(1)
		case '}', '>':
			if depth == 0 {
				if c != '}' {
					return "", l.position().Errorf("unbalanced %q in message literal", c)
				}
				text := l.src[start:l.offset]
				l.advance(1)
				l.lastTokenLine = l.line
				return text, nil
			}
			depth--
			l.advance(1)
		case '"', '\'':
			end := l.offset + 1
			for end < len(l.src) && l.src[end] != c && l.src[end] != '\n' {
				if l.src[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(l.src) || l.src[end] != c {
				return "", l.position().Errorf("unterminated string literal")
			}
			l.advance(end + 1 - l.offset)
		case '#':
			end := strings.IndexByte(l.src[l.offset:], '\n')
			if end < 0 {
				end = len(l.src) - l.offset
			}
			l.advance(end)
		default:
			l.advance(1)
		}
	}
	return "", opening.Errorf("unterminated message literal")
}

type parser struct {
	lexer   lexer
	current token
}

// Parse a .pr file, yielding its syntax tree.
func Parse(filename string, src []byte) (*File, error) {
	p := parser{
		lexer: lexer{
			filename: filename,
			src:      string(src),
			line:     1,
			column:   1,
		},
	}
	if err := p.advance(); err != nil {
		return nil, err
	}
	return p.parseFile()
}

// ParseTypeReference parses a type reference that is provided as a
// string (e.g., "btree.Node<Value, Summary>.Parent"), such as one
// contained in an option value. Positions in the resulting type
// reference are relative to the position at which the string starts.
func ParseTypeReference(position Position, text string) (TypeReference, error) {
	p := parser{
		lexer: lexer{
			filename: position.Filename,
			src:      text,
			line:     position.Line,
			column:   position.Column,
		},
	}
	if err := p.advance(); err != nil {
		return TypeReference{}, err
	}
	reference, err := p.parseTypeReference()
	if err != nil {
		return TypeReference{}, err
	}
	if p.current.kind != tokenEOF {
		return TypeReference{}, p.current.position.Errorf("expected end of type, got %s", p.describe())
	}
	return reference, nil
}

func (p *parser) advance() error {
	t, err := p.lexer.next()
	if err != nil {
		return err
	}
	p.current = t
	return nil
}

func (p *parser) is(text string) bool {
	return (p.current.kind == tokenPunctuation || p.current.kind == tokenIdentifier) && p.current.text == text
}

func (p *parser) expect(text string) error {
	if !p.is(text) {
		return p.current.position.Errorf("expected %q, got %s", text, p.describe())
	}
	return p.advance()
}

func (p *parser) describe() string {
	switch p.current.kind {
	case tokenEOF:
		return "end of file"
	case tokenString:
		return strconv.Quote(p.current.text)
	default:
		return "\"" + p.current.text + "\""
	}
}

func (p *parser) parseIdentifier() (string, error) {
	if p.current.kind != tokenIdentifier {
		return "", p.current.position.Errorf("expected identifier, got %s", p.describe())
	}
	name := p.current.text
	return name, p.advance()
}

// parseDottedName parses a sequence of identifiers separated by dots.
// If leadingDot is set, the name may start with a dot.
func (p *parser) parseDottedName(leadingDot bool) (string, error) {
	var name strings.Builder
	if leadingDot && p.is(".") {
		name.WriteByte('.')
		if err := p.advance(); err != nil {
			return "", err
		}
	}
	for {
		identifier, err := p.parseIdentifier()
		if err != nil {
			return "", err
		}
		name.WriteString(identifier)
		if !p.is(".") {
			return name.String(), nil
		}
		name.WriteByte('.')
		if err := p.advance(); err != nil {
			return "", err
		}
	}
}

func (p *parser) parseInteger(allowNegative bool) (int64, error) {
	position := p.current.position
	negative := false
	if allowNegative && p.is("-") {
		negative = true
		if err := p.advance(); err != nil {
			return 0, err
		}
	}
	if p.current.kind != tokenInteger {
		return 0, p.current.position.Errorf("expected integer, got %s", p.describe())
	}
	text := p.current.text
	if negative {
		text = "-" + text
	}
	value, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return 0, position.Errorf("invalid integer %s", text)
	}
	return value, p.advance()
}

func (p *parser) parseFile() (*File, error) {
	file := &File{Doc: p.current.doc}
	if err := p.expect("package"); err != nil {
		return nil, err
	}
	name, err := p.parseDottedName(false)
	if err != nil {
		return nil, err
	}
	file.Package = name
	if err := p.expect(";"); err != nil {
		return nil, err
	}
	for p.is("import") {
		position := p.current.position
		if err := p.advance(); err != nil {
			return nil, err
		}
		if p.current.kind != tokenString {
			return nil, p.current.position.Errorf("expected pathname of imported file, got %s", p.describe())
		}
		file.Imports = append(file.Imports, &Import{Position: position, Path: p.current.text})
		if err := p.advance(); err != nil {
			return nil, err
		}
		if err := p.expect(";"); err != nil {
			return nil, err
		}
	}
	for p.current.kind != tokenEOF {
		switch {
		case p.is("message"):
			message, err := p.parseMessage()
			if err != nil {
				return nil, err
			}
			file.Declarations = append(file.Declarations, message)
		case p.is("enum"):
			enum, err := p.parseEnum()
			if err != nil {
				return nil, err
			}
			file.Declarations = append(file.Declarations, enum)
		case p.is("alias"):
			alias, err := p.parseAlias()
			if err != nil {
				return nil, err
			}
			file.Declarations = append(file.Declarations, alias)
		case p.is("link"):
			link, err := p.parseLink()
			if err != nil {
				return nil, err
			}
			file.Declarations = append(file.Declarations, link)
		case p.is("extend"):
			extend, err := p.parseExtend()
			if err != nil {
				return nil, err
			}
			file.Declarations = append(file.Declarations, extend)
		default:
			return nil, p.current.position.Errorf("expected message, enum, alias, link or extend declaration, got %s", p.describe())
		}
	}
	return file, nil
}

func (p *parser) parseMessage() (*Message, error) {
	message := &Message{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("message"); err != nil {
		return nil, err
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	message.Name = name
	if message.TypeParameters, err = p.parseTypeParameters(); err != nil {
		return nil, err
	}
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	for !p.is("}") {
		var element MessageElement
		var err error
		switch {
		case p.current.kind == tokenEOF:
			return nil, p.current.position.Errorf("expected \"}\", got end of file")
		case p.is("message"):
			element, err = p.parseMessage()
		case p.is("enum"):
			element, err = p.parseEnum()
		case p.is("alias"):
			element, err = p.parseAlias()
		case p.is("link"):
			element, err = p.parseLink()
		case p.is("extend"):
			err = p.current.position.Errorf("extend blocks can only be declared at the top level of a file")
		case p.is("oneof"):
			element, err = p.parseOneof()
		case p.is("map"):
			err = p.current.position.Errorf("map fields are not supported, as repeated fields of messages sorted by key can be used instead")
		case p.is("option"):
			element, err = p.parseOptionStatement()
		default:
			element, err = p.parseField(true)
		}
		if err != nil {
			return nil, err
		}
		message.Elements = append(message.Elements, element)
	}
	return message, p.advance()
}

// parseTypeParameters parses the optional list of type parameters of a
// template or an alias, enclosed in angle brackets.
func (p *parser) parseTypeParameters() ([]*TypeParameter, error) {
	if !p.is("<") {
		return nil, nil
	}
	if err := p.advance(); err != nil {
		return nil, err
	}
	var parameters []*TypeParameter
	for {
		parameter := &TypeParameter{Position: p.current.position}
		var err error
		if parameter.Name, err = p.parseIdentifier(); err != nil {
			return nil, err
		}
		parameters = append(parameters, parameter)
		if !p.is(",") {
			break
		}
		if err := p.advance(); err != nil {
			return nil, err
		}
	}
	return parameters, p.expect(">")
}

func (p *parser) parseFieldTail(name *string, number *int64, options *[]*Option) error {
	var err error
	if *name, err = p.parseIdentifier(); err != nil {
		return err
	}
	if err := p.expect("="); err != nil {
		return err
	}
	if *number, err = p.parseInteger(false); err != nil {
		return err
	}
	if p.is("[") {
		if err := p.advance(); err != nil {
			return err
		}
		for {
			option, err := p.parseOption()
			if err != nil {
				return err
			}
			*options = append(*options, option)
			if !p.is(",") {
				break
			}
			if err := p.advance(); err != nil {
				return err
			}
		}
		if err := p.expect("]"); err != nil {
			return err
		}
	}
	return p.expect(";")
}

func (p *parser) parseTypeReference() (TypeReference, error) {
	reference := TypeReference{Position: p.current.position}
	name, err := p.parseDottedName(true)
	if err != nil {
		return TypeReference{}, err
	}
	reference.Name = name
	if !p.is("<") {
		return reference, nil
	}

	// Type arguments of a template.
	if err := p.advance(); err != nil {
		return TypeReference{}, err
	}
	for {
		argument, err := p.parseTypeReference()
		if err != nil {
			return TypeReference{}, err
		}
		reference.Arguments = append(reference.Arguments, argument)
		if !p.is(",") {
			break
		}
		if err := p.advance(); err != nil {
			return TypeReference{}, err
		}
	}
	if err := p.expect(">"); err != nil {
		return TypeReference{}, err
	}

	// Messages nested in the instance.
	if p.is(".") {
		if err := p.advance(); err != nil {
			return TypeReference{}, err
		}
		if reference.Suffix, err = p.parseDottedName(false); err != nil {
			return TypeReference{}, err
		}
	}
	return reference, nil
}

func (p *parser) parseExtend() (*Extend, error) {
	extend := &Extend{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("extend"); err != nil {
		return nil, err
	}
	extendee, err := p.parseTypeReference()
	if err != nil {
		return nil, err
	}
	extend.Extendee = extendee
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	for !p.is("}") {
		if p.current.kind == tokenEOF {
			return nil, p.current.position.Errorf("expected \"}\", got end of file")
		}
		field, err := p.parseField(true)
		if err != nil {
			return nil, err
		}
		extend.Fields = append(extend.Fields, field)
	}
	return extend, p.advance()
}

func (p *parser) parseLink() (*Link, error) {
	link := &Link{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("link"); err != nil {
		return nil, err
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	link.Name = name
	return link, p.expect(";")
}

func (p *parser) parseAlias() (*Alias, error) {
	alias := &Alias{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("alias"); err != nil {
		return nil, err
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	alias.Name = name
	if alias.TypeParameters, err = p.parseTypeParameters(); err != nil {
		return nil, err
	}
	if err := p.expect("="); err != nil {
		return nil, err
	}
	if alias.Type, err = p.parseTypeReference(); err != nil {
		return nil, err
	}
	return alias, p.expect(";")
}

func (p *parser) parseField(allowRepeated bool) (*Field, error) {
	field := &Field{Position: p.current.position, Doc: p.current.doc}
	if allowRepeated && p.is("repeated") {
		field.Repeated = true
		if err := p.advance(); err != nil {
			return nil, err
		}
	}
	fieldType, err := p.parseTypeReference()
	if err != nil {
		return nil, err
	}
	field.Type = fieldType
	if err := p.parseFieldTail(&field.Name, &field.Number, &field.Options); err != nil {
		return nil, err
	}
	return field, nil
}

func (p *parser) parseOneof() (*Oneof, error) {
	oneof := &Oneof{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("oneof"); err != nil {
		return nil, err
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	oneof.Name = name
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	for !p.is("}") {
		if p.current.kind == tokenEOF {
			return nil, p.current.position.Errorf("expected \"}\", got end of file")
		}
		if p.is("repeated") {
			return nil, p.current.position.Errorf("members of oneofs cannot be repeated fields")
		}
		field, err := p.parseField(false)
		if err != nil {
			return nil, err
		}
		oneof.Fields = append(oneof.Fields, field)
	}
	return oneof, p.advance()
}

func (p *parser) parseEnum() (*Enum, error) {
	enum := &Enum{Position: p.current.position, Doc: p.current.doc}
	if err := p.expect("enum"); err != nil {
		return nil, err
	}
	name, err := p.parseIdentifier()
	if err != nil {
		return nil, err
	}
	enum.Name = name
	if err := p.expect("{"); err != nil {
		return nil, err
	}
	for !p.is("}") {
		if p.current.kind == tokenEOF {
			return nil, p.current.position.Errorf("expected \"}\", got end of file")
		}
		value := &EnumValue{Position: p.current.position, Doc: p.current.doc}
		if value.Name, err = p.parseIdentifier(); err != nil {
			return nil, err
		}
		if err := p.expect("="); err != nil {
			return nil, err
		}
		if value.Number, err = p.parseInteger(true); err != nil {
			return nil, err
		}
		if err := p.expect(";"); err != nil {
			return nil, err
		}
		enum.Values = append(enum.Values, value)
	}
	return enum, p.advance()
}

func (p *parser) parseOptionStatement() (*Option, error) {
	if err := p.expect("option"); err != nil {
		return nil, err
	}
	option, err := p.parseOption()
	if err != nil {
		return nil, err
	}
	return option, p.expect(";")
}

func (p *parser) parseOption() (*Option, error) {
	option := &Option{Position: p.current.position}
	if p.is("(") {
		if err := p.advance(); err != nil {
			return nil, err
		}
		name, err := p.parseDottedName(true)
		if err != nil {
			return nil, err
		}
		option.Name.Extension = name
		if err := p.expect(")"); err != nil {
			return nil, err
		}
	} else {
		name, err := p.parseDottedName(false)
		if err != nil {
			return nil, err
		}
		option.Name.Builtin = name
	}
	if err := p.expect("="); err != nil {
		return nil, err
	}
	value, err := p.parseValue()
	if err != nil {
		return nil, err
	}
	option.Value = value
	return option, nil
}

func (p *parser) parseValue() (Value, error) {
	value := Value{Position: p.current.position}
	switch {
	case p.is("{"):
		// Message literals are scanned as a whole, as their
		// contents are parsed as text format.
		text, err := p.lexer.scanMessageLiteral(p.current.position)
		if err != nil {
			return Value{}, err
		}
		value.Kind = ValueKindMessage
		value.Text = text
	case p.current.kind == tokenString:
		value.Kind = ValueKindString
		value.Text = p.current.text
	case p.current.kind == tokenIdentifier || p.is("."):
		// Identifiers may be the start of a type expression.
		reference, err := p.parseTypeReference()
		if err != nil {
			return Value{}, err
		}
		if reference.IsPlainName() && !strings.Contains(reference.Name, ".") {
			value.Kind = ValueKindIdentifier
			value.Text = reference.Name
		} else {
			value.Kind = ValueKindType
			value.Text = reference.String()
			value.Type = reference
		}
		return value, nil
	case p.current.kind == tokenInteger || p.is("-"):
		number, err := p.parseInteger(true)
		if err != nil {
			return Value{}, err
		}
		value.Kind = ValueKindInteger
		value.Text = strconv.FormatInt(number, 10)
		return value, nil
	default:
		return Value{}, p.current.position.Errorf("expected option value, got %s", p.describe())
	}
	return value, p.advance()
}
