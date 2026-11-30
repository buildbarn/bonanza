package codegen

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord/pr"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
)

// scalarKinds contains the kinds of the scalar types that may be used as
// the types of fields in .pr files.
var scalarKinds = map[string]protoreflect.Kind{
	"bool":     protoreflect.BoolKind,
	"int32":    protoreflect.Int32Kind,
	"int64":    protoreflect.Int64Kind,
	"uint32":   protoreflect.Uint32Kind,
	"uint64":   protoreflect.Uint64Kind,
	"sint32":   protoreflect.Sint32Kind,
	"sint64":   protoreflect.Sint64Kind,
	"fixed32":  protoreflect.Fixed32Kind,
	"fixed64":  protoreflect.Fixed64Kind,
	"sfixed32": protoreflect.Sfixed32Kind,
	"sfixed64": protoreflect.Sfixed64Kind,
	"float":    protoreflect.FloatKind,
	"double":   protoreflect.DoubleKind,
	"string":   protoreflect.StringKind,
	"bytes":    protoreflect.BytesKind,
}

// Full names of the options declared in
// pkg/proto/encoding/protorecord/protorecord.proto, which are stored in
// the schema explicitly.
const (
	linkOptionName            = "bonanza.encoding.protorecord.link"
	linkSetOptionName         = "bonanza.encoding.protorecord.link_set"
	deferredPayloadOptionName = "bonanza.encoding.protorecord.deferred_payload"
)

// PrFrontend converts the syntax trees of .pr files to the intermediate
// representation of package schema.
type PrFrontend struct {
	// Types of extensions that may be used as custom options.
	options *protoregistry.Types
}

// NewPrFrontend creates a front end for .pr files. Custom options set
// in .pr files are resolved against the provided extension types.
func NewPrFrontend(options *protoregistry.Types) *PrFrontend {
	return &PrFrontend{options: options}
}

// prFileConverter holds the state of the conversion of a single file.
type prFileConverter struct {
	frontend *PrFrontend
	file     *schema.File

	// Messages and enums that are visible from the file, keyed by
	// full name: those declared in the file and its direct imports.
	messages map[string]*schema.Message
	enums    map[string]*schema.Enum

	// Messages declared in the file, together with their syntax
	// trees, so that their contents can be converted after all
	// declarations are known.
	pending []pendingMessage
}

type pendingMessage struct {
	message *schema.Message
	syntax  *pr.Message
	// For map entry messages, the map field from which they were
	// synthesized.
	mapField *pr.MapField
}

// ConvertFile converts the syntax tree of a .pr file to the intermediate
// representation. Files that are imported must have been converted
// already, and are keyed by the pathnames used to import them.
func (f *PrFrontend) ConvertFile(syntax *pr.File, filePath string, goImportPath protogen.GoImportPath, imports map[string]*schema.File) (*schema.File, error) {
	c := prFileConverter{
		frontend: f,
		file: &schema.File{
			Path:                    filePath,
			Package:                 syntax.Package,
			GoImportPath:            goImportPath,
			GoPackageName:           protogen.GoPackageName(path.Base(string(goImportPath))),
			GeneratedFilenamePrefix: strings.TrimSuffix(filePath, path.Ext(filePath)),
		},
		messages: map[string]*schema.Message{},
		enums:    map[string]*schema.Enum{},
	}
	for _, imp := range syntax.Imports {
		imported, ok := imports[imp.Path]
		if !ok {
			return nil, imp.Position.Errorf("imported file %#v is unknown", imp.Path)
		}
		c.file.Imports = append(c.file.Imports, imported)
		for _, message := range AllMessages(imported) {
			c.messages[message.FullName] = message
		}
		for _, enum := range AllEnums(imported) {
			c.enums[enum.FullName] = enum
		}
	}

	// First pass: declare all messages and enums.
	for _, declaration := range syntax.Declarations {
		switch d := declaration.(type) {
		case *pr.Message:
			message, err := c.declareMessage(d, nil)
			if err != nil {
				return nil, err
			}
			c.file.Messages = append(c.file.Messages, message)
		case *pr.Enum:
			enum, err := c.declareEnum(d, nil)
			if err != nil {
				return nil, err
			}
			c.file.Enums = append(c.file.Enums, enum)
		}
	}

	// Second pass: convert fields, oneofs and options.
	for _, pending := range c.pending {
		var err error
		if pending.mapField != nil {
			err = c.convertMapEntry(pending.message, pending.mapField)
		} else {
			err = c.convertMessageContents(pending.message, pending.syntax)
		}
		if err != nil {
			return nil, err
		}
	}
	return c.file, nil
}

// fullName returns the full name of a declaration nested in a given
// message, or declared at the top level of the file.
func (c *prFileConverter) fullName(parent *schema.Message, name string) string {
	if parent != nil {
		return parent.FullName + "." + name
	}
	if c.file.Package == "" {
		return name
	}
	return c.file.Package + "." + name
}

// goIdent returns the Go identifier of a message or enum, which is
// derived from its full name in the same way as protogen does.
func (c *prFileConverter) goIdent(fullName string) protogen.GoIdent {
	return c.file.GoImportPath.Ident(goCamelCase(strings.TrimPrefix(fullName, c.file.Package+".")))
}

func (c *prFileConverter) checkUnique(position pr.Position, fullName string) error {
	if _, ok := c.messages[fullName]; ok {
		return position.Errorf("%s is already declared", fullName)
	}
	if _, ok := c.enums[fullName]; ok {
		return position.Errorf("%s is already declared", fullName)
	}
	return nil
}

func (c *prFileConverter) declareMessage(syntax *pr.Message, parent *schema.Message) (*schema.Message, error) {
	fullName := c.fullName(parent, syntax.Name)
	if err := c.checkUnique(syntax.Position, fullName); err != nil {
		return nil, err
	}
	message := &schema.Message{
		File:     c.file,
		Parent:   parent,
		FullName: fullName,
		GoIdent:  c.goIdent(fullName),
	}
	c.messages[fullName] = message
	c.pending = append(c.pending, pendingMessage{message: message, syntax: syntax})

	// Nested declarations. Entry messages of maps are declared at
	// the position of the map field, as is done by protoc.
	for _, element := range syntax.Elements {
		switch e := element.(type) {
		case *pr.Message:
			nested, err := c.declareMessage(e, message)
			if err != nil {
				return nil, err
			}
			message.Messages = append(message.Messages, nested)
		case *pr.Enum:
			enum, err := c.declareEnum(e, message)
			if err != nil {
				return nil, err
			}
			message.Enums = append(message.Enums, enum)
		case *pr.MapField:
			entryFullName := c.fullName(message, mapEntryName(e.Name))
			if err := c.checkUnique(e.Position, entryFullName); err != nil {
				return nil, err
			}
			entry := &schema.Message{
				File:       c.file,
				Parent:     message,
				FullName:   entryFullName,
				GoIdent:    c.goIdent(entryFullName),
				IsMapEntry: true,
			}
			c.messages[entryFullName] = entry
			c.pending = append(c.pending, pendingMessage{message: entry, mapField: e})
			message.Messages = append(message.Messages, entry)
		}
	}
	return message, nil
}

func (c *prFileConverter) declareEnum(syntax *pr.Enum, parent *schema.Message) (*schema.Enum, error) {
	fullName := c.fullName(parent, syntax.Name)
	if err := c.checkUnique(syntax.Position, fullName); err != nil {
		return nil, err
	}
	enum := &schema.Enum{
		File:     c.file,
		Parent:   parent,
		FullName: fullName,
		GoIdent:  c.goIdent(fullName),
	}
	if len(syntax.Values) == 0 || syntax.Values[0].Number != 0 {
		return nil, syntax.Position.Errorf("the first value of enum %s must be zero", fullName)
	}
	// Enum values are scoped to the message or package containing
	// the enum, as is the case for .proto. Their Go identifiers are
	// prefixed with the name of the enclosing message, or with the
	// name of the enum if it is declared at the top level.
	prefix := enum.GoIdent.GoName
	if parent != nil {
		prefix = parent.GoIdent.GoName
	}
	numbers := map[int64]struct{}{}
	for _, value := range syntax.Values {
		valueFullName := c.fullName(parent, value.Name)
		if err := c.checkUnique(value.Position, valueFullName); err != nil {
			return nil, err
		}
		if _, ok := numbers[value.Number]; ok {
			return nil, value.Position.Errorf("enum %s already has a value with number %d", fullName, value.Number)
		}
		numbers[value.Number] = struct{}{}
		// Reserve the name of the value, so that it can't be
		// used by other declarations in the same scope.
		c.enums[valueFullName] = nil
		enum.Values = append(enum.Values, &schema.EnumValue{
			Name:    value.Name,
			Number:  protoreflect.EnumNumber(value.Number),
			GoIdent: c.file.GoImportPath.Ident(prefix + "_" + value.Name),
		})
	}
	c.enums[fullName] = enum
	return enum, nil
}

// resolveType resolves the name of a message or enum, using the same
// scoping rules as .proto: the name is looked up in the scope
// containing the reference and all scopes enclosing it.
func (c *prFileConverter) resolveType(scope string, reference pr.TypeReference) (*schema.Message, *schema.Enum, error) {
	if message, enum, ok := c.lookupType(scope, reference.Name); ok {
		return message, enum, nil
	}
	return nil, nil, reference.Position.Errorf("unknown type %s", reference.Name)
}

// lookupType looks up the name of a message or enum, using the same
// scoping rules as .proto.
func (c *prFileConverter) lookupType(scope, name string) (*schema.Message, *schema.Enum, bool) {
	lookup := func(fullName string) (*schema.Message, *schema.Enum, bool) {
		if message, ok := c.messages[fullName]; ok {
			return message, nil, true
		}
		if enum, ok := c.enums[fullName]; ok && enum != nil {
			return nil, enum, true
		}
		return nil, nil, false
	}
	if fullName, ok := strings.CutPrefix(name, "."); ok {
		return lookup(fullName)
	}
	for {
		candidate := name
		if scope != "" {
			candidate = scope + "." + name
		}
		if message, enum, ok := lookup(candidate); ok {
			return message, enum, true
		}
		if scope == "" {
			return nil, nil, false
		}
		if i := strings.LastIndexByte(scope, '.'); i >= 0 {
			scope = scope[:i]
		} else {
			scope = ""
		}
	}
}

// newField creates a field of a message, whose type is resolved
// relative to the message.
func (c *prFileConverter) newField(message *schema.Message, position pr.Position, name string, number int64, typeReference pr.TypeReference) (*schema.Field, error) {
	if number < 1 || number > 62 {
		return nil, position.Errorf("field %s has number %d, while field numbers must be between 1 and 62", name, number)
	}
	field := &schema.Field{
		Parent:        message,
		Name:          name,
		FullName:      message.FullName + "." + name,
		JSONName:      jsonCamelCase(name),
		Number:        protoreflect.FieldNumber(number),
		GoName:        goCamelCase(name),
		AccessorNames: map[string]string{},
	}
	if kind, ok := scalarKinds[typeReference.Name]; ok {
		field.Kind = kind
		return field, nil
	}
	fieldMessage, fieldEnum, err := c.resolveType(message.FullName, typeReference)
	if err != nil {
		return nil, err
	}
	if fieldMessage != nil {
		field.Kind = protoreflect.MessageKind
		field.Message = fieldMessage
		field.HasPresence = true
	} else {
		field.Kind = protoreflect.EnumKind
		field.Enum = fieldEnum
	}
	return field, nil
}

func (c *prFileConverter) convertMapEntry(entry *schema.Message, mapField *pr.MapField) error {
	if _, ok := scalarKinds[mapField.KeyType.Name]; !ok || mapField.KeyType.Name == "float" || mapField.KeyType.Name == "double" || mapField.KeyType.Name == "bytes" {
		return mapField.KeyType.Position.Errorf("type %s cannot be used as the key of a map", mapField.KeyType.Name)
	}
	key, err := c.newField(entry, mapField.Position, "key", 1, mapField.KeyType)
	if err != nil {
		return err
	}
	value, err := c.newField(entry, mapField.Position, "value", 2, mapField.ValueType)
	if err != nil {
		return err
	}
	entry.Fields = []*schema.Field{key, value}
	assignGoNames(entry)
	return nil
}

func (c *prFileConverter) convertMessageContents(message *schema.Message, syntax *pr.Message) error {
	numbers := map[int64]struct{}{}
	names := map[string]struct{}{}
	addField := func(field *schema.Field, position pr.Position) error {
		if _, ok := numbers[int64(field.Number)]; ok {
			return position.Errorf("message %s already has a field with number %d", message.FullName, field.Number)
		}
		numbers[int64(field.Number)] = struct{}{}
		if _, ok := names[field.Name]; ok {
			return position.Errorf("message %s already has a field named %s", message.FullName, field.Name)
		}
		names[field.Name] = struct{}{}
		message.Fields = append(message.Fields, field)
		return nil
	}

	var messageOptions []*pr.Option
	for _, element := range syntax.Elements {
		switch e := element.(type) {
		case *pr.Field:
			field, err := c.newField(message, e.Position, e.Name, e.Number, e.Type)
			if err != nil {
				return err
			}
			field.IsList = e.Repeated
			if e.Repeated {
				field.HasPresence = false
			}
			if err := c.applyFieldOptions(field, e.Options, true); err != nil {
				return err
			}
			if err := addField(field, e.Position); err != nil {
				return err
			}
		case *pr.MapField:
			entry := c.messages[c.fullName(message, mapEntryName(e.Name))]
			field := &schema.Field{
				Parent:        message,
				Name:          e.Name,
				FullName:      message.FullName + "." + e.Name,
				JSONName:      jsonCamelCase(e.Name),
				Number:        protoreflect.FieldNumber(e.Number),
				Kind:          protoreflect.MessageKind,
				IsMap:         true,
				Message:       entry,
				GoName:        goCamelCase(e.Name),
				AccessorNames: map[string]string{},
			}
			if e.Number < 1 || e.Number > 62 {
				return e.Position.Errorf("field %s has number %d, while field numbers must be between 1 and 62", e.Name, e.Number)
			}
			if err := c.applyFieldOptions(field, e.Options, false); err != nil {
				return err
			}
			if err := addField(field, e.Position); err != nil {
				return err
			}
		case *pr.Oneof:
			oneof := &schema.Oneof{
				Parent:   message,
				Name:     e.Name,
				FullName: message.FullName + "." + e.Name,
				GoName:   goCamelCase(e.Name),
			}
			if len(e.Fields) == 0 {
				return e.Position.Errorf("oneof %s has no members", oneof.FullName)
			}
			message.Oneofs = append(message.Oneofs, oneof)
			for _, member := range e.Fields {
				field, err := c.newField(message, member.Position, member.Name, member.Number, member.Type)
				if err != nil {
					return err
				}
				field.Oneof = oneof
				field.HasPresence = true
				if err := c.applyFieldOptions(field, member.Options, false); err != nil {
					return err
				}
				if err := addField(field, member.Position); err != nil {
					return err
				}
				oneof.Fields = append(oneof.Fields, field)
			}
		case *pr.Option:
			messageOptions = append(messageOptions, e)
		}
	}
	if err := c.applyMessageOptions(message, messageOptions); err != nil {
		return err
	}
	assignGoNames(message)
	return nil
}

// resolveExtension resolves the name of a custom option, using the same
// scoping rules as for types.
func (c *prFileConverter) resolveExtension(scope string, option *pr.Option, extendee protoreflect.FullName) (protoreflect.ExtensionType, error) {
	name := option.Name.Extension
	var candidates []string
	if fullName, ok := strings.CutPrefix(name, "."); ok {
		candidates = append(candidates, fullName)
	} else {
		for {
			if scope != "" {
				candidates = append(candidates, scope+"."+name)
			} else {
				candidates = append(candidates, name)
				break
			}
			if i := strings.LastIndexByte(scope, '.'); i >= 0 {
				scope = scope[:i]
			} else {
				scope = ""
			}
		}
	}
	for _, candidate := range candidates {
		extensionType, err := c.frontend.options.FindExtensionByName(protoreflect.FullName(candidate))
		if err == nil {
			if containing := extensionType.TypeDescriptor().ContainingMessage().FullName(); containing != extendee {
				return nil, option.Position.Errorf("option %s extends %s, while it is set on a declaration that requires an extension of %s", candidate, containing, extendee)
			}
			return extensionType, nil
		}
	}
	return nil, option.Position.Errorf("unknown option %s", name)
}

// parseOptionValue parses the value of a custom option, whose type
// must be a message. Fields of type
// bonanza.encoding.protorecord.messagetype.Type
// may be assigned type names, which are resolved relative to the
// provided scope.
func (c *prFileConverter) parseOptionValue(scope string, option *pr.Option, extensionType protoreflect.ExtensionType) (protoreflect.Message, error) {
	descriptor := extensionType.TypeDescriptor()
	if descriptor.Kind() != protoreflect.MessageKind || descriptor.IsList() {
		return nil, option.Position.Errorf("option %s is not a singular message, which is not supported", descriptor.FullName())
	}
	if option.Value.Kind != pr.ValueKindMessage {
		return nil, option.Value.Position.Errorf("value of option %s must be a message literal", descriptor.FullName())
	}
	text, err := rewriteTypeNames(option.Value.Text, descriptor.Message(), func(name string) (string, error) {
		message, _, ok := c.lookupType(scope, name)
		if !ok {
			return "", fmt.Errorf("unknown message %s", name)
		}
		return message.FullName, nil
	})
	if err != nil {
		return nil, option.Value.Position.Errorf("invalid value of option %s: %s", descriptor.FullName(), err)
	}
	value := dynamicpb.NewMessage(descriptor.Message())
	if err := prototext.Unmarshal([]byte(text), value); err != nil {
		return nil, option.Value.Position.Errorf("invalid value of option %s: %s", descriptor.FullName(), err)
	}
	return value, nil
}

func sortOptions(options []schema.Option) {
	slices.SortFunc(options, func(a, b schema.Option) int { return strings.Compare(a.Name, b.Name) })
}

func (c *prFileConverter) applyMessageOptions(message *schema.Message, options []*pr.Option) error {
	for _, option := range options {
		if option.Name.Extension == "" {
			return option.Position.Errorf("option %s is not supported", option.Name)
		}
		extensionType, err := c.resolveExtension(message.FullName, option, "google.protobuf.MessageOptions")
		if err != nil {
			return err
		}
		value, err := c.parseOptionValue(message.FullName, option, extensionType)
		if err != nil {
			return err
		}
		switch name := string(extensionType.TypeDescriptor().FullName()); name {
		case linkOptionName:
			message.IsLink = true
		case linkSetOptionName:
			message.IsLinkSet = true
		default:
			message.Options = append(message.Options, schema.Option{Name: name, Value: value})
		}
	}
	sortOptions(message.Options)
	return nil
}

// applyFieldOptions applies the options set on a field. Field presence
// may only be set on singular fields that are not part of oneofs.
func (c *prFileConverter) applyFieldOptions(field *schema.Field, options []*pr.Option, allowFieldPresence bool) error {
	for _, option := range options {
		if option.Name.Builtin != "" {
			if option.Name.Builtin != "features.field_presence" {
				return option.Position.Errorf("option %s is not supported", option.Name)
			}
			if !allowFieldPresence || field.IsList || field.Kind == protoreflect.MessageKind {
				return option.Position.Errorf("field presence can only be set on singular scalar fields that are not members of oneofs")
			}
			if option.Value.Kind != pr.ValueKindIdentifier {
				return option.Value.Position.Errorf("field presence must be EXPLICIT or IMPLICIT")
			}
			switch option.Value.Text {
			case "EXPLICIT":
				field.HasPresence = true
			case "IMPLICIT":
				field.HasPresence = false
			default:
				return option.Value.Position.Errorf("field presence must be EXPLICIT or IMPLICIT")
			}
			continue
		}
		extensionType, err := c.resolveExtension(field.Parent.FullName, option, "google.protobuf.FieldOptions")
		if err != nil {
			return err
		}
		value, err := c.parseOptionValue(field.Parent.FullName, option, extensionType)
		if err != nil {
			return err
		}
		if name := string(extensionType.TypeDescriptor().FullName()); name == deferredPayloadOptionName {
			field.DeferredPayload = true
		} else {
			field.Options = append(field.Options, schema.Option{Name: name, Value: value})
		}
	}
	sortOptions(field.Options)
	return nil
}

// assignGoNames makes the Go names of the fields and oneofs of a message
// unique, in the same way as protogen does. Names that conflict with
// methods of regular messages are suffixed with an underscore.
func assignGoNames(message *schema.Message) {
	usedNames := map[string]bool{
		"Reset":               true,
		"String":              true,
		"ProtoMessage":        true,
		"Marshal":             true,
		"Unmarshal":           true,
		"ExtensionRangeArray": true,
		"ExtensionMap":        true,
		"Descriptor":          true,
	}
	makeNameUnique := func(name string, hasGetter bool) string {
		for usedNames[name] || (hasGetter && usedNames["Get"+name]) {
			name += "_"
		}
		usedNames[name] = true
		usedNames["Get"+name] = hasGetter
		return name
	}
	for _, field := range message.Fields {
		field.GoName = makeNameUnique(field.GoName, true)
		field.GoIdent = message.GoIdent.GoImportPath.Ident(message.GoIdent.GoName + "_" + field.GoName)
		if field.Oneof != nil && field.Oneof.Fields[0] == field {
			field.Oneof.GoName = makeNameUnique(field.Oneof.GoName, false)
		}
	}
}

// mapEntryName returns the name of the entry message of a map field, in
// the same way as protoc does.
func mapEntryName(fieldName string) string {
	var b strings.Builder
	upper := true
	for i := 0; i < len(fieldName); i++ {
		c := fieldName[i]
		switch {
		case c == '_':
			upper = true
		case upper && c >= 'a' && c <= 'z':
			b.WriteByte(c - 'a' + 'A')
			upper = false
		default:
			b.WriteByte(c)
			upper = false
		}
	}
	b.WriteString("Entry")
	return b.String()
}

func isASCIILower(c byte) bool {
	return 'a' <= c && c <= 'z'
}

func isASCIIDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

// goCamelCase converts a name to a Go identifier, in the same way as
// protogen does (see GoCamelCase in package
// google.golang.org/protobuf/internal/strs).
func goCamelCase(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '.' && i+1 < len(s) && isASCIILower(s[i+1]):
			// Skip over '.' in ".{{lowercase}}".
		case c == '.':
			b = append(b, '_')
		case c == '_' && (i == 0 || s[i-1] == '.'):
			// Convert initial '_' to ensure we start with a
			// capital letter.
			b = append(b, 'X')
		case c == '_' && i+1 < len(s) && isASCIILower(s[i+1]):
			// Skip over '_' in "_{{lowercase}}".
		case isASCIIDigit(c):
			b = append(b, c)
		default:
			if isASCIILower(c) {
				c -= 'a' - 'A'
			}
			b = append(b, c)
			for ; i+1 < len(s) && isASCIILower(s[i+1]); i++ {
				b = append(b, s[i+1])
			}
		}
	}
	return string(b)
}

// jsonCamelCase returns the JSON name of a field, in the same way as
// protoc does.
func jsonCamelCase(s string) string {
	var b []byte
	var wasUnderscore bool
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '_' {
			if wasUnderscore && isASCIILower(c) {
				c -= 'a' - 'A'
			}
			b = append(b, c)
		}
		wasUnderscore = c == '_'
	}
	return string(b)
}
