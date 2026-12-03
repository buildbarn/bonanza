package starlark

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"
)

// Subrule corresponds to a Starlark value of a subrule. Subrules are
// effectively simplified rules that cannot be instantiated in the form
// of rule targets. Instead, they can be invoked as part of the
// implementation function of a rule or another subrule.
//
// Subrules effectively act as utility functions that also have label
// attributes bound to them.
type Subrule[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	LateNamedValue
	definition SubruleDefinition[TReference, TMetadata]
}

var (
	_ eval.Callable                                                       = (*Subrule[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ EncodableValue[object.LocalReference, model_core.ReferenceMetadata] = (*Subrule[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ NamedGlobal                                                         = (*Subrule[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// NewSubrule returns a Starlark value corresponding to a subrule. Such
// values are typically created using the subrule() function.
func NewSubrule[TReference any, TMetadata model_core.ReferenceMetadata](identifier *pg_label.CanonicalStarlarkIdentifier, definition SubruleDefinition[TReference, TMetadata]) eval.Value {
	return &Subrule[TReference, TMetadata]{
		LateNamedValue: LateNamedValue{
			Identifier: identifier,
		},
		definition: definition,
	}
}

// Repr writes the representation of the value.
func (Subrule[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<subrule>")
	return nil
}

// Type returns the type name of a subrule value.
func (Subrule[TReference, TMetadata]) Type() string {
	return "subrule"
}

// Truth returns whether a subrule should evaluate to true or false when
// implicitly converted to a boolean value. Subrules always evaluate to
// true.
func (Subrule[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// Name returns the name of the subrule. This typically corresponds to
// the Starlark identifier of the global variable to which the subrule
// is assigned. If no such assignment is made, a placeholder string is
// returned.
func (sr *Subrule[TReference, TMetadata]) Name() string {
	if sr.Identifier == nil {
		return "subrule"
	}
	return sr.Identifier.GetStarlarkIdentifier().String()
}

// checkSubruleAttrs validates that the attrs of a subrule only use
// the subset of features that are permitted for subrules. Subrule attrs
// must be private, must be of type label or label_list, must have a
// default value, and may not use user-defined transitions.
//
// These restrictions guarantee that the values of subrule attrs only
// depend on the subrule and the configuration of the rule invoking
// it, which allows them to be configured eagerly, prior to invoking
// the rule's implementation function.
func checkSubruleAttrs[TReference any, TMetadata model_core.ReferenceMetadata](attrs map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata]) error {
	for _, name := range slices.SortedFunc(
		maps.Keys(attrs),
		func(a, b pg_label.StarlarkIdentifier) int { return strings.Compare(a.String(), b.String()) },
	) {
		nameStr := name.String()
		if !strings.HasPrefix(nameStr, "_") {
			return fmt.Errorf("attr %#v: subrule attrs must be private", nameStr)
		}
		attr := attrs[name]
		var cfg TransitionDefinition[TReference, TMetadata]
		switch attrType := attr.attrType.(type) {
		case *labelAttrType[TReference, TMetadata]:
			cfg = attrType.valueOptions.Cfg
		case *labelListAttrType[TReference, TMetadata]:
			cfg = attrType.listValueOptions.Cfg
		default:
			return fmt.Errorf("attr %#v: subrule attrs must be of type label or label_list, not %s", nameStr, attrType.Type())
		}
		if attr.defaultValue == nil {
			return fmt.Errorf("attr %#v: subrule attrs must have a default value", nameStr)
		}
		if cfg.isUserDefinedTransition() {
			return fmt.Errorf("attr %#v: subrule attrs cannot use user-defined transitions", nameStr)
		}
	}
	return nil
}

// SubruleInvokerKey is the key under which the SubruleInvoker should be
// registered as a local variable in the Starlark thread.
const SubruleInvokerKey = "subrule_invoker"

// SubruleInvoker is a callback type that is invoked when a rule
// implementation calls into a subrule. It is the callback's
// responsibility for actually executing the subrule and returning the
// subrule's return value.
type SubruleInvoker = func(subruleIdentifier pg_label.CanonicalStarlarkIdentifier, args eval.Args) (eval.Value, error)

// CallInternal is invoked when a rule implementation calls into a
// subrule.
func (sr *Subrule[TReference, TMetadata]) CallInternal(thread *eval.Thread, args eval.Args) (eval.Value, error) {
	subruleInvoker := thread.Local(SubruleInvokerKey)
	if subruleInvoker == nil {
		return nil, errors.New("subrules cannot be invoked from within this context")
	}
	if sr.Identifier == nil {
		return nil, errors.New("subrule does not have a name")
	}
	return subruleInvoker.(SubruleInvoker)(*sr.Identifier, args)
}

// EncodeValue encodes a subrule to a Starlark value Protobuf message.
// This allows it to be written to storage and subsequently reloaded
// during target configuration.
func (sr *Subrule[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	if sr.Identifier == nil {
		return EncodedValue[TMetadata]{}, errors.New("subrule does not have a name")
	}
	if currentIdentifier == nil || *currentIdentifier != *sr.Identifier {
		// Not the canonical identifier under which this subrule
		// is known. Emit a reference.
		return newSimpleEncodedValue[TMetadata](
			(&model_starlark_pb.ValueBuilder{}).SetSubrule(
				(&model_starlark_pb.SubruleBuilder{}).SetReference(sr.Identifier.String()).Build(),
			),
		), nil
	}

	definition, err := sr.definition.Encode(thread, path, options)
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}
	return newEncodedValue(
		(&model_starlark_pb.ValueBuilder{}).SetSubrule(
			(&model_starlark_pb.SubruleBuilder{}).SetDefinition(definition.Message.Build()).Build(),
		),
		definition.Patcher,
	), nil
}

// encodeSubruleIdentifiers converts a list of subrules to a sorted
// list of identifiers without duplicates.
func encodeSubruleIdentifiers[TReference any, TMetadata model_core.ReferenceMetadata](subrules []*Subrule[TReference, TMetadata]) ([]string, error) {
	subruleIdentifiers := make([]string, 0, len(subrules))
	for i, subrule := range subrules {
		if subrule.Identifier == nil {
			return nil, fmt.Errorf("subrule at index %d does not have an identifier", i)
		}
		subruleIdentifiers = append(subruleIdentifiers, subrule.Identifier.String())
	}
	slices.Sort(subruleIdentifiers)
	return slices.Compact(subruleIdentifiers), nil
}

// SubruleDefinition contains the definition of a subrule.
type SubruleDefinition[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata], error)
}

type starlarkSubruleDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	attrs          map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata]
	implementation eval.Function
	subrules       []*Subrule[TReference, TMetadata]
}

// NewStarlarkSubruleDefinition creates the definition of a subrule,
// given the parameters that were provided to the subrule() function.
func NewStarlarkSubruleDefinition[TReference any, TMetadata model_core.ReferenceMetadata](
	attrs map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata],
	implementation eval.Function,
	subrules []*Subrule[TReference, TMetadata],
) SubruleDefinition[TReference, TMetadata] {
	return &starlarkSubruleDefinition[TReference, TMetadata]{
		attrs:          attrs,
		implementation: implementation,
		subrules:       subrules,
	}
}

func (sd *starlarkSubruleDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata], error) {
	subruleIdentifiers, err := encodeSubruleIdentifiers(sd.subrules)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata]{}, err
	}

	implementation, err := EncodeFunction(thread, sd.implementation, path, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata]{}, err
	}
	patcher := implementation.Patcher

	namedAttrs, err := encodeNamedAttrs(thread, sd.attrs, path, options)
	if err != nil {
		patcher.Discard()
		return model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata]{}, err
	}

	definition := &model_starlark_pb.Subrule_DefinitionBuilder{}
	definition.SetAttrs(protorecord.BuildAll(namedAttrs.Merge(patcher)))
	return model_core.NewPatchedMessage(
		definition.
			SetImplementation(implementation.Message).
			SetSubruleIdentifiers(protorecord.BuildRepeatedString(subruleIdentifiers...)),
		patcher,
	), nil
}

type protoSubruleDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct{}

// NewProtoSubruleDefinition contains the definition of a subrule that
// was declared in another .bzl file and has subsequently been written
// to storage.
//
// As subrules are only accessed during target configuration and this is
// not done by directly referencing the Starlark value object, there is no need
// for this type to retain any information. There is also no way for the
// definition of a subrule to be carried over between .bzl files, as such
// indirection is always done by referencing the original identifier of the
// subrule. This type therefore merely acts as a placeholder.
func NewProtoSubruleDefinition[TReference any, TMetadata model_core.ReferenceMetadata]() SubruleDefinition[TReference, TMetadata] {
	return &protoSubruleDefinition[TReference, TMetadata]{}
}

func (protoSubruleDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Subrule_DefinitionBuilder, TMetadata], error) {
	panic("rule definition was already encoded previously")
}
