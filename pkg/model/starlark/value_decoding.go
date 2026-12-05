package starlark

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"strings"

	"bonanza.build/pkg/encoding/protorecord"
	pg_label "bonanza.build/pkg/label"
	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_core_btree_pb "bonanza.build/pkg/proto/model/core/btree"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/starlark/syntax"
	"bonanza.build/pkg/storage/object"
)

// ValueReaders contains all of the object readers that are needed to
// decode any type of Starlark value object.
type ValueReaders[TReference any] struct {
	// CompiledProgram is used to read spill objects of compiled
	// programs, which contain the globals and functions of a
	// program if they are too large to be stored inline.
	CompiledProgram          model_parser.MessageObjectReader[TReference, model_starlark_pb.CompiledProgramView]
	CompiledProgramFunctions model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.CompiledProgram_FunctionNodeView]]
	PackageGroupPackage      model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.PackageGroup_PackageNodeView]]
	PackageGroupSubpackages  model_parser.MessageObjectReader[TReference, model_starlark_pb.PackageGroup_SubpackagesView]

	// Readers of lists and dicts that return views. These are used
	// by values that are backed by storage, so that lists and
	// dicts can be accessed without unmarshaling them.
	ListView model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.ValueListView]]
	DictView model_parser.MessageObjectReader[TReference, list_pb.ListView[model_starlark_pb.Dict_EntryNodeView]]

	// FileReader is used to read the contents of strings that are
	// too large to be stored inline.
	FileReader MaybeInlineFileContentsReader[TReference]
}

// ValueDecodingOptionsKey is the key under which an instance of
// ValueDecodingOptions is stored in the thread local variables of a
// Starlark thread.
//
// Decoding is lazy: lists, dicts, sets, structs and depsets that are
// backed by storage only decode their contents when they are accessed.
// All values that are used within a single thread are assumed to be
// decoded using the same options, which is why they are obtained from
// the thread, as opposed to being stored in every value.
const ValueDecodingOptionsKey = "value_decoding_options"

// ValueDecodingOptions contains parameters that need to be available
// when decoding Starlark values.
type ValueDecodingOptions[TReference any] struct {
	Readers *ValueReaders[TReference]

	// LabelCreator is called to convert labels to Starlark
	// values. This can be used to decode labels contained in
	// attribute values to Target objects.
	LabelCreator func(pg_label.ResolvedLabel) (eval.Value, error)

	// Builtins that values of kind Value.builtin may refer to.
	BzlFileBuiltins map[string]eval.Value

	// PredeclaredResolver is called to obtain the value of a name
	// that is predeclared by .bzl files, when called from within a
	// function that is backed by storage. If not set, names are
	// looked up in BzlFileBuiltins.
	PredeclaredResolver func(thread *eval.Thread, name string) (eval.Value, error)
}

// getValueDecodingOptions returns the ValueDecodingOptions that are
// stored in the thread local variables of a Starlark thread.
func getValueDecodingOptions[TReference any](thread *eval.Thread) (*ValueDecodingOptions[TReference], error) {
	options, ok := thread.Local(ValueDecodingOptionsKey).(*ValueDecodingOptions[TReference])
	if !ok {
		return nil, errors.New("values backed by storage cannot be decoded from within this context")
	}
	return options, nil
}

// DecodeValue converts a Protobuf message of a Starlark value to a
// value of pkg/starlark/eval. The thread must have ValueDecodingOptions
// stored under ValueDecodingOptionsKey. Values that are decoded this way are
// immutable. Lists, dicts and sets are not read from storage until
// their contents are accessed, and are encoded by returning the
// original message.
//
// currentIdentifier is set if the value is assigned to a global, which
// is needed to decode values that track their own name, such as rules
// and providers.
func DecodeValue[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, value model_core.Message[model_starlark_pb.ValueView, TReference], currentIdentifier *pg_label.CanonicalStarlarkIdentifier) (eval.Value, error) {
	switch value.Message.WhichKind() {
	case model_starlark_pb.Value_None_case:
		return eval.None, nil
	case model_starlark_pb.Value_Bool_case:
		return eval.Bool(value.Message.GetBool()), nil
	case model_starlark_pb.Value_Int_case:
		return eval.MakeBigInt(DecodeInt(value.Message.GetInt())), nil
	case model_starlark_pb.Value_Str_case:
		return decodeString[TReference, TMetadata](value, value.Message.GetStr())
	case model_starlark_pb.Value_Bytes_case:
		return nil, errors.New("values of type bytes are not supported")
	case model_starlark_pb.Value_List_case:
		return &storedList[TReference, TMetadata]{
			storedSequence: storedSequence[TReference, TMetadata]{
				value:    value,
				elements: model_core.Nested(value, value.Message.GetList().GetElements()),
				length:   -1,
			},
		}, nil
	case model_starlark_pb.Value_Set_case:
		return &storedSet[TReference, TMetadata]{
			storedSequence: storedSequence[TReference, TMetadata]{
				value:    value,
				elements: model_core.Nested(value, value.Message.GetSet().GetElements()),
				length:   -1,
			},
		}, nil
	case model_starlark_pb.Value_Dict_case:
		return &storedDict[TReference, TMetadata]{
			value: value,
			dict:  model_core.Nested(value, value.Message.GetDict()),
		}, nil
	case model_starlark_pb.Value_Tuple_case:
		return &storedTuple[TReference, TMetadata]{
			storedSequence: storedSequence[TReference, TMetadata]{
				value:    value,
				elements: model_core.Nested(value, value.Message.GetTuple().GetElements()),
				length:   -1,
			},
		}, nil
	case model_starlark_pb.Value_Builtin_case:
		options, err := getValueDecodingOptions[TReference](thread)
		if err != nil {
			return nil, err
		}
		// Builtins may either be provided by Bonanza, or be part
		// of the core language (e.g., len() or json.encode()).
		parts := strings.Split(value.Message.GetBuiltin(), ".")
		builtin, ok := options.BzlFileBuiltins[parts[0]]
		if !ok {
			builtin, ok = eval.Universe()[parts[0]]
			if !ok {
				return nil, fmt.Errorf("builtin %#v does not exist", parts[0])
			}
		}
		for i := 1; i < len(parts); i++ {
			hasAttrs, ok := builtin.(eval.HasAttrs)
			if !ok {
				return nil, fmt.Errorf("builtin %#v does have attributes", strings.Join(parts[:i], "."))
			}
			builtin, err = hasAttrs.Attr(thread, parts[i])
			if err != nil {
				return nil, fmt.Errorf("builtin %#v does not exist", strings.Join(parts[:i+1], "."))
			}
		}
		return builtin, nil
	case model_starlark_pb.Value_Depset_case:
		return decodeDepset[TReference, TMetadata](model_core.Nested(value, value.Message.GetDepset())), nil
	case model_starlark_pb.Value_ExecGroup_case:
		return decodeExecGroup[TReference, TMetadata](value.Message.GetExecGroup())
	case model_starlark_pb.Value_File_case:
		return NewFile[TReference, TMetadata](model_core.Nested(value, value.Message.GetFile())), nil
	case model_starlark_pb.Value_Label_case:
		label := value.Message.GetLabel()
		resolvedLabel, err := pg_label.NewResolvedLabel(label)
		if err != nil {
			return nil, fmt.Errorf("invalid label %#v: %w", label, err)
		}
		options, err := getValueDecodingOptions[TReference](thread)
		if err != nil {
			return nil, err
		}
		if options.LabelCreator == nil {
			return NewLabel[TReference, TMetadata](resolvedLabel), nil
		}
		return options.LabelCreator(resolvedLabel)
	case model_starlark_pb.Value_Select_case:
		return decodeSelect[TReference, TMetadata](thread, value, value.Message.GetSelect())
	case model_starlark_pb.Value_Struct_case:
		return DecodeStruct[TReference, TMetadata](thread, model_core.Nested(value, value.Message.GetStruct()))
	case model_starlark_pb.Value_TargetReference_case:
		return decodeTargetReference[TReference, TMetadata](model_core.Nested(value, value.Message.GetTargetReference()))
	case model_starlark_pb.Value_ToolchainType_case:
		return decodeToolchainType[TReference, TMetadata](value.Message.GetToolchainType())
	case model_starlark_pb.Value_GlobalReference_case:
		globalReference := value.Message.GetGlobalReference()
		identifier, err := pg_label.NewCanonicalStarlarkIdentifier(globalReference)
		if err != nil {
			return nil, fmt.Errorf("invalid global reference %#v: %w", globalReference, err)
		}
		return ResolveGlobal[TReference, TMetadata](thread, identifier)
	case model_starlark_pb.Value_Aspect_case:
		aspect := value.Message.GetAspect()
		switch aspect.WhichKind() {
		case model_starlark_pb.Aspect_Reference_case:
			identifier, err := pg_label.NewCanonicalStarlarkIdentifier(aspect.GetReference())
			if err != nil {
				return nil, err
			}
			return NewAspect[TReference, TMetadata](&identifier, nil), nil
		case model_starlark_pb.Aspect_Definition_case:
			if currentIdentifier == nil {
				return nil, errors.New("encoded aspect does not have a name")
			}
			return NewAspect(currentIdentifier, NewProtoAspectDefinition[TReference, TMetadata]()), nil
		default:
			return nil, errors.New("encoded aspect does not have a reference or definition")
		}
	case model_starlark_pb.Value_Attr_case:
		attr := model_core.Nested(value, value.Message.GetAttr())
		attrType, err := DecodeAttrType[TReference, TMetadata](attr)
		if err != nil {
			return nil, err
		}

		var defaultValue eval.Value
		if d := attr.Message.GetDefault(); d.IsSet() {
			// TODO: Should we also canonicalize?
			defaultValue, err = DecodeValue[TReference, TMetadata](thread, model_core.Nested(attr, d), nil)
			if err != nil {
				return nil, err
			}
		}
		return NewAttr[TReference, TMetadata](attrType, defaultValue, attr.Message.GetConfigurable()), nil
	case model_starlark_pb.Value_ModuleExtension_case:
		return NewModuleExtension(NewProtoModuleExtensionDefinition[TReference, TMetadata](
			model_core.Nested(value, value.Message.GetModuleExtension()),
		)), nil
	case model_starlark_pb.Value_TagClass_case:
		return NewTagClass(NewProtoTagClassDefinition[TReference, TMetadata](
			model_core.Nested(value, value.Message.GetTagClass()),
		)), nil
	case model_starlark_pb.Value_Macro_case:
		macro := value.Message.GetMacro()
		switch macro.WhichKind() {
		case model_starlark_pb.Macro_Reference_case:
			identifier, err := pg_label.NewCanonicalStarlarkIdentifier(macro.GetReference())
			if err != nil {
				return nil, err
			}
			return NewMacro(&identifier, NewReloadingMacroDefinition[TReference, TMetadata](identifier)), nil
		case model_starlark_pb.Macro_Definition_case:
			if currentIdentifier == nil {
				return nil, errors.New("encoded macro does not have a name")
			}
			return NewMacro(currentIdentifier, NewProtoMacroDefinition[TReference, TMetadata](
				model_core.Nested(value, macro.GetDefinition()),
			)), nil
		default:
			return nil, errors.New("encoded macro does not have a reference or definition")
		}
	case model_starlark_pb.Value_Provider_case:
		return DecodeProvider[TReference, TMetadata](model_core.Nested(value, value.Message.GetProvider()))
	case model_starlark_pb.Value_RepositoryRule_case:
		repositoryRule := value.Message.GetRepositoryRule()
		switch repositoryRule.WhichKind() {
		case model_starlark_pb.RepositoryRule_Reference_case:
			identifier, err := pg_label.NewCanonicalStarlarkIdentifier(repositoryRule.GetReference())
			if err != nil {
				return nil, err
			}
			return NewRepositoryRule(&identifier, NewReloadingRepositoryRuleDefinition[TReference, TMetadata](identifier)), nil
		case model_starlark_pb.RepositoryRule_Definition_case:
			if currentIdentifier == nil {
				return nil, errors.New("encoded repository_rule does not have a name")
			}
			return NewRepositoryRule(currentIdentifier, NewProtoRepositoryRuleDefinition[TReference, TMetadata](
				model_core.Nested(value, repositoryRule.GetDefinition()),
			)), nil
		default:
			return nil, errors.New("encoded repository_rule does not have a reference or definition")
		}
	case model_starlark_pb.Value_Subrule_case:
		subrule := value.Message.GetSubrule()
		switch subrule.WhichKind() {
		case model_starlark_pb.Subrule_Reference_case:
			identifier, err := pg_label.NewCanonicalStarlarkIdentifier(subrule.GetReference())
			if err != nil {
				return nil, err
			}
			return NewSubrule[TReference, TMetadata](&identifier, nil), nil
		case model_starlark_pb.Subrule_Definition_case:
			if currentIdentifier == nil {
				return nil, errors.New("encoded subrule does not have a name")
			}
			return NewSubrule(currentIdentifier, NewProtoSubruleDefinition[TReference, TMetadata]()), nil
		default:
			return nil, errors.New("encoded subrule does not have a reference or definition")
		}
	case model_starlark_pb.Value_Transition_case:
		definition, err := DecodeTransitionDefinition[TReference, TMetadata](model_core.Nested(value, value.Message.GetTransition()))
		if err != nil {
			return nil, err
		}
		t := NewTransition(definition)
		if currentIdentifier != nil {
			t.AssignIdentifier(*currentIdentifier)
		}
		return t, nil
	case model_starlark_pb.Value_Rule_case:
		rule := value.Message.GetRule()
		switch rule.WhichKind() {
		case model_starlark_pb.Rule_Reference_case:
			identifier, err := pg_label.NewCanonicalStarlarkIdentifier(rule.GetReference())
			if err != nil {
				return nil, err
			}
			return NewRule(&identifier, NewReloadingRuleDefinition[TReference, TMetadata](identifier)), nil
		case model_starlark_pb.Rule_Definition_case:
			if currentIdentifier == nil {
				return nil, errors.New("encoded rule does not have a name")
			}
			return NewRule(currentIdentifier, NewProtoRuleDefinition[TReference, TMetadata](
				model_core.Nested(value, rule.GetDefinition()),
			)), nil
		default:
			return nil, errors.New("encoded rule does not have a reference or definition")
		}
	case model_starlark_pb.Value_Function_case:
		return DecodeFunction[TReference, TMetadata](model_core.Nested(value, value.Message.GetFunction())), nil
	case model_starlark_pb.Value_Kind_not_set_case:
		return nil, errors.New("value has no kind")
	default:
		return nil, errors.New("unknown value kind")
	}
}

// encodeStoredValue re-encodes a value that is backed by storage, by
// copying the original message as is.
func encodeStoredValue[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](value model_core.Message[model_starlark_pb.ValueView, TReference], options *ValueEncodingOptions[TReference, TMetadata]) EncodedValue[TMetadata] {
	patcher := model_core.NewReferencePatcher[TMetadata]()
	return model_core.NewPatchedMessage(
		model_core.EmbedView(patcher, value, model_core.NewExistingObjectMetadataCreator(value.OutgoingReferences, options.ObjectCapturer)),
		patcher,
	)
}

// storedSequence contains the state shared by lists and sets that are
// backed by storage. Both are stored as a B-tree of list elements whose
// parents contain the number of elements contained within, meaning
// that the length can be computed by only looking at the root.
type storedSequence[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	value    model_core.Message[model_starlark_pb.ValueView, TReference]
	elements model_core.Message[protorecord.RepeatedMessage[model_starlark_pb.ValueListView], TReference]

	// Length of the sequence, or -1 if not computed yet.
	length int
}

func (s *storedSequence[TReference, TMetadata]) Truth(t *eval.Thread) (bool, error) {
	n, err := s.Len(t)
	return n > 0, err
}

func (s *storedSequence[TReference, TMetadata]) Len(*eval.Thread) (int, error) {
	if s.length < 0 {
		count := uint64(0)
		for element := range s.elements.Message.Values() {
			switch element.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				count++
			case model_core_btree_pb.Node_Parent_case:
				count = addListElementCounts(count, element.GetParent().GetSummary().GetCount())
			default:
				return 0, errors.New("invalid list element level")
			}
		}
		if count > math.MaxInt32 {
			return 0, errors.New("sequence contains too many elements")
		}
		s.length = int(count)
	}
	return s.length, nil
}

func (s *storedSequence[TReference, TMetadata]) Iterate(t *eval.Thread, errOut *error) iter.Seq[eval.Value] {
	return func(yield func(eval.Value) bool) {
		options, err := getValueDecodingOptions[TReference](t)
		if err != nil {
			*errOut = err
			return
		}
		var errIter error
		for element := range AllListLeafElements(t.Context(), options.Readers.ListView, s.elements, &errIter) {
			decodedElement, err := DecodeValue[TReference, TMetadata](t, element, nil)
			if err != nil {
				*errOut = err
				return
			}
			if !yield(decodedElement) {
				return
			}
		}
		if errIter != nil {
			*errOut = errIter
		}
	}
}

// EncodeValue returns the original message of the list or set, so
// that it doesn't need to be stored once more.
func (s *storedSequence[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	return encodeStoredValue(s.value, options), nil
}

// storedList is an immutable list that is backed by storage.
type storedList[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	eval.ListMarker
	storedSequence[TReference, TMetadata]
}

var _ eval.List = (*storedList[object.LocalReference, model_core.NoopReferenceMetadata])(nil)

func (*storedList[TReference, TMetadata]) Type() string { return "list" }

func (l *storedList[TReference, TMetadata]) Repr(t *eval.Thread, p *eval.Printer) error {
	p.WriteString("[")
	first := true
	var errIter error
	for element := range l.Iterate(t, &errIter) {
		if !first {
			p.WriteString(", ")
		}
		first = false
		if err := element.Repr(t, p); err != nil {
			return err
		}
	}
	if errIter != nil {
		return errIter
	}
	p.WriteString("]")
	return nil
}

// index returns the element at a given index. It descends into the
// B-tree using the element counts stored in parents, meaning that only
// the objects on the path to the element are read. It is not provided
// as a method named Index(), as that would make sets indexable.
func (s *storedSequence[TReference, TMetadata]) index(t *eval.Thread, i int) (eval.Value, error) {
	options, err := getValueDecodingOptions[TReference](t)
	if err != nil {
		return nil, err
	}
	remaining := uint64(i)
	elements := s.elements
descend:
	for {
		for element := range elements.Message.Values() {
			switch element.WhichLevel() {
			case model_core_btree_pb.Node_Leaf_case:
				if remaining == 0 {
					return DecodeValue[TReference, TMetadata](t, model_core.Nested(elements, element.GetLeaf()), nil)
				}
				remaining--
			case model_core_btree_pb.Node_Parent_case:
				parent := element.GetParent()
				if count := parent.GetSummary().GetCount(); remaining < count {
					elements, err = model_parser.DereferenceList(
						t.Context(),
						options.Readers.ListView,
						model_core.Nested(elements, parent.GetReference()),
						/* requireNonEmpty = */ true,
					)
					if err != nil {
						return nil, err
					}
					continue descend
				} else {
					remaining -= count
				}
			default:
				return nil, errors.New("invalid list element level")
			}
		}
		return nil, errors.New("list element counts stored in parents are inconsistent with the actual number of elements")
	}
}

// Index returns the element at a given index.
func (l *storedList[TReference, TMetadata]) Index(t *eval.Thread, i int) (eval.Value, error) {
	return l.index(t, i)
}

func (l *storedList[TReference, TMetadata]) Slice(t *eval.Thread, start, end, step int) (eval.Value, error) {
	elements, err := eval.Elements(t, l)
	if err != nil {
		return nil, err
	}
	return eval.NewImmutableList(elements).Slice(t, start, end, step)
}

func (l *storedList[TReference, TMetadata]) CompareSameType(t *eval.Thread, op syntax.Token, y eval.Value, depth int) (bool, error) {
	elements, err := eval.Elements(t, l)
	if err != nil {
		return false, err
	}
	return eval.NewImmutableList(elements).(eval.Comparable).CompareSameType(t, op, y, depth)
}

func (*storedList[TReference, TMetadata]) Append(*eval.Thread, eval.Value) error {
	return eval.NewFrozenError("list")
}

func (*storedList[TReference, TMetadata]) SetIndex(*eval.Thread, int, eval.Value) error {
	return eval.NewFrozenError("list")
}

func (*storedList[TReference, TMetadata]) Insert(*eval.Thread, int, eval.Value) error {
	return eval.NewFrozenError("list")
}

func (*storedList[TReference, TMetadata]) RemoveIndex(*eval.Thread, int) error {
	return eval.NewFrozenError("list")
}

func (*storedList[TReference, TMetadata]) Clear(*eval.Thread) error {
	return eval.NewFrozenError("list")
}

// storedTuple is a tuple that is backed by storage. Its elements are
// stored as a B-tree, as tuples may be as large as lists.
type storedTuple[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	eval.TupleMarker
	storedSequence[TReference, TMetadata]
}

var (
	_ eval.Tuple             = (*storedTuple[object.LocalReference, model_core.NoopReferenceMetadata])(nil)
	_ eval.PartiallyHashable = (*storedTuple[object.LocalReference, model_core.NoopReferenceMetadata])(nil)
)

func (*storedTuple[TReference, TMetadata]) Type() string { return "tuple" }

// Index returns the element at a given index.
func (tu *storedTuple[TReference, TMetadata]) Index(t *eval.Thread, i int) (eval.Value, error) {
	return tu.index(t, i)
}

// toMemory loads all elements of the tuple, and returns them as an
// in-memory tuple. Operations that need all elements, such as hashing
// and comparison, are delegated to it, so that their results are
// identical to those of equal tuples that reside in memory.
func (tu *storedTuple[TReference, TMetadata]) toMemory(t *eval.Thread) (eval.Tuple, error) {
	elements, err := eval.Elements(t, tu)
	if err != nil {
		return nil, err
	}
	return eval.NewTuple(elements), nil
}

func (tu *storedTuple[TReference, TMetadata]) Repr(t *eval.Thread, p *eval.Printer) error {
	m, err := tu.toMemory(t)
	if err != nil {
		return err
	}
	return m.Repr(t, p)
}

func (tu *storedTuple[TReference, TMetadata]) Slice(t *eval.Thread, start, end, step int) (eval.Value, error) {
	m, err := tu.toMemory(t)
	if err != nil {
		return nil, err
	}
	return m.Slice(t, start, end, step)
}

func (tu *storedTuple[TReference, TMetadata]) Hash(t *eval.Thread) (uint32, error) {
	m, err := tu.toMemory(t)
	if err != nil {
		return 0, err
	}
	return m.(eval.Hashable).Hash(t)
}

func (tu *storedTuple[TReference, TMetadata]) PartialHash(t *eval.Thread, depth int) (uint32, error) {
	m, err := tu.toMemory(t)
	if err != nil {
		return 0, err
	}
	return m.(eval.PartiallyHashable).PartialHash(t, depth)
}

func (tu *storedTuple[TReference, TMetadata]) CompareSameType(t *eval.Thread, op syntax.Token, y eval.Value, depth int) (bool, error) {
	m, err := tu.toMemory(t)
	if err != nil {
		return false, err
	}
	return m.(eval.Comparable).CompareSameType(t, op, y, depth)
}

// storedSet is an immutable set that is backed by storage. Its
// elements are stored in insertion order, meaning that membership
// tests require all elements to be loaded. This is done the first time
// it is needed.
type storedSet[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	eval.SetMarker
	storedSequence[TReference, TMetadata]

	// In-memory copy of the set, constructed on first use. It is
	// never exposed, so it is not mutated.
	index eval.Set
}

var _ eval.Set = (*storedSet[object.LocalReference, model_core.NoopReferenceMetadata])(nil)

func (*storedSet[TReference, TMetadata]) Type() string { return "set" }

func (s *storedSet[TReference, TMetadata]) getIndex(t *eval.Thread) (eval.Set, error) {
	if s.index == nil {
		index := eval.NewSet()
		var errIter error
		for element := range s.Iterate(t, &errIter) {
			if err := index.Add(t, element); err != nil {
				return nil, err
			}
		}
		if errIter != nil {
			return nil, errIter
		}
		s.index = index
	}
	return s.index, nil
}

func (s *storedSet[TReference, TMetadata]) Repr(t *eval.Thread, p *eval.Printer) error {
	if s.elements.Message.IsEmpty() {
		p.WriteString("set()")
		return nil
	}
	p.WriteString("set([")
	first := true
	var errIter error
	for element := range s.Iterate(t, &errIter) {
		if !first {
			p.WriteString(", ")
		}
		first = false
		if err := element.Repr(t, p); err != nil {
			return err
		}
	}
	if errIter != nil {
		return errIter
	}
	p.WriteString("])")
	return nil
}

func (s *storedSet[TReference, TMetadata]) Has(t *eval.Thread, v eval.Value) (bool, error) {
	index, err := s.getIndex(t)
	if err != nil {
		return false, err
	}
	return index.Has(t, v)
}

func (s *storedSet[TReference, TMetadata]) CompareSameType(t *eval.Thread, op syntax.Token, y eval.Value, depth int) (bool, error) {
	index, err := s.getIndex(t)
	if err != nil {
		return false, err
	}
	return index.(eval.Comparable).CompareSameType(t, op, y, depth)
}

func (*storedSet[TReference, TMetadata]) Add(*eval.Thread, eval.Value) error {
	return eval.NewFrozenError("set")
}

func (*storedSet[TReference, TMetadata]) Discard(*eval.Thread, eval.Value) (bool, error) {
	return false, eval.NewFrozenError("set")
}

func (*storedSet[TReference, TMetadata]) Clear(*eval.Thread) error {
	return eval.NewFrozenError("set")
}

// storedDict is an immutable dict that is backed by storage. Its
// entries are stored in insertion order, and parents don't contain
// the number of entries contained within. This means that computing
// the length and lookups require all entries to be loaded. This is
// done the first time it is needed.
type storedDict[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	eval.DictMarker

	value model_core.Message[model_starlark_pb.ValueView, TReference]
	dict  model_core.Message[model_starlark_pb.DictView, TReference]

	// In-memory copy of the dict, constructed on first use. It is
	// never exposed, so it is not mutated.
	index eval.Dict
}

var _ eval.Dict = (*storedDict[object.LocalReference, model_core.NoopReferenceMetadata])(nil)

func (*storedDict[TReference, TMetadata]) Type() string { return "dict" }

func (d *storedDict[TReference, TMetadata]) Truth(*eval.Thread) (bool, error) {
	return !d.dict.Message.GetEntries().IsEmpty(), nil
}

func (d *storedDict[TReference, TMetadata]) getIndex(t *eval.Thread) (eval.Dict, error) {
	if d.index == nil {
		index := eval.NewDict()
		var errIter error
		for key, value := range d.Items(t, &errIter) {
			if err := index.SetKey(t, key, value); err != nil {
				return nil, err
			}
		}
		if errIter != nil {
			return nil, errIter
		}
		d.index = index
	}
	return d.index, nil
}

func (d *storedDict[TReference, TMetadata]) Len(t *eval.Thread) (int, error) {
	index, err := d.getIndex(t)
	if err != nil {
		return 0, err
	}
	return index.Len(t)
}

func (d *storedDict[TReference, TMetadata]) Get(t *eval.Thread, k eval.Value) (eval.Value, bool, error) {
	index, err := d.getIndex(t)
	if err != nil {
		return nil, false, err
	}
	return index.Get(t, k)
}

func (d *storedDict[TReference, TMetadata]) Items(t *eval.Thread, errOut *error) iter.Seq2[eval.Value, eval.Value] {
	return func(yield func(eval.Value, eval.Value) bool) {
		options, err := getValueDecodingOptions[TReference](t)
		if err != nil {
			*errOut = err
			return
		}
		var errIter error
		for key, value := range AllDictLeafEntries(t.Context(), options.Readers.DictView, d.dict, &errIter) {
			decodedKey, err := DecodeValue[TReference, TMetadata](t, key, nil)
			if err != nil {
				*errOut = fmt.Errorf("in key: %w", err)
				return
			}
			decodedValue, err := DecodeValue[TReference, TMetadata](t, value, nil)
			if err != nil {
				*errOut = fmt.Errorf("in value: %w", err)
				return
			}
			if !yield(decodedKey, decodedValue) {
				return
			}
		}
		if errIter != nil {
			*errOut = errIter
		}
	}
}

func (d *storedDict[TReference, TMetadata]) Iterate(t *eval.Thread, errOut *error) iter.Seq[eval.Value] {
	return func(yield func(eval.Value) bool) {
		for key := range d.Items(t, errOut) {
			if !yield(key) {
				return
			}
		}
	}
}

func (d *storedDict[TReference, TMetadata]) Repr(t *eval.Thread, p *eval.Printer) error {
	p.WriteString("{")
	first := true
	var errIter error
	for key, value := range d.Items(t, &errIter) {
		if !first {
			p.WriteString(", ")
		}
		first = false
		if err := key.Repr(t, p); err != nil {
			return err
		}
		p.WriteString(": ")
		if err := value.Repr(t, p); err != nil {
			return err
		}
	}
	if errIter != nil {
		return errIter
	}
	p.WriteString("}")
	return nil
}

func (d *storedDict[TReference, TMetadata]) CompareSameType(t *eval.Thread, op syntax.Token, y eval.Value, depth int) (bool, error) {
	index, err := d.getIndex(t)
	if err != nil {
		return false, err
	}
	return index.(eval.Comparable).CompareSameType(t, op, y, depth)
}

// EncodeValue returns the original message of the dict, so that it
// doesn't need to be stored once more.
func (d *storedDict[TReference, TMetadata]) EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	return encodeStoredValue(d.value, options), nil
}

func (*storedDict[TReference, TMetadata]) SetKey(*eval.Thread, eval.Value, eval.Value) error {
	return eval.NewFrozenError("dict")
}

func (*storedDict[TReference, TMetadata]) Delete(*eval.Thread, eval.Value) (eval.Value, bool, error) {
	return nil, false, eval.NewFrozenError("dict")
}

func (*storedDict[TReference, TMetadata]) Clear(*eval.Thread) error {
	return eval.NewFrozenError("dict")
}
