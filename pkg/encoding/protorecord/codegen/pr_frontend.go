package codegen

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"bonanza.build/pkg/encoding/protorecord/pr"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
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
	deferredPayloadOptionName       = "bonanza.encoding.protorecord.deferred_payload"
	notDirectlyEmbeddableOptionName = "bonanza.encoding.protorecord.not_directly_embeddable"
)

// PrFrontend converts the syntax trees of .pr files to the intermediate
// representation of package schema.
type PrFrontend struct {
	// Types of extensions that may be used as custom options.
	options *protoregistry.Types
	// Variants of the descriptors of options, used to parse option
	// values set in templates.
	abstractDescriptors abstractDescriptors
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

	// Messages, enums and aliases that are visible from the file,
	// keyed by full name: those declared in the file and its direct
	// imports.
	messages map[string]*schema.Message
	enums    map[string]*schema.Enum
	aliases  map[string]*aliasState
	// Options declared in the file.
	extensions map[string]struct{}

	// Messages declared in the file, together with their syntax
	// trees, so that their contents can be converted after all
	// declarations are known.
	pending []pendingMessage
	// Positions of messages declared in the file, used to report
	// errors that are detected after conversion.
	positions map[*schema.Message]pr.Position
	// Type expressions contained in the values of options set on
	// messages and their fields, used to determine whether messages
	// nested in templates depend on type parameters.
	optionTypes map[*schema.Message][]*schema.TypeExpression
}

// aliasState tracks the resolution of an alias. Aliases are resolved on
// demand, as they may refer to other aliases declared later on.
type aliasState struct {
	alias     *schema.Alias
	syntax    *pr.Alias
	resolving bool
}

type pendingMessage struct {
	message *schema.Message
	syntax  *pr.Message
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
		messages:    map[string]*schema.Message{},
		enums:       map[string]*schema.Enum{},
		aliases:     map[string]*aliasState{},
		extensions:  map[string]struct{}{},
		positions:   map[*schema.Message]pr.Position{},
		optionTypes: map[*schema.Message][]*schema.TypeExpression{},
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
		for _, alias := range AllAliases(imported) {
			c.aliases[alias.FullName] = &aliasState{alias: alias}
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
		case *pr.Alias:
			alias, err := c.declareAlias(d, nil)
			if err != nil {
				return nil, err
			}
			c.file.Aliases = append(c.file.Aliases, alias)
		case *pr.Link:
			link, err := c.declareLink(d, nil)
			if err != nil {
				return nil, err
			}
			c.file.Messages = append(c.file.Messages, link)
		}
	}

	// Second pass: convert aliases, extensions, fields, oneofs and
	// options. Extensions are converted before options are, so
	// that options declared in the file can be set in the file.
	for _, alias := range AllAliases(c.file) {
		if _, err := c.resolveAlias(c.aliases[alias.FullName]); err != nil {
			return nil, err
		}
	}
	for _, declaration := range syntax.Declarations {
		if d, ok := declaration.(*pr.Extend); ok {
			if err := c.convertExtend(d); err != nil {
				return nil, err
			}
		}
	}
	for _, pending := range c.pending {
		if err := c.convertMessageContents(pending.message, pending.syntax); err != nil {
			return nil, err
		}
	}
	for _, message := range AllMessages(c.file) {
		if len(message.TypeParameters) > 0 {
			if err := c.checkNestedMessagesDependOnTypeParameters(message); err != nil {
				return nil, err
			}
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
	if _, ok := c.aliases[fullName]; ok {
		return position.Errorf("%s is already declared", fullName)
	}
	if _, ok := c.extensions[fullName]; ok {
		return position.Errorf("%s is already declared", fullName)
	}
	return nil
}

// declareTypeParameters converts the type parameters declared by a
// template or an alias. The caller is responsible for setting the
// template or alias to which they belong.
func declareTypeParameters(syntax []*pr.TypeParameter, owner string) ([]*schema.TypeParameter, error) {
	names := map[string]struct{}{}
	parameters := make([]*schema.TypeParameter, 0, len(syntax))
	for _, parameter := range syntax {
		// Type parameters are lowered to Go type parameters.
		// Requiring them to start with an upper case letter
		// prevents them from colliding with identifiers used by
		// generated code.
		if c := parameter.Name[0]; c < 'A' || c > 'Z' {
			return nil, parameter.Position.Errorf("type parameter %s of %s must start with an upper case letter", parameter.Name, owner)
		}
		if _, ok := names[parameter.Name]; ok {
			return nil, parameter.Position.Errorf("%s already has a type parameter named %s", owner, parameter.Name)
		}
		names[parameter.Name] = struct{}{}
		parameters = append(parameters, &schema.TypeParameter{
			Name:  parameter.Name,
			Index: len(parameters),
		})
	}
	return parameters, nil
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
	if len(syntax.TypeParameters) > 0 {
		if template := parent.Template(); template != nil {
			return nil, syntax.Position.Errorf("message %s is nested in template %s, meaning it cannot declare type parameters of its own", fullName, template.FullName)
		}
		var err error
		if message.TypeParameters, err = declareTypeParameters(syntax.TypeParameters, "template "+fullName); err != nil {
			return nil, err
		}
		for _, parameter := range message.TypeParameters {
			parameter.Template = message
		}
	}
	c.messages[fullName] = message
	c.positions[message] = syntax.Position
	c.pending = append(c.pending, pendingMessage{message: message, syntax: syntax})

	// Nested declarations.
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
		case *pr.Alias:
			alias, err := c.declareAlias(e, message)
			if err != nil {
				return nil, err
			}
			message.Aliases = append(message.Aliases, alias)
		case *pr.Link:
			link, err := c.declareLink(e, message)
			if err != nil {
				return nil, err
			}
			message.Messages = append(message.Messages, link)
		}
	}
	return message, nil
}

// declareLink declares a link at the top level of the file, or nested
// in a message. Links are represented as messages that don't declare
// any fields, having IsLink set.
func (c *prFileConverter) declareLink(syntax *pr.Link, parent *schema.Message) (*schema.Message, error) {
	fullName := c.fullName(parent, syntax.Name)
	if err := c.checkUnique(syntax.Position, fullName); err != nil {
		return nil, err
	}
	if template := parent.Template(); template != nil {
		// Links can't depend on type parameters, meaning they
		// would be duplicated for every instance.
		return nil, syntax.Position.Errorf("link %s cannot be nested in template %s, and needs to be declared outside of it", fullName, template.FullName)
	}
	link := &schema.Message{
		File:     c.file,
		Parent:   parent,
		FullName: fullName,
		GoIdent:  c.goIdent(fullName),
		IsLink:   true,
	}
	c.messages[fullName] = link
	c.positions[link] = syntax.Position
	return link, nil
}

// declareAlias declares an alias at the top level of the file, or
// nested in a message. Its type expression is resolved later on, as it
// may refer to declarations that follow it.
func (c *prFileConverter) declareAlias(syntax *pr.Alias, parent *schema.Message) (*schema.Alias, error) {
	fullName := c.fullName(parent, syntax.Name)
	if err := c.checkUnique(syntax.Position, fullName); err != nil {
		return nil, err
	}
	if template := parent.Template(); template != nil {
		return nil, syntax.Position.Errorf("alias %s cannot be nested in template %s, and needs to be declared outside of it", fullName, template.FullName)
	}
	alias := &schema.Alias{
		File:     c.file,
		Parent:   parent,
		FullName: fullName,
		GoIdent:  c.goIdent(fullName),
	}
	var err error
	if alias.TypeParameters, err = declareTypeParameters(syntax.TypeParameters, "alias "+fullName); err != nil {
		return nil, err
	}
	for _, parameter := range alias.TypeParameters {
		parameter.Alias = alias
	}
	c.aliases[fullName] = &aliasState{alias: alias, syntax: syntax}
	return alias, nil
}

func (c *prFileConverter) declareEnum(syntax *pr.Enum, parent *schema.Message) (*schema.Enum, error) {
	fullName := c.fullName(parent, syntax.Name)
	if err := c.checkUnique(syntax.Position, fullName); err != nil {
		return nil, err
	}
	if template := parent.Template(); template != nil {
		// Enums can't depend on type parameters, meaning they
		// would be duplicated for every instance.
		return nil, syntax.Position.Errorf("enum %s cannot be nested in template %s, and needs to be declared outside of it", fullName, template.FullName)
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

// lookupResult is the declaration to which a name refers.
type lookupResult struct {
	message *schema.Message
	enum    *schema.Enum
	alias   *aliasState
}

// lookupType looks up the name of a message, enum or alias, using the
// same scoping rules as .proto: the name is looked up in the scope
// containing the reference and all scopes enclosing it.
func (c *prFileConverter) lookupType(scope, name string) (lookupResult, bool) {
	lookup := func(fullName string) (lookupResult, bool) {
		if message, ok := c.messages[fullName]; ok {
			return lookupResult{message: message}, true
		}
		if enum, ok := c.enums[fullName]; ok && enum != nil {
			return lookupResult{enum: enum}, true
		}
		if alias, ok := c.aliases[fullName]; ok {
			return lookupResult{alias: alias}, true
		}
		return lookupResult{}, false
	}
	if fullName, ok := strings.CutPrefix(name, "."); ok {
		return lookup(fullName)
	}
	for {
		candidate := name
		if scope != "" {
			candidate = scope + "." + name
		}
		if result, ok := lookup(candidate); ok {
			return result, true
		}
		if scope == "" {
			return lookupResult{}, false
		}
		if i := strings.LastIndexByte(scope, '.'); i >= 0 {
			scope = scope[:i]
		} else {
			scope = ""
		}
	}
}

// typeContext describes where a type reference occurs: the scope in
// which names are resolved, and the template or alias containing the
// reference, whose type parameters are in scope.
type typeContext struct {
	scope    string
	template *schema.Message
	alias    *schema.Alias
}

// typeParameters returns the type parameters that are in scope.
func (context typeContext) typeParameters() []*schema.TypeParameter {
	if context.template != nil {
		return context.template.TypeParameters
	}
	if context.alias != nil {
		return context.alias.TypeParameters
	}
	return nil
}

func messageTypeContext(message *schema.Message) typeContext {
	return typeContext{scope: message.FullName, template: message.Template()}
}

// typeParameterExpressions returns type expressions referring to the
// type parameters of a template, in declaration order. These are the
// arguments of the template if it, or a message nested in it, is
// referred to from within the template.
func typeParameterExpressions(template *schema.Message) []*schema.TypeExpression {
	expressions := make([]*schema.TypeExpression, 0, len(template.TypeParameters))
	for _, parameter := range template.TypeParameters {
		expressions = append(expressions, &schema.TypeExpression{Parameter: parameter})
	}
	return expressions
}

// resolveAlias returns the type expression for which an alias is
// declared.
func (c *prFileConverter) resolveAlias(state *aliasState) (*schema.TypeExpression, error) {
	if state.alias.Type != nil {
		return state.alias.Type, nil
	}
	if state.resolving {
		return nil, state.syntax.Position.Errorf("alias %s refers to itself", state.alias.FullName)
	}
	state.resolving = true
	scope := c.file.Package
	if parent := state.alias.Parent; parent != nil {
		scope = parent.FullName
	}
	expression, err := c.resolveMessageType(typeContext{scope: scope, alias: state.alias}, state.syntax.Type)
	if err != nil {
		return nil, err
	}
	if expression.Parameter != nil {
		return nil, state.syntax.Type.Position.Errorf("alias %s refers to type parameter %s, while aliases can only be declared for instances of templates", state.alias.FullName, expression.Parameter.Name)
	}
	if len(expression.Arguments) == 0 {
		return nil, state.syntax.Type.Position.Errorf("alias %s refers to %s, while aliases can only be declared for instances of templates", state.alias.FullName, expression.Message.FullName)
	}
	state.alias.Type = expression
	state.resolving = false
	return expression, nil
}

// substituteTypeParameters replaces the type parameters of an alias
// contained in a type expression with the type arguments with which
// the alias is used.
func substituteTypeParameters(expression *schema.TypeExpression, alias *schema.Alias, arguments []*schema.TypeExpression) *schema.TypeExpression {
	if expression.Parameter != nil {
		if expression.Parameter.Alias == alias {
			return arguments[expression.Parameter.Index]
		}
		return expression
	}
	if len(expression.Arguments) == 0 {
		return expression
	}
	substituted := &schema.TypeExpression{Message: expression.Message}
	for _, argument := range expression.Arguments {
		substituted.Arguments = append(substituted.Arguments, substituteTypeParameters(argument, alias, arguments))
	}
	return substituted
}

// resolveNested resolves a message nested in an instance of a template,
// such as "Parent" in "Node<A, B>.Parent".
func (c *prFileConverter) resolveNested(reference pr.TypeReference, instance *schema.TypeExpression, suffix string) (*schema.TypeExpression, error) {
	if instance.Parameter != nil || len(instance.Arguments) == 0 {
		return nil, reference.Position.Errorf("%s does not refer to an instance of a template, meaning no messages nested in it can be referred to", reference.String())
	}
	nested, ok := c.messages[instance.Message.FullName+"."+suffix]
	if !ok {
		return nil, reference.Position.Errorf("%s does not contain a message named %s", instance.Message.FullName, suffix)
	}
	return &schema.TypeExpression{Message: nested, Arguments: instance.Arguments}, nil
}

// resolveMessageType resolves a reference to a message type, which may
// be a type parameter, a message, an alias, or an instance of a
// template.
func (c *prFileConverter) resolveMessageType(context typeContext, reference pr.TypeReference) (*schema.TypeExpression, error) {
	// Type parameters of the enclosing template or alias take
	// precedence over other declarations.
	if !strings.Contains(reference.Name, ".") {
		for _, parameter := range context.typeParameters() {
			if parameter.Name == reference.Name {
				if !reference.IsPlainName() {
					return nil, reference.Position.Errorf("type parameter %s cannot have type arguments", reference.Name)
				}
				return &schema.TypeExpression{Parameter: parameter}, nil
			}
		}
	}

	result, ok := c.lookupType(context.scope, reference.Name)
	suffix := ""
	if !ok {
		// The name may refer to a message nested in an instance
		// that is named by an alias (e.g., "ValueList.Parent").
		for i := strings.LastIndexByte(reference.Name, '.'); i > 0; i = strings.LastIndexByte(reference.Name[:i], '.') {
			if prefix, ok := c.lookupType(context.scope, reference.Name[:i]); ok && prefix.alias != nil {
				result, suffix = prefix, reference.Name[i+1:]
				break
			}
		}
		if result.alias == nil {
			return nil, reference.Position.Errorf("unknown type %s", reference.Name)
		}
	}

	switch {
	case result.enum != nil:
		return nil, reference.Position.Errorf("%s is an enum, while a message is expected", reference.Name)
	case result.alias != nil:
		expression, err := c.resolveAlias(result.alias)
		if err != nil {
			return nil, err
		}
		alias := result.alias.alias
		if len(alias.TypeParameters) == 0 {
			if !reference.IsPlainName() {
				return nil, reference.Position.Errorf("alias %s cannot have type arguments", reference.Name)
			}
		} else {
			if suffix != "" || reference.IsPlainName() {
				return nil, reference.Position.Errorf("alias %s requires type arguments", alias.FullName)
			}
			if len(reference.Arguments) != len(alias.TypeParameters) {
				return nil, reference.Position.Errorf("alias %s has %d type parameters, while %d type arguments are provided", alias.FullName, len(alias.TypeParameters), len(reference.Arguments))
			}
			arguments := make([]*schema.TypeExpression, 0, len(reference.Arguments))
			for _, argumentReference := range reference.Arguments {
				argument, err := c.resolveTypeArgument(context, argumentReference)
				if err != nil {
					return nil, err
				}
				arguments = append(arguments, argument)
			}
			expression = substituteTypeParameters(expression, alias, arguments)
			suffix = reference.Suffix
		}
		if suffix != "" {
			return c.resolveNested(reference, expression, suffix)
		}
		return expression, nil
	}

	message := result.message
	if reference.IsPlainName() {
		if len(message.TypeParameters) > 0 {
			return nil, reference.Position.Errorf("template %s requires type arguments", message.FullName)
		}
		if template := message.Template(); template != nil {
			// Messages nested in a template can be referred
			// to from within the template, in which case
			// the instance is the one having the template's
			// own type parameters as arguments.
			if template != context.template {
				return nil, reference.Position.Errorf("message %s is nested in template %s, meaning it can only be referred to through an instance of the template", message.FullName, template.FullName)
			}
			return &schema.TypeExpression{Message: message, Arguments: typeParameterExpressions(template)}, nil
		}
		return &schema.TypeExpression{Message: message}, nil
	}

	if len(message.TypeParameters) == 0 {
		return nil, reference.Position.Errorf("message %s is not a template, meaning it cannot have type arguments", message.FullName)
	}
	if len(reference.Arguments) != len(message.TypeParameters) {
		return nil, reference.Position.Errorf("template %s has %d type parameters, while %d type arguments are provided", message.FullName, len(message.TypeParameters), len(reference.Arguments))
	}
	expression := &schema.TypeExpression{Message: message}
	for _, argumentReference := range reference.Arguments {
		argument, err := c.resolveTypeArgument(context, argumentReference)
		if err != nil {
			return nil, err
		}
		expression.Arguments = append(expression.Arguments, argument)
	}
	if reference.Suffix != "" {
		return c.resolveNested(reference, expression, reference.Suffix)
	}
	return expression, nil
}

// resolveTypeArgument resolves a type argument of a template or an
// alias. Links cannot be used as type arguments, as code generated for
// templates accesses the values of fields whose type is a type
// parameter through views, while links don't have any.
func (c *prFileConverter) resolveTypeArgument(context typeContext, reference pr.TypeReference) (*schema.TypeExpression, error) {
	argument, err := c.resolveMessageType(context, reference)
	if err != nil {
		return nil, err
	}
	if argument.Message != nil && argument.Message.IsLink {
		return nil, reference.Position.Errorf("%s is a link, which cannot be used as a type argument", argument.Message.FullName)
	}
	return argument, nil
}

// checkNestedMessagesDependOnTypeParameters returns an error if a
// template contains nested messages that don't depend on its type
// parameters. As nested messages are copied into every instance, these
// would be duplicated, and need to be declared outside of the template.
func (c *prFileConverter) checkNestedMessagesDependOnTypeParameters(template *schema.Message) error {
	var nested []*schema.Message
	var walk func(messages []*schema.Message)
	walk = func(messages []*schema.Message) {
		for _, message := range messages {
			nested = append(nested, message)
			walk(message.Messages)
		}
	}
	walk(template.Messages)

	// Determine which nested messages depend on the type
	// parameters, by propagating dependencies until a fixed point
	// is reached.
	depends := map[*schema.Message]bool{}
	var expressionDepends func(expression *schema.TypeExpression) bool
	expressionDepends = func(expression *schema.TypeExpression) bool {
		switch {
		case expression.Parameter != nil, expression.Message == template:
			return true
		case expression.Message != nil && expression.Message.Template() == template:
			return depends[expression.Message]
		}
		for _, argument := range expression.Arguments {
			if expressionDepends(argument) {
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for _, message := range nested {
			if depends[message] {
				continue
			}
			for _, field := range message.Fields {
				if field.Kind == protoreflect.MessageKind && expressionDepends(field.Type()) {
					depends[message] = true
					changed = true
					break
				}
			}
			for _, expression := range c.optionTypes[message] {
				if !depends[message] && expressionDepends(expression) {
					depends[message] = true
					changed = true
				}
			}
		}
	}

	for _, message := range nested {
		if !depends[message] {
			return c.positions[message].Errorf("message %s is nested in template %s, but does not depend on its type parameters, meaning it needs to be declared outside of the template", message.FullName, template.FullName)
		}
	}
	return nil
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
	context := messageTypeContext(message)
	if typeReference.IsPlainName() {
		if kind, ok := scalarKinds[typeReference.Name]; ok {
			field.Kind = kind
			return field, nil
		}
		if result, ok := c.lookupType(context.scope, typeReference.Name); ok && result.enum != nil {
			field.Kind = protoreflect.EnumKind
			field.Enum = result.enum
			return field, nil
		}
	}
	expression, err := c.resolveMessageType(context, typeReference)
	if err != nil {
		return nil, err
	}
	field.Kind = protoreflect.MessageKind
	field.TypeParameter = expression.Parameter
	field.Message = expression.Message
	field.TypeArguments = expression.Arguments
	field.HasPresence = true
	return field, nil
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
// must be a message. Options and fields of type
// bonanza.encoding.protorecord.messagetype.Type
// may be assigned type expressions, which are resolved in the same way
// as the types of fields of the provided message. If the message is a
// template or nested in one, type expressions may refer to its type
// parameters.
func (c *prFileConverter) parseOptionValue(message *schema.Message, option *pr.Option, extensionType protoreflect.ExtensionType) (protoreflect.Message, error) {
	context := messageTypeContext(message)
	descriptor := extensionType.TypeDescriptor()
	if descriptor.Kind() != protoreflect.MessageKind || descriptor.IsList() {
		return nil, option.Position.Errorf("option %s is not a singular message, which is not supported", descriptor.FullName())
	}
	isType := descriptor.Message().FullName() == typeMessageName
	switch option.Value.Kind {
	case pr.ValueKindMessage:
	case pr.ValueKindIdentifier, pr.ValueKindType:
		if !isType {
			return nil, option.Value.Position.Errorf("value of option %s must be a message literal", descriptor.FullName())
		}
	default:
		if isType {
			return nil, option.Value.Position.Errorf("value of option %s must be a type or a message literal", descriptor.FullName())
		}
		return nil, option.Value.Position.Errorf("value of option %s must be a message literal", descriptor.FullName())
	}
	// Within templates, type expressions may refer to type
	// parameters, which requires a variant of the descriptor of the
	// option.
	messageDescriptor := descriptor.Message()
	if context.template != nil {
		var err error
		if messageDescriptor, err = c.frontend.abstractDescriptors.get(messageDescriptor); err != nil {
			return nil, option.Position.Errorf("%s", err)
		}
	}

	// Options of type Type may be assigned a type expression
	// directly, as opposed to a message literal.
	if option.Value.Kind != pr.ValueKindMessage {
		reference := option.Value.Type
		if option.Value.Kind == pr.ValueKindIdentifier {
			reference = pr.TypeReference{Position: option.Value.Position, Name: option.Value.Text}
		}
		resolved, err := c.resolveMessageType(context, reference)
		if err != nil {
			return nil, err
		}
		c.optionTypes[message] = append(c.optionTypes[message], resolved)
		value := dynamicpb.NewMessage(messageDescriptor)
		if err := prototext.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(typeLiteral(resolved), "{"), "}")), value); err != nil {
			return nil, option.Value.Position.Errorf("invalid value of option %s: %s", descriptor.FullName(), err)
		}
		return value, nil
	}

	// Errors that occur while resolving type expressions are
	// reported at the position of the type expression.
	var resolveErr error
	text, err := rewriteTypeNames(option.Value.Text, messageDescriptor, func(expression string, offset int) (string, error) {
		reference, err := pr.ParseTypeReference(textPosition(option.Value, offset), expression)
		if err == nil {
			var resolved *schema.TypeExpression
			if resolved, err = c.resolveMessageType(context, reference); err == nil {
				c.optionTypes[message] = append(c.optionTypes[message], resolved)
				return typeLiteral(resolved), nil
			}
		}
		resolveErr = err
		return "", err
	})
	if resolveErr != nil {
		return nil, resolveErr
	}
	if err != nil {
		return nil, option.Value.Position.Errorf("invalid value of option %s: %s", descriptor.FullName(), err)
	}
	value := dynamicpb.NewMessage(messageDescriptor)
	if err := prototext.Unmarshal([]byte(text), value); err != nil {
		return nil, option.Value.Position.Errorf("invalid value of option %s: %s", descriptor.FullName(), err)
	}
	return value, nil
}

// textPosition returns the position of a character contained in the
// text of a message literal assigned to an option, given its offset.
func textPosition(value pr.Value, offset int) pr.Position {
	// The text starts after the opening brace.
	position := value.Position
	position.Column++
	for _, c := range value.Text[:offset] {
		if c == '\n' {
			position.Line++
			position.Column = 1
		} else {
			position.Column++
		}
	}
	return position
}

// typeLiteral returns a message literal in text format of type
// bonanza.encoding.protorecord.messagetype.Type, describing the type to
// which a type expression refers. Type parameters are described using
// the field that is only present in the variant of Type used to parse
// option values set in templates.
func typeLiteral(expression *schema.TypeExpression) string {
	if expression.Parameter != nil {
		return "{ " + typeParameterFieldName + ": " + strconv.Itoa(expression.Parameter.Index) + " }"
	}
	var chain []*schema.Message
	for m := expression.Message; m != nil; m = m.Parent {
		chain = append([]*schema.Message{m}, chain...)
	}
	var b strings.Builder
	b.WriteString("{ package: ")
	b.WriteString(strconv.Quote(expression.Message.File.Package))
	for _, m := range chain {
		b.WriteString(" messages { name: ")
		b.WriteString(strconv.Quote(m.FullName[strings.LastIndexByte(m.FullName, '.')+1:]))
		if len(m.TypeParameters) > 0 {
			for _, argument := range expression.Arguments {
				b.WriteString(" arguments ")
				b.WriteString(typeLiteral(argument))
			}
		}
		b.WriteString(" }")
	}
	b.WriteString(" }")
	return b.String()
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
		value, err := c.parseOptionValue(message, option, extensionType)
		if err != nil {
			return err
		}
		switch name := string(extensionType.TypeDescriptor().FullName()); name {
		case notDirectlyEmbeddableOptionName:
			message.NotDirectlyEmbeddable = true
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
		value, err := c.parseOptionValue(field.Parent, option, extensionType)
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

// convertExtend converts an extend block, declaring custom options. As
// values of options are parsed using protobuf-go, the types of options
// must be messages declared in .proto files. The options are registered
// in the set of option types of the front end, so that files importing
// this file may use them.
func (c *prFileConverter) convertExtend(syntax *pr.Extend) error {
	extendee := strings.TrimPrefix(syntax.Extendee.Name, ".")
	if !syntax.Extendee.IsPlainName() || (extendee != "google.protobuf.MessageOptions" && extendee != "google.protobuf.FieldOptions") {
		return syntax.Extendee.Position.Errorf("only google.protobuf.MessageOptions and google.protobuf.FieldOptions can be extended, not %s", syntax.Extendee.String())
	}

	// Construct a descriptor of a file containing the extensions,
	// which can be resolved against the files declaring the types
	// of the extensions.
	files := &protoregistry.Files{}
	var registerFile func(file protoreflect.FileDescriptor) error
	registerFile = func(file protoreflect.FileDescriptor) error {
		if _, err := files.FindFileByPath(file.Path()); err == nil {
			return nil
		}
		imports := file.Imports()
		for i := range imports.Len() {
			if err := registerFile(imports.Get(i).FileDescriptor); err != nil {
				return err
			}
		}
		return files.RegisterFile(file)
	}
	fileDescriptor := &descriptorpb.FileDescriptorProto{
		Name:    proto.String(c.file.Path),
		Package: proto.String(c.file.Package),
		Syntax:  proto.String("proto3"),
	}
	dependencies := map[string]struct{}{}
	addDependency := func(file protoreflect.FileDescriptor) error {
		if err := registerFile(file); err != nil {
			return err
		}
		if _, ok := dependencies[file.Path()]; !ok {
			dependencies[file.Path()] = struct{}{}
			fileDescriptor.Dependency = append(fileDescriptor.Dependency, file.Path())
		}
		return nil
	}
	var extensions []*schema.Extension
	for _, field := range syntax.Fields {
		fullName := c.fullName(nil, field.Name)
		if err := c.checkUnique(field.Position, fullName); err != nil {
			return err
		}
		if field.Repeated {
			return field.Position.Errorf("option %s is repeated, while only singular options are supported", fullName)
		}
		if len(field.Options) > 0 {
			return field.Options[0].Position.Errorf("options cannot be set on option %s", fullName)
		}
		if field.Number < 1 || field.Number > int64(protowire.MaxValidNumber) {
			return field.Position.Errorf("option %s has number %d, while option numbers must be between 1 and %d", fullName, field.Number, protowire.MaxValidNumber)
		}
		expression, err := c.resolveMessageType(typeContext{scope: c.file.Package}, field.Type)
		if err != nil {
			return err
		}
		message := expression.Message
		if message == nil || message.Desc == nil {
			return field.Type.Position.Errorf("option %s has type %s, while the types of options must be messages declared in .proto files", fullName, field.Type.String())
		}
		if err := addDependency(message.Desc.ParentFile()); err != nil {
			return err
		}
		fileDescriptor.Extension = append(fileDescriptor.Extension, &descriptorpb.FieldDescriptorProto{
			Name:     proto.String(field.Name),
			Number:   proto.Int32(int32(field.Number)),
			Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
			Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
			TypeName: proto.String("." + string(message.Desc.FullName())),
			Extendee: proto.String("." + extendee),
			JsonName: proto.String(jsonCamelCase(field.Name)),
		})
		extensions = append(extensions, &schema.Extension{
			FullName: fullName,
			GoIdent:  c.file.GoImportPath.Ident("E_" + goCamelCase(field.Name)),
			Extendee: extendee,
			Kind:     protoreflect.MessageKind,
			Message:  message,
		})
	}
	if err := addDependency(descriptorpb.File_google_protobuf_descriptor_proto); err != nil {
		return err
	}
	file, err := protodesc.NewFile(fileDescriptor, files)
	if err != nil {
		return syntax.Position.Errorf("invalid options: %s", err)
	}
	for i := range file.Extensions().Len() {
		if err := c.frontend.options.RegisterExtension(dynamicpb.NewExtensionType(file.Extensions().Get(i))); err != nil {
			return syntax.Fields[i].Position.Errorf("cannot register option %s: %s", extensions[i].FullName, err)
		}
		c.extensions[extensions[i].FullName] = struct{}{}
	}
	c.file.Extensions = append(c.file.Extensions, extensions...)
	return nil
}
