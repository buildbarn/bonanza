package starlark

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// ConfiguredTargetReference contains the properties of a Starlark Target
// object of a configured target.
//
// As an extension, Bonanza supports creating target references that are
// not configured. This means that properties like the resolved label
// and set of provider values are not always available. This is why they
// are stored in a separate struct, which is only set if targets are
// configured.
type ConfiguredTargetReference[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	label            pg_label.CanonicalLabel
	encodedProviders model_core.Message[protorecord.Repeated[model_starlark_pb.StructView], TReference]
	decodedProviders []*Struct[TReference, TMetadata]
}

// NewConfiguredTargetReference creates a ConfiguredTargetReference
// object, which contains the properties of a Starlark Target object of
// a configured target.
func NewConfiguredTargetReference[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](label pg_label.CanonicalLabel, providers model_core.Message[protorecord.Repeated[model_starlark_pb.StructView], TReference]) *ConfiguredTargetReference[TReference, TMetadata] {
	return &ConfiguredTargetReference[TReference, TMetadata]{
		label:            label,
		encodedProviders: model_core.Nested(providers, providers.Message),
		decodedProviders: make([]*Struct[TReference, TMetadata], providers.Message.Len()),
	}
}

// getProviderValue returns the instance of a provider that was yielded
// by the target. If the target did not yield an instance of the
// provider, nil is returned.
func (ctr *ConfiguredTargetReference[TReference, TMetadata]) getProviderValue(thread *eval.Thread, providerIdentifier pg_label.CanonicalStarlarkIdentifier) (*Struct[TReference, TMetadata], error) {
	providerIdentifierStr := providerIdentifier.String()
	index, ok := sort.Find(
		ctr.encodedProviders.Message.Len(),
		func(i int) int {
			return strings.Compare(providerIdentifierStr, ctr.encodedProviders.Message.At(i).GetProviderInstanceProperties().GetProviderIdentifier())
		},
	)
	if !ok {
		return nil, nil
	}

	strukt := ctr.decodedProviders[index]
	if strukt == nil {
		var err error
		strukt, err = DecodeStruct[TReference, TMetadata](
			thread,
			model_core.Nested(ctr.encodedProviders, ctr.encodedProviders.Message.At(index)),
		)
		if err != nil {
			return nil, err
		}
		ctr.decodedProviders[index] = strukt
	}
	return strukt, nil
}

// TargetReference is a Starlark value corresponding to the Target type.
// These are the values that rule implementations may access through
// ctx.attr or ctx.split_attr.
type TargetReference[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	originalLabel pg_label.ResolvedLabel
	configured    *ConfiguredTargetReference[TReference, TMetadata]
}

// NewTargetReference creates a new Starlark Target value corresponding
// to a given label, exposing struct instances corresponding to a set of
// providers. This function expects these struct instances to be
// alphabetically sorted by provider identifier.
func NewTargetReference[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](originalLabel pg_label.ResolvedLabel, configured *ConfiguredTargetReference[TReference, TMetadata]) eval.Value {
	return &TargetReference[TReference, TMetadata]{
		originalLabel: originalLabel,
		configured:    configured,
	}
}

var (
	_ EncodableValue[object.LocalReference, model_core.ReferenceMetadata] = (*TargetReference[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ eval.Comparable                                                     = (*TargetReference[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ eval.HasAttrs                                                       = (*TargetReference[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ eval.Mapping                                                        = (*TargetReference[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// Repr writes the representation of a Starlark Target value.
func (tr *TargetReference[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	if tr.configured != nil {
		p.WriteString(fmt.Sprintf("<target %s>", tr.configured.label.String()))
	} else {
		p.WriteString(fmt.Sprintf("<unconfigured target %s>", tr.originalLabel.String()))
	}
	return nil
}

// Type returns the name of the type of a Starlark Target value.
func (TargetReference[TReference, TMetadata]) Type() string {
	return "Target"
}

// Truth returns whether the Starlark Target value evaluates to true or
// false when implicitly converted to a Boolean value. Starlark Target
// values always convert to true.
func (TargetReference[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// Hash a Starlark Target value, so that it can be used as the key of a
// dictionary. As we assume that the number of targets having the same
// label, but a different configuration is fairly low, we simply hash
// the target's label.
func (tr *TargetReference[TReference, TMetadata]) Hash(thread *eval.Thread) (uint32, error) {
	return eval.Hash(thread, eval.String(tr.originalLabel.String()))
}

func (tr *TargetReference[TReference, TMetadata]) equal(thread *eval.Thread, other *TargetReference[TReference, TMetadata]) (bool, error) {
	if tr != other {
		if tr.originalLabel != other.originalLabel {
			return false, nil
		}
		if (tr.configured != nil) != (other.configured != nil) {
			return false, nil
		}
		if tr.configured != nil {
			if tr.configured.label != other.configured.label {
				return false, nil
			}
			if !model_core.ViewsEqualList(tr.configured.encodedProviders, other.configured.encodedProviders) {
				return false, nil
			}
		}
	}
	return true, nil
}

// CompareSameType can be used to compare Starlark Target values for
// equality.
func (tr *TargetReference[TReference, TMetadata]) CompareSameType(thread *eval.Thread, op syntax.Token, other eval.Value, depth int) (bool, error) {
	switch op {
	case syntax.EQL:
		return tr.equal(thread, other.(*TargetReference[TReference, TMetadata]))
	case syntax.NEQ:
		equals, err := tr.equal(thread, other.(*TargetReference[TReference, TMetadata]))
		return !equals, err
	default:
		return false, errors.New("target references cannot be compared for inequality")
	}
}

var defaultInfoProviderIdentifier = util.Must(pg_label.NewCanonicalStarlarkIdentifier("@@builtins_core+//:exports.bzl%DefaultInfo"))

// Attr returns the value of an attribute of a Starlark Target value.
//
// The only attribute provided by the Target value itself is "label",
// which returns the label of the configured target. The other
// attributes are merely forwarded to the DefaultInfo provider. This
// allows these commonly used fields to be accessed with less
// indirection.
func (tr *TargetReference[TReference, TMetadata]) Attr(thread *eval.Thread, name string) (eval.Value, error) {
	switch name {
	case "original_label":
		// Bonanza specific extension.
		return NewLabel[TReference, TMetadata](tr.originalLabel), nil
	}

	if ctr := tr.configured; ctr != nil {
		switch name {
		case "data_runfiles", "default_runfiles", "files", "files_to_run":
			// Fields provided by DefaultInfo can be accessed directly.
			defaultInfoProviderValue, err := ctr.getProviderValue(thread, defaultInfoProviderIdentifier)
			if err != nil {
				return nil, err
			}
			if defaultInfoProviderValue == nil {
				return nil, fmt.Errorf("target %#v did not yield provider %#v", ctr.label.String(), defaultInfoProviderIdentifier.String())
			}
			return defaultInfoProviderValue.Attr(thread, name)
		case "label":
			return NewLabel[TReference, TMetadata](ctr.label.AsResolved()), nil
		}
	}

	return nil, eval.NoSuchAttrError{Value: tr, Name: name}
}

var unconfiguredTargetReferenceAttrNames = []string{
	"original_label",
}

var configuredTargetReferenceAttrNames = []string{
	"data_runfiles",
	"default_runfiles",
	"files",
	"files_to_run",
	"label",
	"original_label",
}

// AttrNames returns the attribute names of a Starlark Target value.
func (tr *TargetReference[TReference, TMetadata]) AttrNames(*eval.Thread) ([]string, error) {
	if tr.configured != nil {
		return configuredTargetReferenceAttrNames, nil
	}
	return unconfiguredTargetReferenceAttrNames, nil
}

// Get the value of a given provider from the Starlark Target value.
// This is called when a rule invokes ctx.attr.myattr[MyProviderInfo].
func (tr *TargetReference[TReference, TMetadata]) Get(thread *eval.Thread, v eval.Value) (eval.Value, bool, error) {
	provider, ok := v.(*Provider[TReference, TMetadata])
	if !ok {
		return nil, false, errors.New("keys have to be of type provider")
	}
	providerIdentifier := provider.Identifier
	if providerIdentifier == nil {
		return nil, false, errors.New("provider does not have a name")
	}

	ctr := tr.configured
	if ctr == nil {
		return nil, false, errors.New("target is not configured")
	}
	providerValue, err := ctr.getProviderValue(thread, *providerIdentifier)
	if err != nil {
		return nil, false, err
	}
	if providerValue == nil {
		// Target did not yield an instance of the provider.
		return nil, false, nil
	}
	return providerValue, true, nil
}

// EncodeValue encodes a Starlark Target value to a Protobuf message, so
// that it can be written to storage and restored at a later point in
// time.
func (tr *TargetReference[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	targetReference := (&model_starlark_pb.TargetReferenceBuilder{}).SetOriginalLabel(tr.originalLabel.String())
	if ctr := tr.configured; ctr != nil {
		configured := (&model_starlark_pb.TargetReference_ConfiguredBuilder{}).SetLabel(ctr.label.String())
		createMetadata := model_core.NewExistingObjectMetadataCreator(ctr.encodedProviders.OutgoingReferences, options.ObjectCapturer)
		for provider := range ctr.encodedProviders.Message.Values() {
			configured.AddProviders(model_core.EmbedView(patcher, model_core.Nested(ctr.encodedProviders, provider), createMetadata))
		}
		targetReference.SetConfigured(configured.Build())
	}
	return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetTargetReference(targetReference.Build()), patcher), nil
}

func decodeTargetReference[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](targetReference model_core.Message[model_starlark_pb.TargetReferenceView, TReference]) (eval.Value, error) {
	originalLabelStr := targetReference.Message.GetOriginalLabel()
	originalLabel, err := pg_label.NewResolvedLabel(originalLabelStr)
	if err != nil {
		return nil, fmt.Errorf("invalid original label %#v: %w", originalLabelStr, err)
	}
	var configuredTargetReference *ConfiguredTargetReference[TReference, TMetadata]
	if configured := targetReference.Message.GetConfigured(); configured.IsSet() {
		labelStr := configured.GetLabel()
		label, err := pg_label.NewCanonicalLabel(labelStr)
		if err != nil {
			return nil, fmt.Errorf("invalid label %#v: %w", labelStr, err)
		}
		configuredTargetReference = NewConfiguredTargetReference[TReference, TMetadata](
			label,
			model_core.Nested(targetReference, configured.GetProviders()),
		)
	}
	return NewTargetReference[TReference, TMetadata](
		originalLabel,
		configuredTargetReference,
	), nil
}
