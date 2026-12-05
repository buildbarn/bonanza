package builder

import (
	"cmp"
	"fmt"
	"slices"

	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/schema"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// recordScalar describes how a scalar field is stored in the record
// layout. sizeExpr yields the size of the value as an int.
type recordScalar struct {
	sizeExpr   func(v string) string
	appendExpr func(dst, v string) string
}

func (gen *generator) recordScalarOf(field *schema.Field) (recordScalar, error) {
	signed := func(conv string) recordScalar {
		return recordScalar{
			sizeExpr: func(v string) string {
				return gen.pv("SizeInt") + "(" + fmt.Sprintf(conv, v) + ")"
			},
			appendExpr: func(dst, v string) string {
				return gen.pv("AppendInt") + "(" + dst + ", " + fmt.Sprintf(conv, v) + ")"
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
		}
	}
	switch field.Kind {
	case protoreflect.BoolKind:
		return recordScalar{
			sizeExpr:   func(v string) string { return gen.pv("SizeBool") + "(" + v + ")" },
			appendExpr: func(dst, v string) string { return gen.pv("AppendBool") + "(" + dst + ", " + v + ")" },
		}, nil
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind,
		protoreflect.EnumKind:
		return signed("int64(%s)"), nil
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind, protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return unsigned("uint64(%s)"), nil
	case protoreflect.FloatKind:
		// Values of fields of type float are widened to double
		// precision before being stored.
		return float(gen.pv("WidenFloat32") + "(%s)"), nil
	case protoreflect.DoubleKind:
		return float("%s"), nil
	case protoreflect.BytesKind:
		if field.DeferredPayload {
			return recordScalar{
				sizeExpr:   func(v string) string { return "int(" + v + ".SizeBytes())" },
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
		return recordScalar{}, fmt.Errorf("field %s has unsupported kind %s", field.FullName, field.Kind)
	}
}

// recordFields returns the fields of a message in the order in which
// they are stored in the record layout: by field number.
func recordFields(message *schema.Message) []*schema.Field {
	return slices.SortedFunc(slices.Values(message.Fields), func(a, b *schema.Field) int {
		return cmp.Compare(a.Number, b.Number)
	})
}

func (gen *generator) generateRecordComputeSize(message *schema.Message, builderName string) error {
	g := gen.g
	g.P("// ComputeSize returns the size of the marshaled message, and its")
	g.P("// flags.")
	g.P("func (b *", builderName, ") ComputeSize() (uint32, ", gen.pv("PayloadFlags"), ") {")
	g.P("var mask uint64")
	// Sizes are added using 64-bit arithmetic, so that sizes of
	// payloads that are too large to be marshaled, which saturate
	// at math.MaxUint32, can be added without overflowing.
	g.P("var payloadsSize uint64")
	g.P("var flags ", gen.pv("PayloadFlags"))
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
		case codegen.IsLinkField(field) && !field.IsList:
			present, err := gen.isPresentExpr(field)
			if err != nil {
				return err
			}
			g.P("if ", present, " {")
			g.P("mask |= ", bit)
			g.P("payloadsSize += ", gen.pv("LinkSizeBytes"))
			g.P("flags |= ", gen.pv("LinkFlags"))
			g.P("}")
		case field.IsList:
			g.P("if ", name, ".IsSet() {")
			g.P("mask |= ", bit)
			g.P("elementsSize, _ := ", name, ".FieldSize()")
			g.P("payloadsSize += uint64(elementsSize)")
			g.P("flags |= ", name, ".Flags()")
			g.P("}")
		case field.Kind == protoreflect.MessageKind:
			present, err := gen.isPresentExpr(field)
			if err != nil {
				return err
			}
			g.P("if ", present, " {")
			g.P("mask |= ", bit)
			g.P("payloadsSize += uint64(", name, ".SizeBytes())")
			g.P("flags |= ", name, ".Flags()")
			g.P("}")
		default:
			s, err := gen.recordScalarOf(field)
			if err != nil {
				return err
			}
			present, err := gen.isPresentExpr(field)
			if err != nil {
				return err
			}
			g.P("if ", present, " {")
			g.P("mask |= ", bit)
			g.P("payloadsSize += uint64(", s.sizeExpr(name), ")")
			g.P("}")
		}
	}
	g.P("return ", gen.pv("ComputeRecordSizeBytes"), "(mask, payloadsSize), flags")
	g.P("}")
	g.P()

	return nil
}

func (gen *generator) generateRecordAppendTo(message *schema.Message, builderName string) error {
	g := gen.g
	g.P("// AppendTo appends the marshaled message to a buffer.")
	g.P("func (b *", builderName, ") AppendTo(dst []byte) []byte {")
	fields := recordFields(message)
	if len(fields) == 0 {
		g.P("return dst")
		g.P("}")
		g.P()
		return nil
	}
	// Compute the presence mask, and the sizes and field layouts of
	// all fields that are present, so that the header can be
	// emitted.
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
		if !oneof.IsSynthetic {
			maximumPresentFields++
		}
	}
	g.P("var mask uint64")
	g.P("var sizes [", maximumPresentFields, "]int")
	g.P("var layouts [", maximumPresentFields, "]", gen.pv("FieldLayout"))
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
		present := "b." + fieldName(field) + ".IsSet()"
		if !field.IsList {
			var err error
			present, err = gen.isPresentExpr(field)
			if err != nil {
				return err
			}
		}
		g.P("if ", present, " {")
		g.P("mask |= ", codegen.RecordFieldBit(field))
		switch {
		case codegen.IsLinkField(field) && !field.IsList:
			g.P("sizes[n], layouts[n] = ", gen.pv("LinkSizeBytes"), ", ", gen.pv("FieldLayoutLinkOrMessageWithLinks"))
		case field.IsList:
			g.P("size, layout := ", name, ".FieldSize()")
			g.P("sizes[n], layouts[n] = int(size), layout")
		case field.Kind == protoreflect.MessageKind:
			g.P("sizes[n] = int(", name, ".SizeBytes())")
			g.P("if ", name, ".ContainsLinks() {")
			g.P("layouts[n] = ", gen.pv("FieldLayoutLinkOrMessageWithLinks"))
			g.P("}")
		default:
			s, err := gen.recordScalarOf(field)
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
	g.P("dst = ", gen.pv("AppendRecordHeader"), "(dst, mask, sizes[:n], layouts[:n])")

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
		case codegen.IsLinkField(field) && !field.IsList:
			g.P("dst = ", gen.pv("AppendLink"), "(dst, int(*", name, "))")
		case field.IsList:
			g.P("dst = ", name, ".AppendTo(dst)")
		case field.Kind == protoreflect.MessageKind:
			g.P("dst = ", name, ".AppendTo(dst)")
		default:
			s, err := gen.recordScalarOf(field)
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
	fields []*schema.Field
}

// mask returns the bits in the presence mask of the record of the
// fields in the group.
func (u recordUnit) mask() string {
	return codegen.RecordFieldsMask(u.fields)
}

// oneofGroupKey returns a key that is identical for members of oneofs
// that may be grouped.
func (gen *generator) oneofGroupKey(field *schema.Field) (string, error) {
	slot := fieldName(field)
	if codegen.IsLinkField(field) {
		return "link:" + slot, nil
	}
	if field.Kind == protoreflect.MessageKind {
		return "message:" + slot, nil
	}
	s, err := gen.recordScalarOf(field)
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
func (gen *generator) recordUnits(message *schema.Message, acrossRuns bool) ([]recordUnit, error) {
	var units []recordUnit
	var runOneof *schema.Oneof
	groups := map[string]int{}
	for _, field := range recordFields(message) {
		if !isRealOneof(field) || field.IsList {
			runOneof = nil
			units = append(units, recordUnit{fields: []*schema.Field{field}})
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
			units = append(units, recordUnit{fields: []*schema.Field{field}})
		}
	}
	return units, nil
}

// generateMergedOneofSizeBody emits the statements that account for the
// size of a group of members of a oneof, of which one is known to be
// present. Sizes are converted to a given integer type.
func (gen *generator) generateMergedOneofSizeBody(unit recordUnit, sizeTarget, sizeType string, onLinks func()) error {
	g := gen.g
	field := unit.fields[0]
	name := valueExpr(field)
	if codegen.IsLinkField(field) {
		g.P(sizeTarget, " ", gen.pv("LinkSizeBytes"))
		onLinks()
		return nil
	}
	if field.Kind == protoreflect.MessageKind {
		g.P(sizeTarget, " ", sizeType, "(", name, ".SizeBytes())")
		g.P("if ", name, ".ContainsLinks() {")
		onLinks()
		g.P("}")
		return nil
	}
	s, err := gen.recordScalarOf(field)
	if err != nil {
		return err
	}
	if sizeType == "int" {
		g.P(sizeTarget, " ", s.sizeExpr(name))
	} else {
		g.P(sizeTarget, " ", sizeType, "(", s.sizeExpr(name), ")")
	}
	return nil
}

// generateMergedOneofComputeSize emits code for ComputeSize() that
// accounts for a group of members of a oneof.
func (gen *generator) generateMergedOneofComputeSize(unit recordUnit) error {
	g := gen.g
	g.P("if members := b.state & ", unit.mask(), "; members != 0 {")
	g.P("mask |= uint64(members)")
	if field := unit.fields[0]; codegen.IsLinkField(field) {
		g.P("payloadsSize += ", gen.pv("LinkSizeBytes"))
		g.P("flags |= ", gen.pv("LinkFlags"))
	} else if field.Kind == protoreflect.MessageKind {
		name := valueExpr(field)
		g.P("payloadsSize += uint64(", name, ".SizeBytes())")
		g.P("flags |= ", name, ".Flags()")
	} else if err := gen.generateMergedOneofSizeBody(unit, "payloadsSize +=", "uint64", func() {}); err != nil {
		return err
	}
	g.P("}")
	return nil
}

// generateMergedOneofSize emits code for AppendTo() that computes the
// size and field layout of a group of members of a oneof.
func (gen *generator) generateMergedOneofSize(unit recordUnit) error {
	g := gen.g
	g.P("if members := b.state & ", unit.mask(), "; members != 0 {")
	g.P("mask |= uint64(members)")
	if err := gen.generateMergedOneofSizeBody(unit, "sizes[n] =", "int", func() {
		g.P("layouts[n] = ", gen.pv("FieldLayoutLinkOrMessageWithLinks"))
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
	if codegen.IsLinkField(field) {
		g.P("dst = ", gen.pv("AppendLink"), "(dst, int(*", name, "))")
	} else if field.Kind == protoreflect.MessageKind {
		g.P("dst = ", name, ".AppendTo(dst)")
	} else {
		s, err := gen.recordScalarOf(field)
		if err != nil {
			return err
		}
		g.P("dst = ", s.appendExpr("dst", name))
	}
	g.P("}")
	return nil
}
