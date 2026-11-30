package view

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// encodeOptions converts the values of custom options to the record
// layout, so that they can be embedded into descriptors. For options
// set on templates and messages nested in them, the locations of type
// expressions referring to type parameters are recorded as well.
func encodeOptions(options []schema.Option, isGeneric bool) ([]codegen.OptionData, error) {
	var data []codegen.OptionData
	for _, option := range options {
		value, err := codegen.MarshalRecord(option.Value)
		if err != nil {
			return nil, fmt.Errorf("option %s: %w", option.Name, err)
		}
		optionData := codegen.OptionData{Name: option.Name, Value: value}
		if isGeneric {
			optionData.TypeExpressions = codegen.TypeExpressionLocations(option.Value)
		}
		data = append(data, optionData)
	}
	return data, nil
}

// typeReference identifies a message or enum by the index of the file
// declaring it and its index in that file.
type typeReference struct {
	file  uint32
	index uint32
}

// newTypeReferenceData converts a type argument to the form in which it
// is stored in descriptors.
func newTypeReferenceData(expression *schema.TypeExpression, messageReferences map[*schema.Message]typeReference) (codegen.TypeReferenceData, error) {
	if expression.Parameter != nil {
		return codegen.TypeReferenceData{IsParameter: true, Parameter: expression.Parameter.Index}, nil
	}
	reference, ok := messageReferences[expression.Message]
	if !ok {
		return codegen.TypeReferenceData{}, fmt.Errorf("type argument %s is not declared in the file or its direct dependencies for which code is generated", expression.Message.FullName)
	}
	data := codegen.TypeReferenceData{File: reference.file, Index: reference.index}
	for _, argument := range expression.Arguments {
		argumentData, err := newTypeReferenceData(argument, messageReferences)
		if err != nil {
			return codegen.TypeReferenceData{}, err
		}
		data.Arguments = append(data.Arguments, argumentData)
	}
	return data, nil
}

// newFileDescriptorData converts the schema of a file to the form in
// which it is embedded into the generated code.
func (*generator) newFileDescriptorData(file *schema.File, dependencies []*schema.File) (*codegen.FileDescriptorData, error) {
	// Determine how messages and enums declared in the file and its
	// dependencies are referenced.
	messageReferences := map[*schema.Message]typeReference{}
	enumReferences := map[*schema.Enum]typeReference{}
	for fileIndex, f := range append([]*schema.File{file}, dependencies...) {
		for index, message := range codegen.AllMessages(f) {
			messageReferences[message] = typeReference{file: uint32(fileIndex), index: uint32(index)}
		}
		for index, enum := range codegen.AllEnums(f) {
			enumReferences[enum] = typeReference{file: uint32(fileIndex), index: uint32(index)}
		}
	}
	data := &codegen.FileDescriptorData{Package: file.Package}
	for _, message := range codegen.AllMessages(file) {
		isGeneric := message.Template() != nil
		// Entries of maps can't be referenced by name, so there
		// is no need to store their names.
		messageData := codegen.MessageDescriptorData{
			IsMapEntry: message.IsMapEntry,
			IsLink:     message.IsLink,
			IsLinkSet:  message.IsLinkSet,
		}
		messageData.TypeParameterCount = len(message.TypeParameters)
		if !messageData.IsMapEntry {
			messageData.FullName = message.FullName
		}
		for _, field := range message.Fields {
			fieldData := codegen.FieldDescriptorData{
				JSONName:    field.JSONName,
				Number:      protorecord.Number(field.Number),
				Kind:        field.Kind,
				IsList:      field.IsList || field.IsMap,
				DebugRedact: field.DebugRedact,
			}
			var reference typeReference
			var found bool
			switch {
			case field.Kind == protoreflect.MessageKind && field.TypeParameter != nil:
				fieldData.IsTypeParameter = true
				fieldData.TypeParameter = field.TypeParameter.Index
				found = true
			case field.Kind == protoreflect.MessageKind:
				reference, found = messageReferences[field.Message]
				for _, argument := range field.TypeArguments {
					argumentData, err := newTypeReferenceData(argument, messageReferences)
					if err != nil {
						return nil, fmt.Errorf("field %s: %w", field.FullName, err)
					}
					fieldData.TypeArguments = append(fieldData.TypeArguments, argumentData)
				}
			case field.Kind == protoreflect.EnumKind:
				reference, found = enumReferences[field.Enum]
			default:
				found = true
			}
			if !found {
				return nil, fmt.Errorf("field %s refers to a type that is not declared in the file or its direct dependencies for which code is generated", field.FullName)
			}
			fieldData.TypeFile, fieldData.TypeIndex = reference.file, reference.index
			options, err := encodeOptions(field.Options, isGeneric)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", field.FullName, err)
			}
			fieldData.Options = options
			messageData.Fields = append(messageData.Fields, fieldData)
		}
		options, err := encodeOptions(message.Options, isGeneric)
		if err != nil {
			return nil, fmt.Errorf("message %s: %w", message.FullName, err)
		}
		messageData.Options = options
		data.Messages = append(data.Messages, messageData)
	}

	for _, enum := range codegen.AllEnums(file) {
		var enumData codegen.EnumDescriptorData
		for _, value := range enum.Values {
			enumData.Values = append(enumData.Values, codegen.EnumValueDescriptorData{
				Name:   value.Name,
				Number: int32(value.Number),
			})
		}
		data.Enums = append(data.Enums, enumData)
	}
	return data, nil
}

// generateFileDescriptor emits a variable holding the descriptor of the
// file, and variables for accessing custom options declared in the
// file. Descriptors of individual messages can be obtained through a
// reflection.Registry. No methods for obtaining them are generated, as
// these would increase the size of every binary.
func (gen *generator) generateFileDescriptor(file *schema.File) error {
	g := gen.g
	fileDescriptor, ok := gen.packages.FileDescriptorIdent(file)
	if !ok {
		return fmt.Errorf("file %s is not part of a package for which code is generated", file.Path)
	}

	// Dependencies are only needed if descriptors are generated
	// for them. This excludes files like descriptor.proto, which
	// are only imported to declare options.
	var dependencies []*schema.File
	var dependencyIdents []string
	for _, dependency := range file.Imports {
		if ident, ok := gen.packages.FileDescriptorIdent(dependency); ok {
			dependencies = append(dependencies, dependency)
			dependencyIdents = append(dependencyIdents, g.QualifiedGoIdent(ident))
		}
	}
	data, err := gen.newFileDescriptorData(file, dependencies)
	if err != nil {
		return err
	}

	// Emit the descriptor as a string constant, so that it is
	// stored in read-only memory and requires no initialization.
	// Lines start at the records describing messages, fields, enums
	// and their values, so that changes to the schema only affect
	// the lines containing the records that are changed, and the
	// headers holding their sizes.
	raw, breaks, err := codegen.MarshalFileDescriptor(data)
	if err != nil {
		return err
	}
	rawName := "raw" + fileDescriptor.GoName
	g.P("const ", rawName, " = \"\" +")
	var lines []string
	breaks = append(breaks, len(raw))
	slices.Sort(breaks)
	start := 0
	for _, end := range slices.Compact(breaks) {
		// Wrap records that are too long to fit on a single
		// line at offsets relative to their start.
		const maximumLineSizeBytes = 64
		for start < end {
			lineEnd := min(end, start+maximumLineSizeBytes)
			lines = append(lines, strconv.Quote(string(raw[start:lineEnd])))
			start = lineEnd
		}
	}
	for i, line := range lines {
		if i < len(lines)-1 {
			g.P(line, " +")
		} else {
			g.P(line)
		}
	}
	g.P()
	g.P("// ", fileDescriptor.GoName, " contains the schema of ", file.Path, ".")
	g.P("var ", fileDescriptor.GoName, " = ", gen.rf("NewFileDescriptor"), "(", strings.Join(append([]string{rawName}, dependencyIdents...), ", "), ")")
	g.P()

	// Custom options whose values are messages can be obtained
	// through typed accessors.
	var extensions []*schema.Extension
	extensions = append(extensions, file.Extensions...)
	for _, message := range codegen.AllMessages(file) {
		extensions = append(extensions, message.Extensions...)
	}
	for _, extension := range extensions {
		switch extension.Extendee {
		case "google.protobuf.MessageOptions", "google.protobuf.FieldOptions":
		default:
			continue
		}
		if extension.Kind != protoreflect.MessageKind || extension.IsList || !gen.packages.HasGeneratedCode(extension.Message) {
			continue
		}
		viewIdent := gen.viewIdent(extension.Message)
		name := strings.TrimPrefix(extension.GoIdent.GoName, "E_") + "Option"
		g.P("// ", name, " provides access to option ", extension.FullName, ".")
		g.P("var ", name, " = ", gen.rf("NewOption"), "[", g.QualifiedGoIdent(viewIdent), "](", strconv.Quote(extension.FullName), ")")
		g.P()
	}
	return nil
}
