package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// optionsDecoder extracts the values of custom options from the options
// of messages and fields. As protoc-gen-go-view is not linked against
// the code generated for the files declaring the options, their values
// are initially stored as unknown fields. These are parsed using
// dynamic extension types, and converted to the record layout.
type optionsDecoder struct {
	types *protoregistry.Types
}

func newOptionsDecoder(plugin *protogen.Plugin) (*optionsDecoder, error) {
	types := &protoregistry.Types{}
	var addExtensions func(extensions []*protogen.Extension) error
	addExtensions = func(extensions []*protogen.Extension) error {
		for _, extension := range extensions {
			if err := types.RegisterExtension(dynamicpb.NewExtensionType(extension.Desc)); err != nil {
				return err
			}
		}
		return nil
	}
	var addMessages func(messages []*protogen.Message) error
	addMessages = func(messages []*protogen.Message) error {
		for _, message := range messages {
			if err := addExtensions(message.Extensions); err != nil {
				return err
			}
			if err := addMessages(message.Messages); err != nil {
				return err
			}
		}
		return nil
	}
	for _, file := range plugin.Files {
		if err := addExtensions(file.Extensions); err != nil {
			return nil, err
		}
		if err := addMessages(file.Messages); err != nil {
			return nil, err
		}
	}
	return &optionsDecoder{types: types}, nil
}

type optionValue struct {
	name  string
	value []byte
}

func (d *optionsDecoder) decode(options proto.Message) ([]optionValue, error) {
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(options)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, nil
	}
	parsed := options.ProtoReflect().Type().New().Interface()
	if err := (proto.UnmarshalOptions{Resolver: d.types}).Unmarshal(data, parsed); err != nil {
		return nil, err
	}
	var values []optionValue
	var rangeErr error
	parsed.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if !fd.IsExtension() {
			return true
		}
		if fd.ParentFile().Package() == "bonanza.encoding.protorecord" {
			// Options that control the encoding are stored
			// in descriptors explicitly (e.g., is_link).
			return true
		}
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() {
			rangeErr = fmt.Errorf("option %s is not a singular message, which is not supported", fd.FullName())
			return false
		}
		value, err := codegen.MarshalRecord(v.Message())
		if err != nil {
			rangeErr = fmt.Errorf("option %s: %w", fd.FullName(), err)
			return false
		}
		values = append(values, optionValue{name: string(fd.FullName()), value: value})
		return true
	})
	if rangeErr != nil {
		return nil, rangeErr
	}
	slices.SortFunc(values, func(a, b optionValue) int { return strings.Compare(a.name, b.name) })
	return values, nil
}

func (d *optionsDecoder) decodeData(options proto.Message) ([]codegen.OptionData, error) {
	values, err := d.decode(options)
	if err != nil {
		return nil, err
	}
	var data []codegen.OptionData
	for _, value := range values {
		data = append(data, codegen.OptionData{Name: value.name, Value: value.value})
	}
	return data, nil
}

// typeReference identifies a message or enum by the index of the file
// declaring it and its index in that file.
type typeReference struct {
	file  uint32
	index uint32
}

// newFileDescriptorData converts the schema of a file to the form in
// which it is embedded into the generated code.
func (*generator) newFileDescriptorData(d *optionsDecoder, file *protogen.File, dependencies []*protogen.File) (*codegen.FileDescriptorData, error) {
	// Determine how messages and enums declared in the file and its
	// dependencies are referenced.
	messageReferences := map[protoreflect.FullName]typeReference{}
	enumReferences := map[protoreflect.FullName]typeReference{}
	for fileIndex, f := range append([]*protogen.File{file}, dependencies...) {
		for index, message := range codegen.AllMessages(f) {
			messageReferences[message.Desc.FullName()] = typeReference{file: uint32(fileIndex), index: uint32(index)}
		}
		for index, enum := range codegen.AllEnums(f) {
			enumReferences[enum.Desc.FullName()] = typeReference{file: uint32(fileIndex), index: uint32(index)}
		}
	}
	data := &codegen.FileDescriptorData{}
	for _, message := range codegen.AllMessages(file) {
		// Entries of maps can't be referenced by name, so there
		// is no need to store their names.
		messageData := codegen.MessageDescriptorData{
			IsMapEntry: message.Desc.IsMapEntry(),
			IsLink:     codegen.IsLink(message.Desc),
			IsLinkSet:  codegen.IsLinkSet(message.Desc),
		}
		if !messageData.IsMapEntry {
			messageData.FullName = string(message.Desc.FullName())
		}
		for _, field := range message.Fields {
			fd := field.Desc
			fieldData := codegen.FieldDescriptorData{
				JSONName: fd.JSONName(),
				Number:   protorecord.Number(fd.Number()),
				Kind:     fd.Kind(),
				IsList:   fd.Cardinality() == protoreflect.Repeated,
			}
			var reference typeReference
			var found bool
			switch fd.Kind() {
			case protoreflect.MessageKind:
				reference, found = messageReferences[fd.Message().FullName()]
			case protoreflect.EnumKind:
				reference, found = enumReferences[fd.Enum().FullName()]
			default:
				found = true
			}
			if !found {
				return nil, fmt.Errorf("field %s refers to a type that is not declared in the file or its direct dependencies for which code is generated", fd.FullName())
			}
			fieldData.TypeFile, fieldData.TypeIndex = reference.file, reference.index
			if fieldOptions, ok := fd.Options().(*descriptorpb.FieldOptions); ok {
				fieldData.DebugRedact = fieldOptions.GetDebugRedact()
			}
			options, err := d.decodeData(fd.Options())
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", fd.FullName(), err)
			}
			fieldData.Options = options
			messageData.Fields = append(messageData.Fields, fieldData)
		}
		options, err := d.decodeData(message.Desc.Options())
		if err != nil {
			return nil, fmt.Errorf("message %s: %w", message.Desc.FullName(), err)
		}
		messageData.Options = options
		data.Messages = append(data.Messages, messageData)
	}

	for _, enum := range codegen.AllEnums(file) {
		var enumData codegen.EnumDescriptorData
		for _, value := range enum.Values {
			enumData.Values = append(enumData.Values, codegen.EnumValueDescriptorData{
				Name:   string(value.Desc.Name()),
				Number: int32(value.Desc.Number()),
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
func (gen *generator) generateFileDescriptor(plugin *protogen.Plugin, file *protogen.File) error {
	g := gen.g
	fileDescriptor, ok := gen.packages.FileDescriptorIdent(file)
	if !ok {
		return fmt.Errorf("file %s is not part of a package for which code is generated", file.Desc.Path())
	}
	d, err := newOptionsDecoder(plugin)
	if err != nil {
		return err
	}

	// Dependencies are only needed if descriptors are generated
	// for them. This excludes files like descriptor.proto, which
	// are only imported to declare options.
	var dependencies []*protogen.File
	var dependencyIdents []string
	imports := file.Desc.Imports()
	for i := range imports.Len() {
		dependency, ok := plugin.FilesByPath[imports.Get(i).Path()]
		if !ok {
			return fmt.Errorf("dependency %s of file %s is unknown", imports.Get(i).Path(), file.Desc.Path())
		}
		if ident, ok := gen.packages.FileDescriptorIdent(dependency); ok {
			dependencies = append(dependencies, dependency)
			dependencyIdents = append(dependencyIdents, g.QualifiedGoIdent(ident))
		}
	}
	data, err := gen.newFileDescriptorData(d, file, dependencies)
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
	g.P("// ", fileDescriptor.GoName, " contains the schema of ", file.Desc.Path(), ".")
	g.P("var ", fileDescriptor.GoName, " = ", gen.rf("NewFileDescriptor"), "(", strings.Join(append([]string{rawName}, dependencyIdents...), ", "), ")")
	g.P()

	// Custom options whose values are messages can be obtained
	// through typed accessors.
	var extensions []*protogen.Extension
	extensions = append(extensions, file.Extensions...)
	for _, message := range codegen.AllMessages(file) {
		extensions = append(extensions, message.Extensions...)
	}
	for _, extension := range extensions {
		switch extension.Desc.ContainingMessage().FullName() {
		case "google.protobuf.MessageOptions", "google.protobuf.FieldOptions":
		default:
			continue
		}
		if extension.Desc.Kind() != protoreflect.MessageKind || extension.Desc.IsList() || !gen.packages.HasGeneratedCode(extension.Message) {
			continue
		}
		viewIdent := gen.viewIdent(extension.Message)
		name := strings.TrimPrefix(extension.GoIdent.GoName, "E_") + "Option"
		g.P("// ", name, " provides access to option ", extension.Desc.FullName(), ".")
		g.P("var ", name, " = ", gen.rf("NewOption"), "[", g.QualifiedGoIdent(viewIdent), "](", strconv.Quote(string(extension.Desc.FullName())), ")")
		g.P()
	}
	return nil
}
