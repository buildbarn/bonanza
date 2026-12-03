package starlark

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"
)

// Aspect represents a Starlark aspect object. Aspects allow augmenting
// build dependency graphs with additional information and actions.
type Aspect[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	LateNamedValue
	definition AspectDefinition[TReference, TMetadata]
}

var (
	_ EncodableValue[object.LocalReference, model_core.ReferenceMetadata] = (*Aspect[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ NamedGlobal                                                         = (*Aspect[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// NewAspect creates a new Starlark aspect object, which is typically
// performed by calling the aspect() constructor function.
func NewAspect[TReference any, TMetadata model_core.ReferenceMetadata](identifier *pg_label.CanonicalStarlarkIdentifier, definition AspectDefinition[TReference, TMetadata]) eval.Value {
	return &Aspect[TReference, TMetadata]{
		LateNamedValue: LateNamedValue{
			Identifier: identifier,
		},
		definition: definition,
	}
}

// Repr writes the representation of the value.
func (Aspect[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<aspect>")
	return nil
}

// Type returns the type name of a Starlark aspect object in string
// form.
func (Aspect[TReference, TMetadata]) Type() string {
	return "Aspect"
}

// Truth returns whether a Starlark aspect object is a "truthy" or a
// "falsy". Starlark aspect objects are always "truthy".
func (Aspect[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// EncodeValue encodes a Starlark aspect object as a Protobuf message,
// so that it can be written to storage.
func (a *Aspect[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	if a.Identifier == nil {
		return EncodedValue[TMetadata]{}, errors.New("aspect does not have a name")
	}
	if currentIdentifier == nil || *currentIdentifier != *a.Identifier {
		// Not the canonical identifier under which this aspect
		// is known. Emit a reference.
		return newSimpleEncodedValue[TMetadata](
			(&model_starlark_pb.ValueBuilder{}).SetAspect(
				(&model_starlark_pb.AspectBuilder{}).SetReference(a.Identifier.String()).Build(),
			),
		), nil
	}

	definition, err := a.definition.Encode(thread, path, options)
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}
	return newEncodedValue(
		(&model_starlark_pb.ValueBuilder{}).SetAspect(
			(&model_starlark_pb.AspectBuilder{}).SetDefinition(definition.Message.Build()).Build(),
		),
		definition.Patcher,
	), nil
}

// encodeAspectIdentifiers converts a list of aspects to a list of
// aspect identifiers, preserving the original order. Duplicates are
// removed, retaining the first occurrence.
func encodeAspectIdentifiers[TReference any, TMetadata model_core.ReferenceMetadata](aspects []*Aspect[TReference, TMetadata]) ([]string, error) {
	aspectIdentifiers := make([]string, 0, len(aspects))
	seen := make(map[string]struct{}, len(aspects))
	for i, aspect := range aspects {
		if aspect.Identifier == nil {
			return nil, fmt.Errorf("aspect at index %d does not have a name", i)
		}
		aspectIdentifier := aspect.Identifier.String()
		if _, ok := seen[aspectIdentifier]; !ok {
			seen[aspectIdentifier] = struct{}{}
			aspectIdentifiers = append(aspectIdentifiers, aspectIdentifier)
		}
	}
	return aspectIdentifiers, nil
}

// checkAspectAttrs validates that the attrs of an aspect only use the
// subset of features that are permitted for aspects. Public attrs are
// parameters of the aspect, and must be of type bool, int or string.
// Private attrs must have a default value. Label attrs may not use
// user-defined transitions.
func checkAspectAttrs[TReference any, TMetadata model_core.ReferenceMetadata](attrs map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata]) error {
	for _, name := range slices.SortedFunc(
		maps.Keys(attrs),
		func(a, b pg_label.StarlarkIdentifier) int { return strings.Compare(a.String(), b.String()) },
	) {
		nameStr := name.String()
		attr := attrs[name]
		if name.IsPublic() {
			switch attr.attrType.(type) {
			case boolAttrType[TReference, TMetadata], *intAttrType[TReference, TMetadata], *stringAttrType[TReference, TMetadata]:
			default:
				return fmt.Errorf("attr %#v: public aspect attrs must be of type bool, int or string, not %s", nameStr, attr.attrType.Type())
			}
		} else {
			if attr.defaultValue == nil {
				return fmt.Errorf("attr %#v: private aspect attrs must have a default value", nameStr)
			}
			if labelOptions, ok := getAttrLabelOptions(attr.attrType); ok && labelOptions.Cfg.isUserDefinedTransition() {
				return fmt.Errorf("attr %#v: aspect attrs cannot use user-defined transitions", nameStr)
			}
		}
	}
	return nil
}

// AspectPropagationEdges describes the edges along which an aspect
// propagates, as provided to the attr_aspects and toolchains_aspects
// parameters of aspect().
type AspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata], error)
}

type fixedAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	names []string
}

// NewFixedAspectPropagationEdges creates a set of edges along which an
// aspect propagates that consists of a fixed list of names. If the list
// is empty, the aspect does not propagate.
func NewFixedAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata](names []string) AspectPropagationEdges[TReference, TMetadata] {
	sortedNames := slices.Clone(names)
	sort.Strings(sortedNames)
	return &fixedAspectPropagationEdges[TReference, TMetadata]{
		names: slices.Compact(sortedNames),
	}
}

func (pe *fixedAspectPropagationEdges[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata], error) {
	if len(pe.names) == 0 {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata]{}, nil
	}
	return model_core.NewSimplePatchedMessage[TMetadata](
		(&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).SetFixed(
			(&model_starlark_pb.Aspect_PropagationEdges_FixedBuilder{}).SetNames(protorecord.BuildRepeatedString(pe.names...)).Build(),
		),
	), nil
}

type allAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata] struct{}

// NewAllAspectPropagationEdges creates a set of edges along which an
// aspect propagates that consists of all edges, corresponding to
// providing ["*"] to aspect().
func NewAllAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata]() AspectPropagationEdges[TReference, TMetadata] {
	return allAspectPropagationEdges[TReference, TMetadata]{}
}

func (allAspectPropagationEdges[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata], error) {
	return model_core.NewSimplePatchedMessage[TMetadata](
		(&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).SetAll((&wellknown.EmptyBuilder{}).Build()),
	), nil
}

type functionAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	function eval.Function
}

// NewFunctionAspectPropagationEdges creates a set of edges along which
// an aspect propagates that is computed by invoking a Starlark function
// for each target to which the aspect is applied.
func NewFunctionAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata](function eval.Function) AspectPropagationEdges[TReference, TMetadata] {
	return &functionAspectPropagationEdges[TReference, TMetadata]{
		function: function,
	}
}

func (pe *functionAspectPropagationEdges[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata], error) {
	function, err := EncodeFunction(thread, pe.function, path, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_PropagationEdgesBuilder, TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.Aspect_PropagationEdgesBuilder{}).SetFunction(function.Message),
		function.Patcher,
	), nil
}

// newAspectPropagationEdges converts the value of the attr_aspects or
// toolchains_aspects parameter of aspect() to AspectPropagationEdges.
// The value is either a function, ["*"] to propagate along all edges,
// or a list of names. As lists of stars are unpacked first, empty lists
// are unpacked as such as well.
func newAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata](v any) AspectPropagationEdges[TReference, TMetadata] {
	switch v := v.(type) {
	case eval.Function:
		return NewFunctionAspectPropagationEdges[TReference, TMetadata](v)
	case []struct{}:
		if len(v) > 0 {
			return NewAllAspectPropagationEdges[TReference, TMetadata]()
		}
	case []string:
		return NewFixedAspectPropagationEdges[TReference, TMetadata](v)
	}
	return nil
}

// encodeAspectPropagationEdges converts the edges along which an
// aspect propagates to a Protobuf message. If the aspect does not
// propagate, nil is returned.
func encodeAspectPropagationEdges[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, pe AspectPropagationEdges[TReference, TMetadata], path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata], patcher *model_core.ReferenceMessagePatcher[TMetadata]) (*model_starlark_pb.Aspect_PropagationEdgesBuilder, error) {
	if pe == nil {
		return nil, nil
	}
	encoded, err := pe.Encode(thread, path, options)
	if err != nil {
		return nil, err
	}
	if !encoded.IsSet() {
		return nil, nil
	}
	return encoded.Merge(patcher), nil
}

// AspectDefinition contains the definition of an aspect.
type AspectDefinition[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata], error)
}

type starlarkAspectDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	attrs                   map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata]
	attrAspects             AspectPropagationEdges[TReference, TMetadata]
	execGroups              map[string]*ExecGroup[TReference, TMetadata]
	implementation          eval.Function
	requiredProviders       [][]string
	requiredAspectProviders [][]string
	provides                []string
	requires                []*Aspect[TReference, TMetadata]
	applyToGeneratingRules  bool
	subrules                []*Subrule[TReference, TMetadata]
	toolchainsAspects       AspectPropagationEdges[TReference, TMetadata]
	propagationPredicate    eval.Function
}

// NewStarlarkAspectDefinition creates the definition of an aspect,
// given the parameters that were provided to the aspect() function.
// Provider sets and lists of provider identifiers must already have
// been encoded, as these can be computed eagerly.
func NewStarlarkAspectDefinition[TReference any, TMetadata model_core.ReferenceMetadata](
	attrs map[pg_label.StarlarkIdentifier]*Attr[TReference, TMetadata],
	attrAspects AspectPropagationEdges[TReference, TMetadata],
	execGroups map[string]*ExecGroup[TReference, TMetadata],
	implementation eval.Function,
	requiredProviders [][]string,
	requiredAspectProviders [][]string,
	provides []string,
	requires []*Aspect[TReference, TMetadata],
	applyToGeneratingRules bool,
	subrules []*Subrule[TReference, TMetadata],
	toolchainsAspects AspectPropagationEdges[TReference, TMetadata],
	propagationPredicate eval.Function,
) (AspectDefinition[TReference, TMetadata], error) {
	if err := checkAspectAttrs(attrs); err != nil {
		return nil, err
	}

	return &starlarkAspectDefinition[TReference, TMetadata]{
		attrs:                   attrs,
		attrAspects:             attrAspects,
		execGroups:              execGroups,
		implementation:          implementation,
		requiredProviders:       requiredProviders,
		requiredAspectProviders: requiredAspectProviders,
		provides:                provides,
		requires:                requires,
		applyToGeneratingRules:  applyToGeneratingRules,
		subrules:                subrules,
		toolchainsAspects:       toolchainsAspects,
		propagationPredicate:    propagationPredicate,
	}, nil
}

func (ad *starlarkAspectDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata], error) {
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()

	// Release all references that have been added to the patcher if
	// encoding fails.
	success := false
	defer func() {
		if !success {
			patcher.Discard()
		}
	}()

	definition := &model_starlark_pb.Aspect_DefinitionBuilder{}

	namedAttrs, err := encodeNamedAttrs(thread, ad.attrs, path, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, err
	}
	definition.SetAttrs(protorecord.BuildAll(namedAttrs.Merge(patcher)))

	attrAspects, err := encodeAspectPropagationEdges(thread, ad.attrAspects, path, options, patcher)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, fmt.Errorf("attr_aspects: %w", err)
	}
	if attrAspects != nil {
		definition.SetAttrAspects(attrAspects.Build())
	}

	definition.SetExecGroups(protorecord.BuildAll(encodeNamedExecGroups(ad.execGroups)))

	implementation, err := EncodeFunction(thread, ad.implementation, path, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, err
	}
	definition.SetImplementation(implementation.Merge(patcher))

	definition.SetRequiredProviders(buildProviderSets(ad.requiredProviders))
	definition.SetRequiredAspectProviders(buildProviderSets(ad.requiredAspectProviders))

	requires, err := encodeAspectIdentifiers(ad.requires)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, fmt.Errorf("requires: %w", err)
	}

	subruleIdentifiers, err := encodeSubruleIdentifiers(ad.subrules)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, err
	}

	toolchainsAspects, err := encodeAspectPropagationEdges(thread, ad.toolchainsAspects, path, options, patcher)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, fmt.Errorf("toolchains_aspects: %w", err)
	}
	if toolchainsAspects != nil {
		definition.SetToolchainsAspects(toolchainsAspects.Build())
	}

	if ad.propagationPredicate != nil {
		propagationPredicate, err := EncodeFunction(thread, ad.propagationPredicate, path, options)
		if err != nil {
			return model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata]{}, err
		}
		definition.SetPropagationPredicate(propagationPredicate.Merge(patcher))
	}

	success = true
	return model_core.NewPatchedMessage(
		definition.
			SetProvides(protorecord.BuildRepeatedString(ad.provides...)).
			SetRequires(protorecord.BuildRepeatedString(requires...)).
			SetApplyToGeneratingRules(ad.applyToGeneratingRules).
			SetSubruleIdentifiers(protorecord.BuildRepeatedString(subruleIdentifiers...)),
		patcher,
	), nil
}

type protoAspectDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct{}

// NewProtoAspectDefinition contains the definition of an aspect that
// was declared in another .bzl file and has subsequently been written
// to storage.
//
// As aspects are only referenced by identifier, both by rules and other
// aspects, there is no need for this type to retain any information.
// This type therefore merely acts as a placeholder.
func NewProtoAspectDefinition[TReference any, TMetadata model_core.ReferenceMetadata]() AspectDefinition[TReference, TMetadata] {
	return &protoAspectDefinition[TReference, TMetadata]{}
}

func (protoAspectDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Aspect_DefinitionBuilder, TMetadata], error) {
	panic("aspect definition was already encoded previously")
}
