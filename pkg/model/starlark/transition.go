package starlark

import (
	"errors"
	"fmt"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// Transition is a Starlark value type that corresponds to a predeclared
// or user defined transition. Transitions can be used to mutate a
// configuration, either as part of an incoming or outgoing edge in the
// build graph.
type Transition[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	TransitionDefinition[TReference, TMetadata]
}

var (
	_ eval.Value                                                          = (*Transition[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ EncodableValue[object.LocalReference, model_core.ReferenceMetadata] = (*Transition[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ NamedGlobal                                                         = (*Transition[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// NewTransition creates a new Starlark transition value having a given
// definition. This function is typically invoked when exec_transition()
// or transition() is called.
func NewTransition[TReference any, TMetadata model_core.ReferenceMetadata](definition TransitionDefinition[TReference, TMetadata]) *Transition[TReference, TMetadata] {
	return &Transition[TReference, TMetadata]{
		TransitionDefinition: definition,
	}
}

// Repr writes the representation of the value.
func (Transition[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<transition>")
	return nil
}

// Type returns a string representation of the type of a transition.
func (Transition[TReference, TMetadata]) Type() string {
	return "transition"
}

// Truth returns whether the transition is a truthy or a falsy.
// Transitions are always truthy.
func (Transition[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

// TransitionDefinition contains the definition of a configuration
// transition. For user defined transitions this may contain all of the
// transition's properties (inputs, outputs, reference to an
// implementation function). For predeclared transitions ("exec",
// "target", config.none(), etc.), the definition may be trivial.
type TransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	EncodableValue[TReference, TMetadata]
	AssignIdentifier(identifier pg_label.CanonicalStarlarkIdentifier)
	Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.TransitionBuilder, TMetadata], error)

	// EncodeUserDefinedTransition encodes the transition in the
	// form of a Transition.UserDefined message, as used by rule(cfg
	// = ...). The target transition is encoded as an unset message.
	EncodeUserDefinedTransition(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata], error)

	// isUserDefinedTransition returns true if the transition is a
	// user-defined transition, as opposed to a predeclared
	// transition ("exec", "target", config.none(), etc.).
	isUserDefinedTransition() bool
}

type predeclaredTransitionKind int

const (
	predeclaredTransitionKindExecGroup predeclaredTransitionKind = iota
	predeclaredTransitionKindNone
	predeclaredTransitionKindTarget
	predeclaredTransitionKindUnconfigured
)

// predeclaredTransitionDefinition is the definition of one of the
// transitions that is provided by the build system ("exec", "target",
// config.none(), etc.).
type predeclaredTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	kind      predeclaredTransitionKind
	execGroup string
}

// NewExecGroupTransitionDefinition creates a transition definition
// that transitions to the execution platform of a given execution
// group. The default execution group has an empty name.
func NewExecGroupTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata](execGroup string) TransitionDefinition[TReference, TMetadata] {
	return &predeclaredTransitionDefinition[TReference, TMetadata]{
		kind:      predeclaredTransitionKindExecGroup,
		execGroup: execGroup,
	}
}

// NewNoneTransitionDefinition creates a transition definition that
// transitions to the empty configuration, corresponding to
// config.none().
func NewNoneTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata]() TransitionDefinition[TReference, TMetadata] {
	return &predeclaredTransitionDefinition[TReference, TMetadata]{
		kind: predeclaredTransitionKindNone,
	}
}

// NewTargetTransitionDefinition creates a transition definition that
// retains the current configuration, corresponding to "target".
func NewTargetTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata]() TransitionDefinition[TReference, TMetadata] {
	return &predeclaredTransitionDefinition[TReference, TMetadata]{
		kind: predeclaredTransitionKindTarget,
	}
}

// NewUnconfiguredTransitionDefinition creates a transition definition
// that causes targets to be referenced without a configuration.
func NewUnconfiguredTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata]() TransitionDefinition[TReference, TMetadata] {
	return &predeclaredTransitionDefinition[TReference, TMetadata]{
		kind: predeclaredTransitionKindUnconfigured,
	}
}

func (predeclaredTransitionDefinition[TReference, TMetadata]) isUserDefinedTransition() bool {
	return false
}

func (predeclaredTransitionDefinition[TReference, TMetadata]) AssignIdentifier(identifier pg_label.CanonicalStarlarkIdentifier) {
	// Predeclared transitions are compact enough that it doesn't
	// make sense to have them named.
}

func (td *predeclaredTransitionDefinition[TReference, TMetadata]) encodeBuilder() *model_starlark_pb.TransitionBuilder {
	transition := &model_starlark_pb.TransitionBuilder{}
	switch td.kind {
	case predeclaredTransitionKindExecGroup:
		transition.SetExecGroup(td.execGroup)
	case predeclaredTransitionKindNone:
		transition.SetNone((&wellknown.EmptyBuilder{}).Build())
	case predeclaredTransitionKindTarget:
		transition.SetTarget((&wellknown.EmptyBuilder{}).Build())
	case predeclaredTransitionKindUnconfigured:
		transition.SetUnconfigured((&wellknown.EmptyBuilder{}).Build())
	default:
		panic("unknown transition kind")
	}
	return transition
}

func (td *predeclaredTransitionDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.TransitionBuilder, TMetadata], error) {
	return model_core.NewSimplePatchedMessage[TMetadata](td.encodeBuilder()), nil
}

func (td *predeclaredTransitionDefinition[TReference, TMetadata]) EncodeUserDefinedTransition(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata], error) {
	if td.kind != predeclaredTransitionKindTarget {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata]{}, errors.New("transition is not a target or user-defined transition")
	}
	return model_core.NewSimplePatchedMessage[TMetadata](protorecord.Built[model_starlark_pb.Transition_UserDefinedView]{}), nil
}

// EncodeValue encodes the value to a Value message.
func (td *predeclaredTransitionDefinition[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetTransition(td.encodeBuilder().Build())), nil
}

// newUserDefinedTransitionReference creates a Transition.UserDefined
// message that refers to a user-defined transition by identifier.
func newUserDefinedTransitionReference(identifier pg_label.CanonicalStarlarkIdentifier) *model_starlark_pb.Transition_UserDefinedBuilder {
	return (&model_starlark_pb.Transition_UserDefinedBuilder{}).SetIdentifier(identifier.String())
}

// storedUserDefinedTransitionDefinition is the definition of a
// user-defined transition that has been reloaded from storage.
type storedUserDefinedTransitionDefinition[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	identifier *pg_label.CanonicalStarlarkIdentifier
	definition model_core.Message[model_starlark_pb.Transition_UserDefinedView, TReference]
}

func (*storedUserDefinedTransitionDefinition[TReference, TMetadata]) isUserDefinedTransition() bool {
	return true
}

func (td *storedUserDefinedTransitionDefinition[TReference, TMetadata]) AssignIdentifier(identifier pg_label.CanonicalStarlarkIdentifier) {
	// Only allow assigning an identifier if the message contains
	// the full definition of the transition.
	if td.identifier == nil && td.definition.Message.WhichKind() != model_starlark_pb.Transition_UserDefined_Identifier_case {
		td.identifier = &identifier
	}
}

func (td *storedUserDefinedTransitionDefinition[TReference, TMetadata]) encodeUserDefinedTransition(currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata] {
	if td.identifier != nil && (currentIdentifier == nil || *currentIdentifier != *td.identifier) {
		return model_core.NewSimplePatchedMessage[TMetadata](
			newUserDefinedTransitionReference(*td.identifier).Build(),
		)
	}
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		model_core.EmbedView(patcher, td.definition, model_core.NewExistingObjectMetadataCreator(td.definition.OutgoingReferences, options.ObjectCapturer)),
		patcher,
	)
}

func (td *storedUserDefinedTransitionDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.TransitionBuilder, TMetadata], error) {
	userDefined := td.encodeUserDefinedTransition(nil, options)
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.TransitionBuilder{}).SetUserDefined(userDefined.Message),
		userDefined.Patcher,
	), nil
}

func (td *storedUserDefinedTransitionDefinition[TReference, TMetadata]) EncodeUserDefinedTransition(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata], error) {
	return td.encodeUserDefinedTransition(nil, options), nil
}

// EncodeValue encodes the value to a Value message.
func (td *storedUserDefinedTransitionDefinition[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	userDefined := td.encodeUserDefinedTransition(currentIdentifier, options)
	return newEncodedValue(
		(&model_starlark_pb.ValueBuilder{}).SetTransition(
			(&model_starlark_pb.TransitionBuilder{}).SetUserDefined(userDefined.Message).Build(),
		),
		userDefined.Patcher,
	), nil
}

// DecodeTransitionDefinition decodes a transition definition that was
// previously written to storage.
func DecodeTransitionDefinition[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](transition model_core.Message[model_starlark_pb.TransitionView, TReference]) (TransitionDefinition[TReference, TMetadata], error) {
	switch transition.Message.WhichKind() {
	case model_starlark_pb.Transition_ExecGroup_case:
		return NewExecGroupTransitionDefinition[TReference, TMetadata](transition.Message.GetExecGroup()), nil
	case model_starlark_pb.Transition_None_case:
		return NewNoneTransitionDefinition[TReference, TMetadata](), nil
	case model_starlark_pb.Transition_Target_case:
		return NewTargetTransitionDefinition[TReference, TMetadata](), nil
	case model_starlark_pb.Transition_Unconfigured_case:
		return NewUnconfiguredTransitionDefinition[TReference, TMetadata](), nil
	case model_starlark_pb.Transition_UserDefined_case:
		return &storedUserDefinedTransitionDefinition[TReference, TMetadata]{
			definition: model_core.Nested(transition, transition.Message.GetUserDefined()),
		}, nil
	default:
		return nil, errors.New("unknown transition kind")
	}
}

type userDefinedTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	LateNamedValue

	implementation   eval.Function
	inputs           []string
	outputs          []string
	canonicalPackage pg_label.CanonicalPackage
}

// NewUserDefinedTransitionDefinition creates an object holding the
// properties of a new user defined transition, as normally done by
// exec_transition() or transition().
func NewUserDefinedTransitionDefinition[TReference any, TMetadata model_core.ReferenceMetadata](identifier *pg_label.CanonicalStarlarkIdentifier, implementation eval.Function, inputs, outputs []string, canonicalPackage pg_label.CanonicalPackage) TransitionDefinition[TReference, TMetadata] {
	return &userDefinedTransitionDefinition[TReference, TMetadata]{
		LateNamedValue: LateNamedValue{
			Identifier: identifier,
		},
		implementation:   implementation,
		inputs:           inputs,
		outputs:          outputs,
		canonicalPackage: canonicalPackage,
	}
}

func (td *userDefinedTransitionDefinition[TReference, TMetadata]) encodeUserDefinedTransition(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Transition_UserDefinedBuilder, TMetadata], error) {
	if td.Identifier != nil && (currentIdentifier == nil || *currentIdentifier != *td.Identifier) {
		// Not the canonical identifier under which this
		// transition is known. Emit a reference.
		return model_core.NewSimplePatchedMessage[TMetadata](newUserDefinedTransitionReference(*td.Identifier)), nil
	}

	implementation, err := EncodeFunction(thread, td.implementation, path, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Transition_UserDefinedBuilder, TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.Transition_UserDefinedBuilder{}).SetDefinition(
			(&model_starlark_pb.Transition_UserDefined_DefinitionBuilder{}).
				SetImplementation(implementation.Message).
				SetInputs(protorecord.BuildRepeatedString(td.inputs...)).
				SetOutputs(protorecord.BuildRepeatedString(td.outputs...)).
				SetCanonicalPackage(td.canonicalPackage.String()).Build(),
		),
		implementation.Patcher,
	), nil
}

func (td *userDefinedTransitionDefinition[TReference, TMetadata]) Encode(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.TransitionBuilder, TMetadata], error) {
	userDefined, err := td.encodeUserDefinedTransition(thread, path, nil, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.TransitionBuilder, TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(
		(&model_starlark_pb.TransitionBuilder{}).SetUserDefined(userDefined.Message.Build()),
		userDefined.Patcher,
	), nil
}

func (userDefinedTransitionDefinition[TReference, TMetadata]) isUserDefinedTransition() bool {
	return true
}

func (td *userDefinedTransitionDefinition[TReference, TMetadata]) EncodeUserDefinedTransition(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata], error) {
	userDefined, err := td.encodeUserDefinedTransition(thread, path, nil, options)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_starlark_pb.Transition_UserDefinedView], TMetadata]{}, err
	}
	return model_core.NewPatchedMessage(userDefined.Message.Build(), userDefined.Patcher), nil
}

// EncodeValue encodes the value to a Value message.
func (td *userDefinedTransitionDefinition[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	userDefined, err := td.encodeUserDefinedTransition(thread, path, currentIdentifier, options)
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}
	return newEncodedValue(
		(&model_starlark_pb.ValueBuilder{}).SetTransition(
			(&model_starlark_pb.TransitionBuilder{}).SetUserDefined(userDefined.Message.Build()).Build(),
		),
		userDefined.Patcher,
	), nil
}

type transitionDefinitionUnpackerInto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct{}

// NewTransitionDefinitionUnpackerInto is capable of unpacking arguments
// to a Starlark function that are expected to refer to a configuration
// transition. These may either be user defined transitions, or strings
// referring to predefined transitions (i.e., "exec" or "target").
func NewTransitionDefinitionUnpackerInto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata]() unpack.UnpackerInto[TransitionDefinition[TReference, TMetadata]] {
	return transitionDefinitionUnpackerInto[TReference, TMetadata]{}
}

func (transitionDefinitionUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst *TransitionDefinition[TReference, TMetadata]) error {
	switch typedV := v.(type) {
	case eval.String:
		switch typedV {
		case "exec":
			*dst = NewExecGroupTransitionDefinition[TReference, TMetadata]("")
		case "target":
			*dst = NewTargetTransitionDefinition[TReference, TMetadata]()
		default:
			return fmt.Errorf("got %#v, want \"exec\" or \"target\"", typedV)
		}
		return nil
	case *Transition[TReference, TMetadata]:
		*dst = typedV.TransitionDefinition
		return nil
	default:
		return fmt.Errorf("got %s, want transition or str", v.Type())
	}
}

func (ui transitionDefinitionUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var td TransitionDefinition[TReference, TMetadata]
	if err := ui.UnpackInto(thread, v, &td); err != nil {
		return nil, err
	}
	return NewTransition[TReference, TMetadata](td), nil
}

func (transitionDefinitionUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return 0
}
