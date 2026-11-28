package main

import (
	"cmp"
	"fmt"
	"slices"

	"bonanza.build/pkg/encoding/protorecord/codegen"

	"google.golang.org/protobuf/compiler/protogen"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// recordScalar describes how a scalar field is stored in the record
// layout.
type recordScalar struct {
	sizeExpr   func(v string) string
	appendExpr func(dst, v string) string

	// For use in packed lists: an expression that yields the width
	// of a value, and an expression that appends a value padded to
	// a given width. If fixedSizeBytes is non-zero, all values have
	// that width.
	fixedSizeBytes   int
	packedSizeExpr   func(v string) string
	packedAppendExpr func(dst, v, width string) string
}

func (gen *generator) recordScalarOf(field protoreflect.FieldDescriptor) (recordScalar, error) {
	signed := func(conv string) recordScalar {
		return recordScalar{
			sizeExpr: func(v string) string {
				return gen.pv("SizeInt") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			appendExpr: func(dst, v string) string {
				return gen.pv("AppendInt") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ")"
			},
			packedSizeExpr: func(v string) string {
				return gen.pv("SizeInt") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			packedAppendExpr: func(dst, v, width string) string {
				return gen.pv("AppendPaddedInt") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ", " + width + ")"
			},
		}
	}
	unsigned := func(conv string) recordScalar {
		return recordScalar{
			sizeExpr: func(v string) string {
				return gen.pv("SizeUint") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			appendExpr: func(dst, v string) string {
				return gen.pv("AppendUint") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ")"
			},
			packedSizeExpr: func(v string) string {
				return gen.pv("SizeUint") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			packedAppendExpr: func(dst, v, width string) string {
				return gen.pv("AppendPaddedUint") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ", " + width + ")"
			},
		}
	}
	fixed := func(conv string, sizeBytes int) recordScalar {
		return recordScalar{
			sizeExpr: func(v string) string {
				return fmt.Sprintf("%s(%s, %d)", gen.pv("SizeFixed"), fmt.Sprintf(conv, v), sizeBytes)
			},
			appendExpr: func(dst, v string) string {
				return fmt.Sprintf("%s(%s, %s, %d)", gen.pv("AppendFixed"), dst, fmt.Sprintf(conv, v), sizeBytes)
			},
			fixedSizeBytes: sizeBytes,
			packedAppendExpr: func(dst, v, width string) string {
				return gen.pv("AppendPaddedUint") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ", " + width + ")"
			},
		}
	}
	float := func(conv string) recordScalar {
		return recordScalar{
			sizeExpr: func(v string) string {
				return gen.pv("SizeFloat") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			appendExpr: func(dst, v string) string {
				return gen.pv("AppendFloat") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ")"
			},
			packedSizeExpr: func(v string) string {
				return gen.pv("SizeFloat") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			packedAppendExpr: func(dst, v, width string) string {
				return gen.pv("AppendPaddedFloat") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ", " + width + ")"
			},
		}
	}
	switch field.Kind() {
	case protoreflect.BoolKind:
		s := unsigned("%s")
		s.sizeExpr = func(v string) string { return gen.pv("SizeBool") + "(" + v + ")" }
		s.appendExpr = func(dst, v string) string { return gen.pv("AppendBool") + "(" + dst + ", " + v + ")" }
		s.packedSizeExpr = func(v string) string { return gen.pv("SizeBool") + "(" + v + ")" }
		s.packedAppendExpr = func(dst, v, width string) string {
			return gen.pv("AppendPaddedUint") + "(" + dst + ", uint64(" + gen.pv("SizeBool") + "(" + v + ")), " + width + ")"
		}
		return s, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.EnumKind, protoreflect.Int64Kind, protoreflect.Sint64Kind:
		return signed("int64(%s)"), nil
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		return unsigned("uint64(%s)"), nil
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind:
		return fixed("uint64(uint32(%s))", 4), nil
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind:
		return fixed("uint64(%s)", 8), nil
	case protoreflect.FloatKind:
		// Values of fields of type float are widened to double
		// precision before being stored.
		return float(gen.pv("WidenFloat32") + "(%s)"), nil
	case protoreflect.DoubleKind:
		return float("%s"), nil
	case protoreflect.BytesKind:
		if codegen.IsDeferredPayload(field) {
			return recordScalar{
				sizeExpr:   func(v string) string { return v + ".SizeBytes()" },
				appendExpr: func(dst, v string) string { return v + ".AppendTo(" + dst + ")" },
			}, nil
		}
		fallthrough
	case protoreflect.StringKind:
		return recordScalar{
			sizeExpr:   func(v string) string { return "len(" + v + ")" },
			appendExpr: func(dst, v string) string { return "append(" + dst + ", " + v + "...)" },
		}, nil
	default:
		return recordScalar{}, fmt.Errorf("field %s has unsupported kind %s", field.FullName(), field.Kind())
	}
}

// recordFields returns the fields of a message in the order in which
// they are stored in the record layout: by field number.
func recordFields(message *protogen.Message) []*protogen.Field {
	return slices.SortedFunc(slices.Values(message.Fields), func(a, b *protogen.Field) int {
		return cmp.Compare(a.Desc.Number(), b.Desc.Number())
	})
}

// recordListElements returns an expression for the slice holding the
// elements of a repeated message field or map field. Maps are stored as
// lists of entry messages, which are constructed by a method that is
// called at the start of ComputeSize() and AppendTo() (see
// generateRecordMapEntriesLocals).
func recordListElements(field *protogen.Field) string {
	if field.Desc.IsMap() {
		return fieldName(field) + "Entries"
	}
	return "b." + fieldName(field)
}

// generateRecordMapEntriesLocals emits code that converts the contents
// of all map fields of a message to sorted lists of entry messages.
func (gen *generator) generateRecordMapEntriesLocals(message *protogen.Message) {
	for _, field := range message.Fields {
		if field.Desc.IsMap() {
			gen.g.P(recordListElements(field), " := b.", fieldName(field), "Entries()")
		}
	}
}

// isListPresentExpr returns an expression that indicates whether a
// repeated field needs to be emitted when marshaling.
func isListPresentExpr(field *protogen.Field) string {
	if field.Desc.IsMap() || field.Desc.Kind() == protoreflect.MessageKind {
		return "len(" + recordListElements(field) + ") > 0"
	}
	return "len(b." + fieldName(field) + ") > 0"
}

func (gen *generator) generateRecordComputeSize(message *protogen.Message, builderName string) error {
	g := gen.g
	g.P("// ComputeSize returns the size of the marshaled message, and whether")
	g.P("// it contains any links.")
	g.P("func (b *", builderName, ") ComputeSize() (int, bool) {")
	switch {
	case codegen.IsLink(message.Desc):
		// Links are stored as plain 4-byte indices.
		g.P("return 4, true")
	case codegen.IsLinkSet(message.Desc):
		// Sets of links are stored as plain 4-byte indices or
		// packed lists of them.
		g.P("return ", gen.pv("ComputeLinkSetSizeBytes"), "(len(b.indices)), len(b.indices) > 0")
	default:
		gen.generateRecordMapEntriesLocals(message)
		g.P("var mask uint64")
		g.P("payloadsSize := 0")
		g.P("containsLinks := false")
		units, err := gen.recordUnits(message, true)
		if err != nil {
			return err
		}
		for _, unit := range units {
			if len(unit.fields) > 1 {
				if err := gen.generateMergedOneofComputeSize(unit); err != nil {
					return err
				}
				continue
			}
			field := unit.fields[0]
			name := valueExpr(field)
			bit := codegen.RecordFieldBit(field)
			switch {
			case field.Desc.IsMap() || (field.Desc.IsList() && field.Desc.Kind() == protoreflect.MessageKind):
				elements := recordListElements(field)
				g.P("if len(", elements, ") > 0 {")
				g.P("mask |= ", bit)
				g.P("elementsSize, _, elementsContainLinks := ", gen.pv("RepeatedMessageFieldSize"), "(", elements, ")")
				g.P("payloadsSize += elementsSize")
				g.P("containsLinks = containsLinks || elementsContainLinks")
				g.P("}")
			case field.Desc.Kind() == protoreflect.MessageKind:
				present, err := gen.isPresentExpr(field)
				if err != nil {
					return err
				}
				g.P("if ", present, " {")
				g.P("mask |= ", bit)
				g.P("payloadsSize += ", name, ".SizeBytes()")
				g.P("if ", name, ".ContainsLinks() {")
				g.P("containsLinks = true")
				g.P("}")
				g.P("}")
			case field.Desc.IsList():
				s, err := gen.recordScalarOf(field.Desc)
				if err != nil {
					return err
				}
				if field.Desc.Kind() == protoreflect.StringKind || field.Desc.Kind() == protoreflect.BytesKind {
					g.P("if len(", name, ") > 0 {")
					g.P("mask |= ", bit)
					g.P("elementsSize, _ := ", gen.pv("RepeatedBytesFieldSize"), "(", name, ")")
					g.P("payloadsSize += elementsSize")
					g.P("}")
					break
				}
				g.P("if len(", name, ") == 1 {")
				g.P("mask |= ", bit)
				g.P("payloadsSize += ", s.sizeExpr(name+"[0]"))
				g.P("} else if len(", name, ") > 1 {")
				g.P("mask |= ", bit)
				gen.generateRecordRepeatedScalarSize(field, s, "payloadsSize +=")
				g.P("}")
			default:
				s, err := gen.recordScalarOf(field.Desc)
				if err != nil {
					return err
				}
				present, err := gen.isPresentExpr(field)
				if err != nil {
					return err
				}
				g.P("if ", present, " {")
				g.P("mask |= ", bit)
				g.P("payloadsSize += ", s.sizeExpr(name))
				g.P("}")
			}
		}
		g.P("return ", gen.pv("ComputeRecordSizeBytes"), "(mask, payloadsSize), containsLinks")
	}
	g.P("}")
	g.P()

	// Methods for converting map fields to sorted lists of entries.
	for _, field := range message.Fields {
		if field.Desc.IsMap() {
			if err := gen.generateRecordMapEntries(builderName, field); err != nil {
				return err
			}
		}
	}
	return nil
}

// generateRecordRepeatedScalarSize emits code that computes the size
// of a repeated numeric field holding two or more values, which is
// stored in the packed layout. The size is assigned or added to a
// target, using the provided assignment prefix. Repeated string and
// bytes fields are handled by RepeatedBytesFieldSize().
func (gen *generator) generateRecordRepeatedScalarSize(field *protogen.Field, s recordScalar, assign string) {
	g := gen.g
	name := "b." + fieldName(field)
	gen.generateRecordPackedWidth(field, s, "valueSize")
	g.P(assign, " ", gen.pv("ComputePackedSizeBytes"), "(len(", name, "), valueSize)")
}

// generateRecordPackedWidth emits code that computes the width of the
// values of a repeated scalar field stored in the packed layout.
func (gen *generator) generateRecordPackedWidth(field *protogen.Field, s recordScalar, variable string) {
	g := gen.g
	if s.fixedSizeBytes != 0 {
		g.P(variable, " := ", s.fixedSizeBytes)
		return
	}
	g.P(variable, " := 0")
	g.P("for _, element := range b.", fieldName(field), " {")
	g.P(variable, " = max(", variable, ", ", s.packedSizeExpr("element"), ")")
	g.P("}")
}

// generateRecordMapEntries emits a method that converts the contents of
// a map field to a sorted list of entry messages, so that it can be
// stored as a list in the record layout.
func (gen *generator) generateRecordMapEntries(builderName string, field *protogen.Field) error {
	g := gen.g
	name := "b." + fieldName(field)
	entryBuilder := g.QualifiedGoIdent(gen.builderIdent(field.Message))
	g.P("// ", fieldName(field), "Entries returns the entries of map field ", field.Desc.Name(), ", sorted by key.")
	g.P("func (b *", builderName, ") ", fieldName(field), "Entries() []", gen.builtType(field.Message), " {")
	g.P("if len(", name, ") == 0 {")
	g.P("return nil")
	g.P("}")
	g.P("entries := make([]", gen.builtType(field.Message), ", 0, len(", name, "))")
	g.P("for _, key := range ", g.QualifiedGoIdent(protogen.GoImportPath("slices").Ident("Sorted")), "(", g.QualifiedGoIdent(protogen.GoImportPath("maps").Ident("Keys")), "(", name, ")) {")
	g.P("entries = append(entries, (&", entryBuilder, "{}).SetKey(key).SetValue(", name, "[key]).Build())")
	g.P("}")
	g.P("return entries")
	g.P("}")
	g.P()
	return nil
}

func (gen *generator) generateRecordAppendTo(message *protogen.Message, builderName string) error {
	g := gen.g
	g.P("// AppendTo appends the marshaled message to a buffer.")
	g.P("func (b *", builderName, ") AppendTo(dst []byte) []byte {")
	switch {
	case codegen.IsLink(message.Desc):
		g.P("return ", g.QualifiedGoIdent(protogen.GoImportPath("encoding/binary").Ident("LittleEndian")), ".AppendUint32(dst, b.index)")
		g.P("}")
		g.P()
		return nil
	case codegen.IsLinkSet(message.Desc):
		g.P("return ", gen.pv("AppendLinkSet"), "(dst, b.indices)")
		g.P("}")
		g.P()
		return nil
	}
	fields := recordFields(message)
	if len(fields) == 0 {
		g.P("return dst")
		g.P("}")
		g.P()
		return nil
	}
	// Compute the presence mask, and the sizes and link kinds of
	// all fields that are present, so that the header can be
	// emitted.
	gen.generateRecordMapEntriesLocals(message)
	// At most one member of each oneof is present, so the number
	// of fields that are present is bounded by the number of fields
	// outside of oneofs, plus the number of oneofs.
	maximumPresentFields := 0
	for _, field := range fields {
		if !isRealOneof(field) {
			maximumPresentFields++
		}
	}
	for _, oneof := range message.Oneofs {
		if !oneof.Desc.IsSynthetic() {
			maximumPresentFields++
		}
	}
	g.P("var mask uint64")
	g.P("var sizes [", maximumPresentFields, "]int")
	g.P("var kinds [", maximumPresentFields, "]", gen.pv("LinkKind"))
	g.P("n := 0")
	units, err := gen.recordUnits(message, false)
	if err != nil {
		return err
	}
	for _, unit := range units {
		if len(unit.fields) > 1 {
			if err := gen.generateMergedOneofSize(unit); err != nil {
				return err
			}
			continue
		}
		field := unit.fields[0]
		name := valueExpr(field)
		present := isListPresentExpr(field)
		if !field.Desc.IsList() && !field.Desc.IsMap() {
			var err error
			present, err = gen.isPresentExpr(field)
			if err != nil {
				return err
			}
		}
		g.P("if ", present, " {")
		g.P("mask |= ", codegen.RecordFieldBit(field))
		switch {
		case field.Desc.IsMap() || (field.Desc.IsList() && field.Desc.Kind() == protoreflect.MessageKind):
			elements := recordListElements(field)
			g.P("sizes[n], kinds[n], _ = ", gen.pv("RepeatedMessageFieldSize"), "(", elements, ")")
		case field.Desc.Kind() == protoreflect.MessageKind:
			g.P("sizes[n] = ", name, ".SizeBytes()")
			if codegen.IsLinkSet(field.Message.Desc) {
				g.P("kinds[n] = ", gen.pv("LinkSetKind"), "(sizes[n])")
			} else {
				g.P("if ", name, ".ContainsLinks() {")
				g.P("kinds[n] = ", gen.pv("LinkKindSingle"))
				g.P("}")
			}
		case field.Desc.IsList():
			s, err := gen.recordScalarOf(field.Desc)
			if err != nil {
				return err
			}
			if field.Desc.Kind() == protoreflect.StringKind || field.Desc.Kind() == protoreflect.BytesKind {
				g.P("sizes[n], kinds[n] = ", gen.pv("RepeatedBytesFieldSize"), "(", name, ")")
				break
			}
			g.P("if len(", name, ") == 1 {")
			g.P("sizes[n] = ", s.sizeExpr(name+"[0]"))
			g.P("} else {")
			gen.generateRecordRepeatedScalarSize(field, s, "sizes[n] =")
			g.P("kinds[n] = ", gen.pv("LinkKindPacked"))
			g.P("}")
		default:
			s, err := gen.recordScalarOf(field.Desc)
			if err != nil {
				return err
			}
			g.P("sizes[n] = ", s.sizeExpr(name))
		}
		g.P("n++")
		g.P("}")
	}
	g.P("if mask == 0 {")
	g.P("return dst")
	g.P("}")
	g.P("dst = ", gen.pv("AppendRecordHeader"), "(dst, mask, sizes[:n], kinds[:n])")

	// Emit the payloads of all fields that are present.
	for _, unit := range units {
		if len(unit.fields) > 1 {
			if err := gen.generateMergedOneofAppend(unit); err != nil {
				return err
			}
			continue
		}
		field := unit.fields[0]
		name := valueExpr(field)
		g.P("if mask&", codegen.RecordFieldBit(field), " != 0 {")
		switch {
		case field.Desc.IsMap() || (field.Desc.IsList() && field.Desc.Kind() == protoreflect.MessageKind):
			elements := recordListElements(field)
			g.P("dst = ", gen.pv("AppendRepeatedMessageField"), "(dst, ", elements, ")")
		case field.Desc.Kind() == protoreflect.MessageKind:
			g.P("dst = ", name, ".AppendTo(dst)")
		case field.Desc.IsList():
			s, err := gen.recordScalarOf(field.Desc)
			if err != nil {
				return err
			}
			if field.Desc.Kind() == protoreflect.StringKind || field.Desc.Kind() == protoreflect.BytesKind {
				g.P("dst = ", gen.pv("AppendRepeatedBytesField"), "(dst, ", name, ")")
				break
			}
			g.P("if len(", name, ") == 1 {")
			g.P("dst = ", s.appendExpr("dst", name+"[0]"))
			g.P("} else {")
			gen.generateRecordPackedWidth(field, s, "valueSize")
			g.P("dst = ", gen.pv("AppendPackedHeader"), "(dst, len(", name, "), valueSize, false)")
			g.P("for _, element := range ", name, " {")
			g.P("dst = ", s.packedAppendExpr("dst", "element", "valueSize"))
			g.P("}")
			g.P("}")
		default:
			s, err := gen.recordScalarOf(field.Desc)
			if err != nil {
				return err
			}
			g.P("dst = ", s.appendExpr("dst", name))
		}
		g.P("}")
	}
	g.P("return dst")
	g.P("}")
	g.P()
	return nil
}

// recordUnit is a group of fields that is handled by a single block of
// code when computing sizes and marshaling. Fields are only grouped if
// they are members of the same oneof, are stored in the same field of
// the builder, and are encoded identically. As at most one member of a
// oneof is set, a group contributes at most one field to the record.
type recordUnit struct {
	fields []*protogen.Field
}

// mask returns the bits in the presence mask of the record of the
// fields in the group.
func (u recordUnit) mask() string {
	return codegen.RecordFieldsMask(u.fields)
}

// oneofGroupKey returns a key that is identical for members of oneofs
// that may be grouped.
func (gen *generator) oneofGroupKey(field *protogen.Field) (string, error) {
	slot := fieldName(field)
	if field.Desc.Kind() == protoreflect.MessageKind {
		if codegen.IsLinkSet(field.Message.Desc) {
			// Sets of links have a link kind that depends
			// on their size.
			return fmt.Sprint("link_set:", field.Desc.Number()), nil
		}
		return "message:" + slot, nil
	}
	s, err := gen.recordScalarOf(field.Desc)
	if err != nil {
		return "", err
	}
	return "scalar:" + slot + ":" + s.sizeExpr("v") + ":" + s.appendExpr("dst", "v"), nil
}

// recordUnits groups the fields of a message, which are visited in the
// order in which they are stored. If acrossRuns is set, members of the
// same oneof are grouped even if they are not adjacent. This is
// permitted when computing sizes, but not when marshaling, as payloads
// are stored in the order of the field numbers.
func (gen *generator) recordUnits(message *protogen.Message, acrossRuns bool) ([]recordUnit, error) {
	var units []recordUnit
	var runOneof *protogen.Oneof
	groups := map[string]int{}
	for _, field := range recordFields(message) {
		if !isRealOneof(field) || field.Desc.IsList() {
			runOneof = nil
			units = append(units, recordUnit{fields: []*protogen.Field{field}})
			continue
		}
		if runOneof != field.Oneof && !acrossRuns {
			runOneof = field.Oneof
			groups = map[string]int{}
		}
		key, err := gen.oneofGroupKey(field)
		if err != nil {
			return nil, err
		}
		key = field.Oneof.GoName + "/" + key
		if index, ok := groups[key]; ok {
			units[index].fields = append(units[index].fields, field)
		} else {
			groups[key] = len(units)
			units = append(units, recordUnit{fields: []*protogen.Field{field}})
		}
	}
	return units, nil
}

// generateMergedOneofSizeBody emits the statements that account for the
// size of a group of members of a oneof, of which one is known to be
// present.
func (gen *generator) generateMergedOneofSizeBody(unit recordUnit, sizeTarget string, onLinks func()) error {
	g := gen.g
	field := unit.fields[0]
	name := valueExpr(field)
	if field.Desc.Kind() == protoreflect.MessageKind {
		g.P(sizeTarget, " ", name, ".SizeBytes()")
		g.P("if ", name, ".ContainsLinks() {")
		onLinks()
		g.P("}")
		return nil
	}
	s, err := gen.recordScalarOf(field.Desc)
	if err != nil {
		return err
	}
	g.P(sizeTarget, " ", s.sizeExpr(name))
	return nil
}

// generateMergedOneofComputeSize emits code for ComputeSize() that
// accounts for a group of members of a oneof.
func (gen *generator) generateMergedOneofComputeSize(unit recordUnit) error {
	g := gen.g
	g.P("if members := b.state & ", unit.mask(), "; members != 0 {")
	g.P("mask |= uint64(members)")
	if err := gen.generateMergedOneofSizeBody(unit, "payloadsSize +=", func() {
		g.P("containsLinks = true")
	}); err != nil {
		return err
	}
	g.P("}")
	return nil
}

// generateMergedOneofSize emits code for AppendTo() that computes the
// size and link kind of a group of members of a oneof.
func (gen *generator) generateMergedOneofSize(unit recordUnit) error {
	g := gen.g
	g.P("if members := b.state & ", unit.mask(), "; members != 0 {")
	g.P("mask |= uint64(members)")
	if err := gen.generateMergedOneofSizeBody(unit, "sizes[n] =", func() {
		g.P("kinds[n] = ", gen.pv("LinkKindSingle"))
	}); err != nil {
		return err
	}
	g.P("n++")
	g.P("}")
	return nil
}

// generateMergedOneofAppend emits code for AppendTo() that appends the
// payload of a group of members of a oneof.
func (gen *generator) generateMergedOneofAppend(unit recordUnit) error {
	g := gen.g
	field := unit.fields[0]
	name := valueExpr(field)
	g.P("if mask&", unit.mask(), " != 0 {")
	if field.Desc.Kind() == protoreflect.MessageKind {
		g.P("dst = ", name, ".AppendTo(dst)")
	} else {
		s, err := gen.recordScalarOf(field.Desc)
		if err != nil {
			return err
		}
		g.P("dst = ", s.appendExpr("dst", name))
	}
	g.P("}")
	return nil
}
