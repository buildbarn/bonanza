package codegen

import (
	"fmt"
	"sync"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Option values set in templates may contain type expressions that
// refer to type parameters of the template. These can't be represented
// using bonanza.encoding.protorecord.messagetype.Type, which only
// describes concrete types. Such option values are therefore parsed
// against variants of the descriptors of the options, in which Type
// has an additional field holding the index of a type parameter. The
// encoding of this variant is identical to that of
// bonanza.encoding.protorecord.descriptor.TypeExpression, meaning that
// option values that don't refer to type parameters are valid Type
// messages as well.
const (
	typePackageName          = "bonanza.encoding.protorecord.messagetype"
	typeParameterFieldName   = "parameter"
	typeParameterFieldNumber = 3
)

// abstractDescriptors caches variants of descriptors of options, in
// which bonanza.encoding.protorecord.messagetype.Type can refer to type
// parameters.
type abstractDescriptors struct {
	lock        sync.Mutex
	descriptors map[protoreflect.FullName]protoreflect.MessageDescriptor
}

// get returns a variant of a message descriptor, in which fields of
// type bonanza.encoding.protorecord.messagetype.Type (including those
// of messages nested in it) can refer to type parameters.
func (d *abstractDescriptors) get(descriptor protoreflect.MessageDescriptor) (protoreflect.MessageDescriptor, error) {
	d.lock.Lock()
	defer d.lock.Unlock()
	if abstract, ok := d.descriptors[descriptor.FullName()]; ok {
		return abstract, nil
	}
	abstract, err := newAbstractMessageDescriptor(descriptor)
	if err != nil {
		return nil, err
	}
	if d.descriptors == nil {
		d.descriptors = map[protoreflect.FullName]protoreflect.MessageDescriptor{}
	}
	d.descriptors[descriptor.FullName()] = abstract
	return abstract, nil
}

// newAbstractMessageDescriptor creates a variant of a message
// descriptor, by copying the file declaring it and all files it
// depends on, and adding a field holding the index of a type parameter
// to bonanza.encoding.protorecord.messagetype.Type. As all other
// messages refer to Type by name, they refer to the variant as well.
func newAbstractMessageDescriptor(descriptor protoreflect.MessageDescriptor) (protoreflect.MessageDescriptor, error) {
	var files []*descriptorpb.FileDescriptorProto
	seen := map[string]bool{}
	foundType := false
	var visit func(file protoreflect.FileDescriptor)
	visit = func(file protoreflect.FileDescriptor) {
		if seen[file.Path()] {
			return
		}
		seen[file.Path()] = true
		imports := file.Imports()
		for i := range imports.Len() {
			visit(imports.Get(i).FileDescriptor)
		}
		fileProto := protodesc.ToFileDescriptorProto(file)
		if file.Package() == typePackageName {
			for _, message := range fileProto.MessageType {
				if message.GetName() == "Type" {
					field := &descriptorpb.FieldDescriptorProto{
						Name:     proto.String(typeParameterFieldName),
						Number:   proto.Int32(typeParameterFieldNumber),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_UINT32.Enum(),
						JsonName: proto.String(typeParameterFieldName),
					}
					// Index zero refers to the first type
					// parameter, meaning that the field needs
					// to track presence.
					if fileProto.GetSyntax() == "editions" {
						field.Options = &descriptorpb.FieldOptions{
							Features: &descriptorpb.FeatureSet{
								FieldPresence: descriptorpb.FeatureSet_EXPLICIT.Enum(),
							},
						}
					} else {
						field.Proto3Optional = proto.Bool(true)
						field.OneofIndex = proto.Int32(int32(len(message.OneofDecl)))
						message.OneofDecl = append(message.OneofDecl, &descriptorpb.OneofDescriptorProto{
							Name: proto.String("_" + typeParameterFieldName),
						})
					}
					message.Field = append(message.Field, field)
					foundType = true
				}
			}
		}
		files = append(files, fileProto)
	}
	visit(descriptor.ParentFile())
	if !foundType {
		// The option can't contain any type expressions.
		return descriptor, nil
	}

	registry, err := protodesc.NewFiles(&descriptorpb.FileDescriptorSet{File: files})
	if err != nil {
		return nil, fmt.Errorf("failed to create abstract variant of message %s: %w", descriptor.FullName(), err)
	}
	abstract, err := registry.FindDescriptorByName(descriptor.FullName())
	if err != nil {
		return nil, fmt.Errorf("failed to find abstract variant of message %s: %w", descriptor.FullName(), err)
	}
	return abstract.(protoreflect.MessageDescriptor), nil
}

// TypeExpressionLocations returns the locations of the values of type
// bonanza.encoding.protorecord.messagetype.Type contained in the value
// of an option set on a template, which refer to type parameters.
// These need to be replaced when instances of templates are expanded.
// If the option itself is of type Type, its location is the empty
// path.
func TypeExpressionLocations(value protoreflect.Message) [][]OptionLocationStep {
	if value.Descriptor().FullName() == typeMessageName {
		if typeRefersToTypeParameters(value) {
			return [][]OptionLocationStep{{}}
		}
		return nil
	}
	var locations [][]OptionLocationStep
	var walk func(m protoreflect.Message, prefix []OptionLocationStep)
	walk = func(m protoreflect.Message, prefix []OptionLocationStep) {
		fields := m.Descriptor().Fields()
		for i := range fields.Len() {
			field := fields.Get(i)
			if field.Kind() != protoreflect.MessageKind || field.IsMap() || !m.Has(field) {
				continue
			}
			visit := func(index int, child protoreflect.Message) {
				path := append(append([]OptionLocationStep(nil), prefix...), OptionLocationStep{
					Number: int32(field.Number()),
					Index:  index,
				})
				if child.Descriptor().FullName() == typeMessageName {
					if typeRefersToTypeParameters(child) {
						locations = append(locations, path)
					}
					return
				}
				walk(child, path)
			}
			if field.IsList() {
				list := m.Get(field).List()
				for j := range list.Len() {
					visit(j, list.Get(j).Message())
				}
			} else {
				visit(0, m.Get(field).Message())
			}
		}
	}
	walk(value, nil)
	return locations
}

// typeRefersToTypeParameters returns whether a value of type
// bonanza.encoding.protorecord.messagetype.Type, parsed using the
// variant of its descriptor that has a field for type parameters,
// refers to type parameters.
func typeRefersToTypeParameters(m protoreflect.Message) bool {
	fields := m.Descriptor().Fields()
	if parameter := fields.ByName(typeParameterFieldName); parameter != nil && m.Has(parameter) {
		return true
	}
	messages := m.Get(fields.ByName("messages")).List()
	for i := range messages.Len() {
		message := messages.Get(i).Message()
		arguments := message.Get(message.Descriptor().Fields().ByName("arguments")).List()
		for j := range arguments.Len() {
			if typeRefersToTypeParameters(arguments.Get(j).Message()) {
				return true
			}
		}
	}
	return false
}
