package view

import (
	"fmt"
	"strconv"

	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// recordScalar describes how a scalar field is decoded and validated
// when stored in the record layout.
type recordScalar struct {
	goType string
	// Expressions that decode and validate a value stored in b.
	decode   func(b string) string
	validate func(b string) string
	// The same for values contained in packed lists, and an
	// expression for the protorecord.PackedWidth of these values.
	packedWidth    string
	validatePacked func(b string) string
}

func (gen *generator) recordScalarOf(field *schema.Field, enumIdent *protogen.GoIdent) (recordScalar, error) {
	pv := gen.pv
	signed := func(goType string, bitSize int) recordScalar {
		return recordScalar{
			goType:         goType,
			decode:         func(b string) string { return goType + "(" + pv("DecodeInt") + "(" + b + "))" },
			validate:       func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidateInt"), b, bitSize) },
			packedWidth:    pv("PackedWidthInteger"),
			validatePacked: func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidatePackedInt"), b, bitSize) },
		}
	}
	unsigned := func(goType string, bitSize int) recordScalar {
		return recordScalar{
			goType:         goType,
			decode:         func(b string) string { return goType + "(" + pv("DecodeUint") + "(" + b + "))" },
			validate:       func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidateUint"), b, bitSize) },
			packedWidth:    pv("PackedWidthInteger"),
			validatePacked: func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidatePackedUint"), b, bitSize) },
		}
	}
	fixed := func(goType, decode string, sizeBytes int) recordScalar {
		return recordScalar{
			goType:         goType,
			decode:         func(b string) string { return fmt.Sprintf(decode, pv("DecodeFixed")+"("+b+")") },
			validate:       func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidateFixed"), b, sizeBytes) },
			packedWidth:    strconv.Itoa(sizeBytes),
			validatePacked: func(string) string { return "nil" },
		}
	}
	float := func(goType, decode string, bitSize int) recordScalar {
		return recordScalar{
			goType:         goType,
			decode:         func(b string) string { return fmt.Sprintf(decode, pv("DecodeFloat")+"("+b+")") },
			validate:       func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidateFloat"), b, bitSize) },
			packedWidth:    pv("PackedWidthFloat"),
			validatePacked: func(b string) string { return fmt.Sprintf("%s(%s, %d)", pv("ValidatePackedFloat"), b, bitSize) },
		}
	}
	switch field.Kind {
	case protoreflect.BoolKind:
		return recordScalar{
			goType:         "bool",
			decode:         func(b string) string { return pv("DecodeUint") + "(" + b + ") != 0" },
			validate:       func(b string) string { return pv("ValidateBool") + "(" + b + ")" },
			packedWidth:    pv("PackedWidthInteger"),
			validatePacked: func(b string) string { return pv("ValidatePackedUint") + "(" + b + ", 1)" },
		}, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind:
		return signed("int32", 32), nil
	case protoreflect.Int64Kind, protoreflect.Sint64Kind:
		return signed("int64", 64), nil
	case protoreflect.EnumKind:
		s := signed(gen.g.QualifiedGoIdent(*enumIdent), 32)
		return s, nil
	case protoreflect.Uint32Kind:
		return unsigned("uint32", 32), nil
	case protoreflect.Uint64Kind:
		return unsigned("uint64", 64), nil
	case protoreflect.Fixed32Kind:
		return fixed("uint32", "uint32(%s)", 4), nil
	case protoreflect.Sfixed32Kind:
		return fixed("int32", "int32(uint32(%s))", 4), nil
	case protoreflect.Fixed64Kind:
		return fixed("uint64", "%s", 8), nil
	case protoreflect.Sfixed64Kind:
		return fixed("int64", "int64(%s)", 8), nil
	case protoreflect.FloatKind:
		// Values of fields of type float are stored as double
		// precision values.
		return float("float32", pv("NarrowFloat64")+"(%s)", 32), nil
	case protoreflect.DoubleKind:
		return float("float64", "%s", 64), nil
	case protoreflect.StringKind:
		return recordScalar{
			goType:   "string",
			decode:   func(b string) string { return pv("StringFromBytes") + "(" + b + ")" },
			validate: func(b string) string { return pv("ValidateUTF8") + "(" + b + ")" },
		}, nil
	case protoreflect.BytesKind:
		return recordScalar{
			goType:   "[]byte",
			decode:   func(b string) string { return b },
			validate: func(string) string { return "nil" },
		}, nil
	default:
		return recordScalar{}, fmt.Errorf("field %s has unsupported kind %s", field.FullName, field.Kind)
	}
}

func (gen *generator) fieldRecordScalar(field *schema.Field) (recordScalar, error) {
	var enumIdent *protogen.GoIdent
	if field.Enum != nil {
		ident := gen.structIdent(field.Enum.GoIdent, field.Enum.File)
		enumIdent = &ident
	}
	return gen.recordScalarOf(field, enumIdent)
}

func (gen *generator) generateRecordValidate(message *schema.Message, viewName string) error {
	g := gen.g
	fullName := string(message.FullName)
	// Parsing and validation. protorecord.Parse() can be used to
	// obtain views of top-level messages in a single expression.
	// Parse() has a value receiver, so that generic code can call it
	// against values of type parameters.
	g.P("// Parse validates the marshaled form of message ", fullName, ",")
	g.P("// and returns a view of it. The view refers to the data provided,")
	g.P("// which must therefore not be modified while the view is in use. As")
	g.P("// it has a value receiver, it can be called against the zero value of")
	g.P("// the view.")
	g.P("//")
	g.P("// The depth is the nesting depth of the message, which is zero for")
	g.P("// top-level messages. All links contained in the message must have")
	g.P("// an index below linkTableSize, which is the number of entries in the")
	g.P("// table that links refer to.")
	g.P("func (v ", viewName, ") Parse(b []byte, depth, linkTableSize int) (", viewName, ", error) {")
	g.P("if err := v.validate(b, depth, linkTableSize); err != nil {")
	g.P("return ", viewName, "{}, err")
	g.P("}")
	g.P("return ", viewName, "{Message: ", gen.pv("NewValidatedMessage"), "(b)}, nil")
	g.P("}")
	g.P()

	g.P("// validate validates the marshaled form of message ", fullName, ".")
	g.P("func (", viewName, ") validate(b []byte, depth, linkTableSize int) error {")
	g.P("if err := ", gen.pv("CheckDepth"), "(depth); err != nil {")
	g.P("return err")
	g.P("}")
	setMessage := func() {
		g.P("return nil")
		g.P("}")
		g.P()
	}
	switch {
	case message.IsLink:
		// Links are stored as plain 4-byte indices.
		g.P("if err := ", gen.pv("ValidateLinkIndex"), "(b, linkTableSize); err != nil {")
		g.P("return err")
		g.P("}")
		setMessage()
		return nil
	case message.IsLinkSet:
		// Sets of links are stored as plain 4-byte indices or
		// packed lists of them.
		g.P("if err := ", gen.pv("ValidateLinkSet"), "(b, linkTableSize); err != nil {")
		g.P("return err")
		g.P("}")
		setMessage()
		return nil
	}
	g.P("r, err := ", gen.pv("ParseRecord"), "(b)")
	g.P("if err != nil {")
	g.P("return err")
	g.P("}")
	g.P("for num, field := range r.Fields() {")
	g.P("payload := field.Payload")
	g.P("switch num {")
	for _, field := range message.Fields {
		g.P("case ", field.Number, ":")
		fieldError := func(err string) string {
			return gen.pv("FieldError") + "(" + fmt.Sprintf("%q, %q", fullName, field.Name) + ", " + err + ")"
		}
		if err := gen.generateRecordValidateField(field, fieldError); err != nil {
			return err
		}
	}
	g.P("default:")
	g.P("// Unknown fields can only be validated to the extent needed to locate")
	g.P("// the links contained in them.")
	g.P("if err := ", gen.pv("ValidateLinksOfKind"), "(payload, field.LinkKind, depth+1, linkTableSize); err != nil {")
	g.P("return err")
	g.P("}")
	g.P("}")
	g.P("}")
	for _, oneof := range message.Oneofs {
		if oneof.IsSynthetic {
			continue
		}
		g.P("if err := r.CheckOneof(", gen.oneofMask(oneof), "); err != nil {")
		g.P("return ", gen.pv("FieldError"), "(", fmt.Sprintf("%q, %q", fullName, oneof.Name), ", err)")
		g.P("}")
	}
	setMessage()
	return nil
}

func (*generator) oneofMask(oneof *schema.Oneof) string {
	return codegen.RecordFieldsMask(oneof.Fields)
}

// generateRecordValidateField emits code that validates the payload and
// the link kind of a single field. Singular and repeated fields are
// validated identically, as a repeated field holding a single value is
// encoded identically to a singular field, and singular fields accept
// multiple values.
func (gen *generator) generateRecordValidateField(field *schema.Field, fieldError func(err string) string) error {
	g := gen.g
	implicitPresence := field.Kind != protoreflect.MessageKind &&
		!field.IsList &&
		!field.IsMap &&
		!codegen.HasExplicitPresence(field) &&
		(field.Oneof == nil || field.Oneof.IsSynthetic)
	if implicitPresence {
		// Fields holding zero values must be omitted.
		g.P("if field.LinkKind == ", gen.pv("LinkKindNone"), " && len(payload) == 0 {")
		g.P("return ", fieldError(gen.pv("ErrImplicitZeroPresent")))
		g.P("}")
	}

	switch {
	case field.Kind == protoreflect.MessageKind && field.IsLinkSet():
		// Sets of links have an encoding of their own, which
		// may use the packed layout.
		g.P("if _, err := (", g.QualifiedGoIdent(gen.viewIdent(field.Message)), "{}).Parse(payload, depth+1, linkTableSize); err != nil {")
		g.P("return ", fieldError("err"))
		g.P("}")
		g.P("if expectedKind := ", gen.pv("LinkSetKind"), "(len(payload)); field.LinkKind != expectedKind {")
		g.P("return ", fieldError(gen.pv("LinkKindError")+"(field.LinkKind, expectedKind)"))
		g.P("}")
	case field.Kind == protoreflect.MessageKind:
		var keyGoType string
		if field.IsMap {
			keyField := field.Message.Fields[0]
			if keyField.Kind == protoreflect.BoolKind {
				return fmt.Errorf("field %s is a map with boolean keys, which is not supported", field.FullName)
			}
			keyScalar, err := gen.fieldRecordScalar(keyField)
			if err != nil {
				return err
			}
			keyGoType = keyScalar.goType
			g.P("var previousKey ", keyGoType)
		}
		childView := gen.fieldViewType(field)
		if field.IsMap {
			// Entries of maps need to be sorted by key.
			g.P("if err := ", gen.pv("ValidateMessageField"), "(payload, field.LinkKind, depth+1, linkTableSize, func(i int, entry ", childView, ") error {")
			g.P("key := entry.GetKey()")
			g.P("if i > 0 && !(previousKey < key) {")
			g.P("return ", g.QualifiedGoIdent(protogen.GoImportPath("errors").Ident("New")), "(\"map keys are not sorted and unique\")")
			g.P("}")
			g.P("previousKey = key")
			g.P("return nil")
			g.P("}); err != nil {")
		} else {
			g.P("if err := ", gen.pv("ValidateMessageField"), "[", childView, "](payload, field.LinkKind, depth+1, linkTableSize, nil); err != nil {")
		}
		g.P("return ", fieldError("err"))
		g.P("}")
	case field.Kind == protoreflect.StringKind || field.Kind == protoreflect.BytesKind:
		s, err := gen.fieldRecordScalar(field)
		if err != nil {
			return err
		}
		g.P("if err := ", gen.pv("ValidateFieldElements"), "(payload, field.LinkKind, func(_ int, element []byte, flagged bool) error {")
		g.P("if flagged {")
		g.P("return ", gen.pv("ErrLinkFlagMismatch"))
		g.P("}")
		g.P("return ", s.validate("element"))
		g.P("}); err != nil {")
		g.P("return ", fieldError("err"))
		g.P("}")
	default:
		s, err := gen.fieldRecordScalar(field)
		if err != nil {
			return err
		}
		g.P("if err := ", gen.pv("ValidatePackedField"), "(payload, field.LinkKind, ", s.packedWidth, ", func(value []byte) error {")
		g.P("return ", s.validate("value"))
		g.P("}, func(value []byte) error {")
		g.P("return ", s.validatePacked("value"))
		g.P("}); err != nil {")
		g.P("return ", fieldError("err"))
		g.P("}")
	}
	return nil
}

func (gen *generator) generateRecordWhich(oneof *schema.Oneof, caseName string) {
	gen.g.P("return ", caseName, "(", gen.pv("WhichRecordField"), "(v.Raw(), ", gen.oneofMask(oneof), "))")
}

func (gen *generator) generateRecordAccessor(viewName string, field *schema.Field) error {
	g := gen.g
	num := field.Number
	getter := "Get" + field.GoName
	getPayload := func() {
		g.P("payload, _ := ", gen.pv("GetRecordSingularField"), "(v.Raw(), ", num, ")")
	}
	g.P("// ", getter, " returns the value of field ", field.Name, ".")
	switch {
	case field.IsList && field.Kind == protoreflect.MessageKind:
		elementType := gen.fieldViewType(field)
		g.P("func (v ", viewName, ") ", getter, "() ", gen.pv("Repeated"), "[", elementType, "] {")
		g.P("return ", gen.pv("NewRepeatedFromValidatedField"), "[", elementType, "](v.Raw(), ", num, ")")
		g.P("}")
	case field.IsMap:
		elementType := gen.fieldViewType(field)
		g.P("func (v ", viewName, ") ", getter, "() []", elementType, " {")
		g.P("return ", gen.pv("GetValidatedFieldElements"), "(v.Raw(), ", num, ", func(element []byte) ", elementType, " {")
		g.P("return ", elementType, "{Message: ", gen.pv("NewValidatedMessage"), "(element)}")
		g.P("})")
		g.P("}")
	case field.IsList:
		s, err := gen.fieldRecordScalar(field)
		if err != nil {
			return err
		}
		g.P("func (v ", viewName, ") ", getter, "() []", s.goType, " {")
		switch field.Kind {
		case protoreflect.StringKind:
			g.P("return ", gen.pv("GetValidatedFieldElements"), "(v.Raw(), ", num, ", ", gen.pv("StringFromBytes"), ")")
		case protoreflect.BytesKind:
			g.P("return ", gen.pv("GetValidatedFieldElements"), "(v.Raw(), ", num, ", ", gen.pv("BytesFromBytes"), ")")
		default:
			g.P("return ", gen.pv("DecodePackedField"), "(v.Raw(), ", num, ", func(value []byte) ", s.goType, " {")
			g.P("return ", s.decode("value"))
			g.P("})")
		}
		g.P("}")
	case field.Kind == protoreflect.MessageKind:
		viewType := gen.fieldViewType(field)
		g.P("func (v ", viewName, ") ", getter, "() ", viewType, " {")
		if field.IsLinkSet() {
			// Sets of links may use the packed layout,
			// which is not to be interpreted as multiple
			// values.
			g.P("payload, ok := ", gen.pv("GetRecordField"), "(v.Raw(), ", num, ")")
			g.P("if !ok {")
			g.P("return ", viewType, "{}")
			g.P("}")
			g.P("return ", viewType, "{Message: ", gen.pv("NewValidatedMessage"), "(payload)}")
		} else {
			g.P("return ", gen.newFieldView(field, gen.pv("GetRecordMessage")+"(v.Raw(), "+strconv.Itoa(int(num))+")"))
		}
		g.P("}")
	default:
		s, err := gen.fieldRecordScalar(field)
		if err != nil {
			return err
		}
		g.P("func (v ", viewName, ") ", getter, "() ", s.goType, " {")
		getPayload()
		g.P("return ", s.decode("payload"))
		g.P("}")
	}
	g.P()

	if codegen.HasExplicitPresence(field) {
		g.P("// Has", field.GoName, " returns whether field ", field.Name, " is set.")
		g.P("func (v ", viewName, ") Has", field.GoName, "() bool {")
		g.P("return ", gen.pv("HasRecordField"), "(v.Raw(), ", num, ")")
		g.P("}")
		g.P()
	}
	return nil
}

// generateLinkAccessors generates accessors for the indices stored in
// messages that are links or sets of links. As the contents of these
// messages are opaque, they don't declare any fields for which
// accessors would otherwise be generated.
func (gen *generator) generateLinkAccessors(message *schema.Message, viewName string) {
	g := gen.g
	switch {
	case message.IsLink:
		// Links are stored as plain 4-byte indices.
		g.P("// GetIndex returns the index of the link.")
		g.P("func (v ", viewName, ") GetIndex() uint32 {")
		g.P("return uint32(", gen.pv("DecodeFixed"), "(v.Raw()))")
		g.P("}")
		g.P()
	case message.IsLinkSet:
		// Sets of links are stored as plain 4-byte indices or
		// packed lists of them.
		g.P("// GetIndices returns the indices of the links contained in the set.")
		g.P("func (v ", viewName, ") GetIndices() []uint32 {")
		g.P("return ", gen.pv("GetLinkSetIndices"), "(v.Raw())")
		g.P("}")
		g.P()
	}
}

// generateRecordLinkSlots generates a method for obtaining the
// locations of all indices of links contained in a message stored in
// the record layout.
//
// Views of messages that have option not_directly_embeddable set don't
// provide this method, meaning that they don't implement
// protorecord.Embeddable, and can't be used as elements of lists or as
// type arguments. Messages containing them locate their links without
// calling this method, meaning that they can still be embedded.
func (gen *generator) generateRecordLinkSlots(message *schema.Message, viewName string) {
	if message.NotDirectlyEmbeddable {
		return
	}
	g := gen.g
	slot := gen.pv("LinkSlot")
	g.P("// AppendLinkSlots appends the locations of the indices of all links")
	g.P("// contained in the message.")
	g.P("func (v ", viewName, ") AppendLinkSlots(dst []", slot, ", offset int) []", slot, " {")
	switch {
	case message.IsLink:
		g.P("if len(v.Raw()) == 4 {")
		g.P("dst = append(dst, ", slot, "{Offset: offset, Index: uint32(", gen.pv("DecodeFixed"), "(v.Raw()))})")
		g.P("}")
	case message.IsLinkSet:
		g.P("dst = ", gen.pv("AppendLinkSetSlots"), "(dst, v.Raw(), offset)")
	default:
		// The link kinds stored in records suffice to locate
		// all links, including those in unknown fields.
		g.P("dst = ", gen.pv("AppendRecordLinkSlots"), "(dst, v.Raw(), offset)")
	}
	g.P("return dst")
	g.P("}")
	g.P()
}

// generateContainsLinks generates a method that indicates whether a
// message contains links. Parents stored in the record layout use it to
// set their links bit.
func (gen *generator) generateContainsLinks(message *schema.Message, viewName string) {
	g := gen.g
	g.P("// ContainsLinks returns whether the message contains any links,")
	g.P("// including those contained in fields that are unknown to the schema.")
	g.P("func (v ", viewName, ") ContainsLinks() bool {")
	switch {
	case message.IsLink:
		g.P("return v.IsSet()")
	case message.IsLinkSet:
		g.P("return len(v.Raw()) > 0")
	default:
		// Unknown fields may contain links, so the link kinds
		// need to be inspected.
		g.P("return ", gen.pv("RecordHasLinks"), "(v.Raw())")
	}
	g.P("}")
	g.P()
}

// generateHasUnknownFields generates a method that indicates whether a
// message contains fields that are unknown to the schema, either
// directly or in messages nested in it. Messages that are free of
// unknown fields and links can be converted to keys.
func (gen *generator) generateHasUnknownFields(message *schema.Message, viewName string) {
	g := gen.g
	g.P("// HasUnknownFields returns whether the message contains fields that")
	g.P("// are unknown to the schema, either directly or in messages nested in")
	g.P("// it.")
	g.P("func (v ", viewName, ") HasUnknownFields() bool {")
	if message.IsLink || message.IsLinkSet {
		// Links and sets of links are opaque, and don't have
		// any fields.
		g.P("return false")
		g.P("}")
		g.P()
		return
	}
	var messageFields []*schema.Field
	for _, field := range message.Fields {
		if field.Kind == protoreflect.MessageKind && !field.IsLinkSet() && (field.Message == nil || !field.Message.IsLink) {
			messageFields = append(messageFields, field)
		}
	}
	if len(messageFields) == 0 {
		g.P("return ", gen.pv("RecordHasUnknownFields"), "(v.Raw(), ", codegen.RecordFieldsMask(message.Fields), ", 0, nil)")
	} else {
		g.P("return ", gen.pv("RecordHasUnknownFields"), "(v.Raw(), ", codegen.RecordFieldsMask(message.Fields), ", ", codegen.RecordFieldsMask(messageFields), ", func(num ", gen.pv("Number"), ", element []byte) bool {")
		g.P("switch num {")
		for _, field := range messageFields {
			g.P("case ", field.Number, ":")
			g.P("return ", gen.newFieldView(field, gen.pv("NewValidatedMessage")+"(element)"), ".HasUnknownFields()")
		}
		g.P("}")
		g.P("return false")
		g.P("})")
	}
	g.P("}")
	g.P()
}
