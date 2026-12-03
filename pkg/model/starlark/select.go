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
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/starlark/unpack"
	"bonanza.build/pkg/storage/object"
)

// SelectGroup contains all of the conditions provided to a single call
// to select(). Each Starlark select() object contains one or more
// groups. Multiple groups occur if select() objects are combined using
// the + or | operator.
type SelectGroup struct {
	conditions   map[pg_label.ResolvedLabel]eval.Value
	defaultValue eval.Value
	noMatchError string
}

// NewSelectGroup creates a single group of conditions of a Starlark
// select() object. This function is called exactly once for each
// invocation to select().
func NewSelectGroup(conditions map[pg_label.ResolvedLabel]eval.Value, defaultValue eval.Value, noMatchError string) SelectGroup {
	return SelectGroup{
		conditions:   conditions,
		defaultValue: defaultValue,
		noMatchError: noMatchError,
	}
}

// Select is the type of the Starlark value that is returned by the
// select() function. These values can be used to make a value provided
// to a rule attribute configurable by letting the eventual value depend
// on whether conditions are satisfied.
//
// The select() function is not responsible for actually evaluating the
// conditions and selecting the eventual value. Instead, it merely
// records the conditions and their values.
//
// It is possible to combine multiple Starlark select() objects using
// the + or | operator. This also does not cause any conditions to be
// evaluated. Instead, it causes a new select() object to be returned,
// recording all of the conditions and the order in which they are
// supplied.
type Select[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	groups                []SelectGroup
	concatenationOperator syntax.Token
}

var (
	_ EncodableValue[object.LocalReference, model_core.ReferenceMetadata] = (*Select[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ HasLabels                                                           = (*Select[object.LocalReference, model_core.ReferenceMetadata])(nil)
	_ eval.HasBinary                                                      = (*Select[object.LocalReference, model_core.ReferenceMetadata])(nil)
)

// NewSelect returns a new Starlark select() object that contains the
// provided groups of conditions.
func NewSelect[TReference any, TMetadata model_core.ReferenceMetadata](groups []SelectGroup, concatenationOperator syntax.Token) *Select[TReference, TMetadata] {
	return &Select[TReference, TMetadata]{
		groups:                groups,
		concatenationOperator: concatenationOperator,
	}
}

// Repr writes the representation of a Starlark select() object.
func (Select[TReference, TMetadata]) Repr(_ *eval.Thread, p *eval.Printer) error {
	p.WriteString("<select>")
	return nil
}

// Type returns the type name of a Starlark select() object.
func (Select[TReference, TMetadata]) Type() string {
	return "select"
}

// Truth returns whether a Starlark select() object should be true or
// false when implicitly converted to a Boolean value. Starlark select()
// objects always evaluate to true.
func (Select[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return true, nil
}

func (s *Select[TReference, TMetadata]) validateConcatenationOperator(op syntax.Token) error {
	if s.concatenationOperator != 0 && op != s.concatenationOperator {
		return fmt.Errorf("cannot perform select %s select %s select", s.concatenationOperator, op)
	}
	return nil
}

// Binary implements concatenation of two Starlark select() objects, or
// concatenation of a Starlark select() object with another value. In
// case of the latter, the value is converted to a select() group having
// only a default condition.
func (s *Select[TReference, TMetadata]) Binary(thread *eval.Thread, op syntax.Token, y eval.Value, side eval.Side) (eval.Value, error) {
	if op != syntax.PLUS && op != syntax.PIPE {
		return nil, errors.New("select only supports operators + and |")
	}
	if err := s.validateConcatenationOperator(op); err != nil {
		return nil, err
	}
	var newGroups []SelectGroup
	switch other := y.(type) {
	case *Select[TReference, TMetadata]:
		if err := other.validateConcatenationOperator(op); err != nil {
			return nil, err
		}
		if side == eval.Left {
			newGroups = append(append([]SelectGroup(nil), s.groups...), other.groups...)
		} else {
			newGroups = append(append([]SelectGroup(nil), other.groups...), s.groups...)
		}
	default:
		newGroup := NewSelectGroup(nil, y, "")
		if side == eval.Left {
			newGroups = append(append([]SelectGroup(nil), s.groups...), newGroup)
		} else {
			newGroups = append([]SelectGroup{newGroup}, s.groups...)
		}
	}
	return &Select[TReference, TMetadata]{
		groups:                newGroups,
		concatenationOperator: op,
	}, nil
}

// EncodeGroups encodes the groups contained within the Starlark
// select() object to a list of Protobuf messages.
//
// This method differs from EncodeValue() in that it only returns the
// groups. This is sufficient for cases where the value is known to be a
// select() object, such as during the computation of targets in a
// package.
func (s *Select[TReference, TMetadata]) EncodeGroups(thread *eval.Thread, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[[]*model_starlark_pb.Select_GroupBuilder, TMetadata], error) {
	groups := make([]*model_starlark_pb.Select_GroupBuilder, 0, len(s.groups))
	patcher := model_core.NewReferenceMessagePatcher[TMetadata]()

	for _, group := range s.groups {
		encodedGroup := &model_starlark_pb.Select_GroupBuilder{}
		conditions := make([]protorecord.Built[model_starlark_pb.Select_ConditionView], 0, len(group.conditions))
		for _, condition := range slices.SortedFunc(
			maps.Keys(group.conditions),
			func(a, b pg_label.ResolvedLabel) int { return strings.Compare(a.String(), b.String()) },
		) {
			value, err := EncodeValue[TReference, TMetadata](thread, group.conditions[condition], path, nil, options)
			if err != nil {
				patcher.Discard()
				return model_core.PatchedMessage[[]*model_starlark_pb.Select_GroupBuilder, TMetadata]{}, err
			}
			conditions = append(
				conditions,
				(&model_starlark_pb.Select_ConditionBuilder{}).
					SetConditionIdentifier(condition.String()).
					SetValue(value.Merge(patcher)).Build(),
			)
		}
		encodedGroup.SetConditions(protorecord.BuildRepeatedMessage(conditions...))

		if group.defaultValue != nil {
			value, err := EncodeValue[TReference, TMetadata](thread, group.defaultValue, path, nil, options)
			if err != nil {
				patcher.Discard()
				return model_core.PatchedMessage[[]*model_starlark_pb.Select_GroupBuilder, TMetadata]{}, err
			}
			encodedGroup.SetNoMatchValue(value.Merge(patcher))
		} else if group.noMatchError != "" {
			encodedGroup.SetNoMatchError(group.noMatchError)
		}

		groups = append(groups, encodedGroup)
	}

	return model_core.NewPatchedMessage(groups, patcher), nil
}

// EncodeValue encodes a Starlark select() object to a Starlark value
// Protobuf message. This allows the object to be written to storage and
// subsequently reloaded.
func (s *Select[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	groups, err := s.EncodeGroups(thread, path, options)
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}

	concatenationOperator := model_starlark_pb.Select_NONE
	switch s.concatenationOperator {
	case syntax.PIPE:
		concatenationOperator = model_starlark_pb.Select_PIPE
	case syntax.PLUS:
		concatenationOperator = model_starlark_pb.Select_PLUS
	}

	encodedSelect := (&model_starlark_pb.SelectBuilder{}).SetConcatenationOperator(concatenationOperator)
	encodedSelect.SetGroups(protorecord.BuildAll(groups.Message))
	return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetSelect(encodedSelect.Build()), groups.Patcher), nil
}

// VisitLabels visits all labels contained within the Starlark select()
// object. This includes identifiers of conditions and labels contained
// within condition values.
func (s *Select[TReference, TMetadata]) VisitLabels(thread *eval.Thread, path []eval.Value, visitor LabelVisitor) error {
	for _, sg := range s.groups {
		for conditionIdentifier, conditionValue := range sg.conditions {
			if err := visitor(conditionIdentifier); err != nil {
				return err
			}
			if err := VisitLabels(thread, conditionValue, path, visitor); err != nil {
				return err
			}
		}
		if sg.defaultValue != nil {
			if err := VisitLabels(thread, sg.defaultValue, path, visitor); err != nil {
				return err
			}
		}
	}
	return nil
}

type selectUnpackerInto[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	valueUnpackerInto unpack.Canonicalizer
}

// NewSelectUnpackerInto returns an unpacker for Starlark function
// arguments that is capable of unpacking Starlark select() objects.
//
// If the provided value is not a select() object, it is converted to a
// select() object that only has a single group, having a default
// condition corresponding to the provided value.
func NewSelectUnpackerInto[TReference any, TMetadata model_core.ReferenceMetadata](valueUnpackerInto unpack.Canonicalizer) unpack.UnpackerInto[*Select[TReference, TMetadata]] {
	return &selectUnpackerInto[TReference, TMetadata]{
		valueUnpackerInto: valueUnpackerInto,
	}
}

func (ui *selectUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst **Select[TReference, TMetadata]) error {
	switch typedV := v.(type) {
	case *Select[TReference, TMetadata]:
		if actual := typedV.concatenationOperator; actual != 0 {
			if expected := ui.valueUnpackerInto.GetConcatenationOperator(); actual != expected {
				if expected == 0 {
					return errors.New("values of this attribute type cannot be concatenated")
				}
				return fmt.Errorf("values of this attribute type need to be concatenated with %s, not %s", expected, actual)
			}
		}

		canonicalizedGroups := make([]SelectGroup, 0, len(typedV.groups))
		for _, group := range typedV.groups {
			canonicalizedConditions := make(map[pg_label.ResolvedLabel]eval.Value, len(group.conditions))
			for condition, value := range group.conditions {
				canonicalValue, err := ui.valueUnpackerInto.Canonicalize(thread, value)
				if err != nil {
					return fmt.Errorf("canonicalizing condition %#v: %w", condition.String(), err)
				}
				canonicalizedConditions[condition] = canonicalValue
			}

			var defaultValue eval.Value
			if group.defaultValue != nil {
				var err error
				defaultValue, err = ui.valueUnpackerInto.Canonicalize(thread, group.defaultValue)
				if err != nil {
					return fmt.Errorf("canonicalizing default value: %w", err)
				}
			}

			canonicalizedGroups = append(canonicalizedGroups, NewSelectGroup(canonicalizedConditions, defaultValue, group.noMatchError))
		}
		*dst = &Select[TReference, TMetadata]{
			groups:                canonicalizedGroups,
			concatenationOperator: typedV.concatenationOperator,
		}
	default:
		canonicalValue, err := ui.valueUnpackerInto.Canonicalize(thread, v)
		if err != nil {
			return err
		}
		*dst = &Select[TReference, TMetadata]{
			groups: []SelectGroup{NewSelectGroup(nil, canonicalValue, "")},
		}
	}
	return nil
}

func (ui *selectUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var s *Select[TReference, TMetadata]
	if err := ui.UnpackInto(thread, v, &s); err != nil {
		return nil, err
	}
	return s, nil
}

func (selectUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return 0
}

type nonConfigurableSelectUnpackerInto[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	valueUnpackerInto unpack.Canonicalizer
}

// NewNonConfigurableSelectUnpackerInto returns an unpacker for values
// of attributes that are not configurable. Unlike the unpacker returned
// by NewSelectUnpackerInto(), it does not accept select() objects. The
// provided value is converted to a select() object that only has a
// single group, having a default condition corresponding to the
// provided value.
func NewNonConfigurableSelectUnpackerInto[TReference any, TMetadata model_core.ReferenceMetadata](valueUnpackerInto unpack.Canonicalizer) unpack.UnpackerInto[*Select[TReference, TMetadata]] {
	return &nonConfigurableSelectUnpackerInto[TReference, TMetadata]{
		valueUnpackerInto: valueUnpackerInto,
	}
}

func (ui *nonConfigurableSelectUnpackerInto[TReference, TMetadata]) UnpackInto(thread *eval.Thread, v eval.Value, dst **Select[TReference, TMetadata]) error {
	if _, ok := v.(*Select[TReference, TMetadata]); ok {
		return errors.New("attribute is not configurable, meaning select() cannot be used")
	}
	canonicalValue, err := ui.valueUnpackerInto.Canonicalize(thread, v)
	if err != nil {
		return err
	}
	*dst = &Select[TReference, TMetadata]{
		groups: []SelectGroup{NewSelectGroup(nil, canonicalValue, "")},
	}
	return nil
}

func (ui *nonConfigurableSelectUnpackerInto[TReference, TMetadata]) Canonicalize(thread *eval.Thread, v eval.Value) (eval.Value, error) {
	var s *Select[TReference, TMetadata]
	if err := ui.UnpackInto(thread, v, &s); err != nil {
		return nil, err
	}
	return s, nil
}

func (nonConfigurableSelectUnpackerInto[TReference, TMetadata]) GetConcatenationOperator() syntax.Token {
	return 0
}

// DecodeSelectGroups decodes groups of select() expressions that were
// previously written to storage, and returns them in the form of a
// Starlark select() object. The concatenation operator only needs to
// be provided if multiple groups are present.
func DecodeSelectGroups[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](
	thread *eval.Thread,
	groups model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.Select_GroupView], TReference],
	concatenationOperator syntax.Token,
) (eval.Value, error) {
	encodedConcatenationOperator := model_starlark_pb.Select_NONE
	if groups.Message.Len() > 1 {
		switch concatenationOperator {
		case syntax.PIPE:
			encodedConcatenationOperator = model_starlark_pb.Select_PIPE
		case syntax.PLUS:
			encodedConcatenationOperator = model_starlark_pb.Select_PLUS
		default:
			return nil, errors.New("value consists of multiple parts, even though the attribute type cannot be concatenated")
		}
	}
	return decodeSelectGroups[TReference, TMetadata](thread, groups, encodedConcatenationOperator)
}

func decodeSelect[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, encodedValue model_core.Message[model_starlark_pb.ValueView, TReference], encodedSelect model_starlark_pb.SelectView) (*Select[TReference, TMetadata], error) {
	return decodeSelectGroups[TReference, TMetadata](thread, model_core.Nested(encodedValue, encodedSelect.GetGroups()), encodedSelect.GetConcatenationOperator())
}

func decodeSelectGroups[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, encodedValue model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.Select_GroupView], TReference], encodedConcatenationOperator model_starlark_pb.Select_ConcatenationOperator) (*Select[TReference, TMetadata], error) {
	encodedGroups := encodedValue.Message
	if encodedGroups.Len() < 1 {
		return nil, errors.New("select does not contain any groups")
	}
	groups := make([]SelectGroup, 0, encodedGroups.Len())
	for groupIndex, group := range encodedGroups.All() {
		encodedConditions := group.GetConditions()
		conditions := make(map[pg_label.ResolvedLabel]eval.Value, encodedConditions.Len())
		for condition := range encodedConditions.Values() {
			conditionIdentifierStr := condition.GetConditionIdentifier()
			conditionIdentifier, err := pg_label.NewResolvedLabel(conditionIdentifierStr)
			if err != nil {
				return nil, fmt.Errorf("invalid condition identifier %#v in group %d: %w", conditionIdentifierStr, groupIndex, err)
			}
			conditionValue, err := DecodeValue[TReference, TMetadata](thread, model_core.Nested(encodedValue, condition.GetValue()), nil)
			if err != nil {
				return nil, fmt.Errorf("condition with identifier %#v in group %d: %w", conditionIdentifierStr, groupIndex, err)
			}
			conditions[conditionIdentifier] = conditionValue
		}
		var defaultValue eval.Value
		noMatchError := ""
		switch group.WhichNoMatch() {
		case model_starlark_pb.Select_Group_NoMatchValue_case:
			var err error
			defaultValue, err = DecodeValue[TReference, TMetadata](thread, model_core.Nested(encodedValue, group.GetNoMatchValue()), nil)
			if err != nil {
				return nil, fmt.Errorf("no match value of group %d: %w", groupIndex, err)
			}
		case model_starlark_pb.Select_Group_NoMatchError_case:
			noMatchError = group.GetNoMatchError()
		case model_starlark_pb.Select_Group_NoMatch_not_set_case:
		default:
			return nil, fmt.Errorf("invalid no match value for group %d", groupIndex)
		}
		groups = append(groups, NewSelectGroup(conditions, defaultValue, noMatchError))
	}
	var concatenationOperator syntax.Token
	if encodedGroups.Len() > 1 {
		switch encodedConcatenationOperator {
		case model_starlark_pb.Select_PIPE:
			concatenationOperator = syntax.PIPE
		case model_starlark_pb.Select_PLUS:
			concatenationOperator = syntax.PLUS
		default:
			return nil, errors.New("invalid concatenation operator")
		}
	}
	return NewSelect[TReference, TMetadata](groups, concatenationOperator), nil
}
