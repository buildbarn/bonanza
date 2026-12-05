package starlark

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	pg_label "bonanza.build/pkg/label"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	"bonanza.build/pkg/starlark/eval"
	"bonanza.build/pkg/storage/object"
)

// ValueEncodingOptionsKey is the key under which ValueEncodingOptions
// can be stored in the thread local variables of a Starlark thread.
//
// Calling into rules or repository rules causes new targets and
// repositories to be registered. These are immediately converted to
// Protobuf messages, which is why in those contexts the
// ValueEncodingOptions must be available.
const ValueEncodingOptionsKey = "value_encoding_options"

// ValueEncodingOptions contains parameters that always need to be
// passed along when recursively encoding Starlark value objects.
type ValueEncodingOptions[TReference any, TMetadata model_core.ReferenceMetadata] struct {
	CurrentFilename *pg_label.CanonicalLabel

	// Options to use when storing Starlark values in separate objects.
	Context                  context.Context
	ObjectEncoder            model_encoding.DeterministicBinaryEncoder
	ObjectCapturer           model_core.ObjectCapturer[TReference, TMetadata]
	ObjectChunkingParameters chunking.Parameters

	// Strings that are larger than the minimum object size are
	// stored in the same way as file contents, using the provided
	// parameters.
	FileCreationParameters *model_filesystem.FileCreationParameters

	// Identifiers of globals of the file that is currently being
	// compiled, keyed by their values. It is used to encode values
	// that are defined recursively, such as structs whose methods
	// are lambdas that capture the struct itself, by emitting
	// references to the globals instead.
	globalIdentifiers *globalIdentifiers

	// Set while encoding the default parameters and free variables
	// of a function closure. References to globals are only
	// emitted at these positions, as closures are decoded lazily.
	// This guarantees that decoding a global never needs to
	// resolve the global itself.
	insideClosure bool
}

// globalIdentifiers keeps track of the identifiers of the globals of
// the file that is currently being compiled, keyed by their values.
type globalIdentifiers struct {
	identifiers map[eval.Value]pg_label.CanonicalStarlarkIdentifier

	// Globals that were referenced while encoding, which therefore
	// need to be persisted as part of the compiled program.
	referenced map[pg_label.CanonicalStarlarkIdentifier]struct{}
}

// structMarker is implemented by all instantiations of Struct.
type structMarker interface {
	isStruct()
}

// hasIdentity returns true if a Starlark value has an identity that is
// distinct from its contents. Only such values need to be referenced
// by name to break cycles. In addition to that, these values can
// safely be used as map keys, regardless of whether their contents are
// hashable.
func hasIdentity(value eval.Value) bool {
	switch value.(type) {
	case eval.Dict, eval.List, eval.Set, structMarker:
		return true
	default:
		return false
	}
}

// lookUpGlobalReference returns the identifier of a global of the
// file that is currently being compiled that refers to the provided
// value, if any. References are only returned at positions that are
// decoded lazily.
func (o *ValueEncodingOptions[TReference, TMetadata]) lookUpGlobalReference(value eval.Value) (pg_label.CanonicalStarlarkIdentifier, bool) {
	gi := o.globalIdentifiers
	if gi == nil || !o.insideClosure || !hasIdentity(value) {
		return pg_label.CanonicalStarlarkIdentifier{}, false
	}
	identifier, ok := gi.identifiers[value]
	if ok {
		gi.referenced[identifier] = struct{}{}
	}
	return identifier, ok
}

// withinClosure returns a copy of the options that permits emitting
// references to globals, which may be used to encode the default
// parameters and free variables of function closures.
func (o *ValueEncodingOptions[TReference, TMetadata]) withinClosure() *ValueEncodingOptions[TReference, TMetadata] {
	if o.globalIdentifiers == nil || o.insideClosure {
		return o
	}
	newOptions := *o
	newOptions.insideClosure = true
	return &newOptions
}

// addListElementCounts adds the number of elements contained in two
// parts of a list, clamping the result to the maximum value.
func addListElementCounts(a, b uint64) uint64 {
	sum, carryOut := bits.Add64(a, b, 0)
	if carryOut > 0 {
		return math.MaxUint64
	}
	return sum
}

// ValueListSummarizer is the summarizer of B-trees of type ValueList,
// whose parent nodes hold the number of leaves contained in them.
type ValueListSummarizer struct{}

var _ btree.Summarizer[model_starlark_pb.ValueView, model_starlark_pb.ValueListSummaryView, uint64] = ValueListSummarizer{}

// Combine the number of leaves contained in the children of a parent
// node.
func (ValueListSummarizer) Combine(children []uint64) (uint64, error) {
	count := uint64(0)
	for _, child := range children {
		count = addListElementCounts(count, child)
	}
	return count, nil
}

// Build the summary of a parent node.
func (ValueListSummarizer) Build(count uint64) protorecord.Built[model_starlark_pb.ValueListSummaryView] {
	return (&model_starlark_pb.ValueListSummaryBuilder{}).SetCount(count).Build()
}

// LeafFromView returns the summary of a leaf, which is always one.
func (ValueListSummarizer) LeafFromView(model_starlark_pb.ValueView) (uint64, error) {
	return 1, nil
}

// ParentFromView returns the number of leaves contained in a parent
// node.
func (ValueListSummarizer) ParentFromView(summary model_starlark_pb.ValueListSummaryView) (uint64, error) {
	return summary.GetCount(), nil
}

// ListElement is an element of a Starlark list that is under
// construction, as created by NewListBuilder().
type ListElement = btree.Node[model_starlark_pb.ValueView, model_starlark_pb.ValueListSummaryView, uint64]

// NewListElementLeaf creates a leaf element of a Starlark list under
// construction, containing a single encoded value.
func NewListElementLeaf(value protorecord.Built[model_starlark_pb.ValueView]) ListElement {
	return btree.NewLeaf[model_starlark_pb.ValueView, model_starlark_pb.ValueListSummaryView](value, uint64(1))
}

// newListElementFromProto creates an element of a Starlark list under
// construction from an existing ValueList message that is backed by
// storage, copying it as is.
func newListElementFromProto[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata](element model_core.Message[model_starlark_pb.ValueListView, TReference], options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[ListElement, TMetadata], error) {
	return btree.NewNodeFromView(ValueListSummarizer{}, element, options.ObjectCapturer)
}

// btreeOptions returns the options that are needed to construct B-trees
// that are stored next to encoded Starlark values.
func (o *ValueEncodingOptions[TReference, TMetadata]) btreeOptions() btree.Options[TMetadata] {
	return btree.Options[TMetadata]{
		Capturer:           o.ObjectCapturer,
		Encoder:            o.ObjectEncoder,
		ChunkingParameters: o.ObjectChunkingParameters,
	}
}

// spillOptions returns the options that are needed to construct
// messages containing Spillable fields that are stored next to encoded
// Starlark values.
func (o *ValueEncodingOptions[TReference, TMetadata]) spillOptions() spill.Options[TMetadata] {
	return spill.Options[TMetadata]{
		Capturer:         o.ObjectCapturer,
		Encoder:          o.ObjectEncoder,
		ReferenceFormat:  o.ObjectChunkingParameters.GetReferenceFormat(),
		MinimumSizeBytes: o.ObjectChunkingParameters.GetMinimumSizeBytes(),
	}
}

// NewListBuilder creates a B-tree builder for writing Starlark lists to
// storage.
func NewListBuilder[TReference any, TMetadata model_core.ReferenceMetadata](options *ValueEncodingOptions[TReference, TMetadata]) btree.Builder[model_starlark_pb.ValueView, model_starlark_pb.ValueListSummaryView, uint64, TMetadata] {
	return btree.NewBuilder(options.Context, options.btreeOptions(), btree.Summarizer[model_starlark_pb.ValueView, model_starlark_pb.ValueListSummaryView, uint64](ValueListSummarizer{}))
}

// BuildListElements combines the elements of a Starlark list under
// construction into a list, so that they can be stored in a repeated
// field of type ValueList.
func BuildListElements(elements []ListElement) protorecord.Built[protorecord.RepeatedMessage[model_starlark_pb.ValueListView]] {
	built := make([]protorecord.Built[model_starlark_pb.ValueListView], 0, len(elements))
	for _, element := range elements {
		built = append(built, element.Built)
	}
	return protorecord.BuildRepeatedMessage(built...)
}

// EncodedValue is the result of encoding a Starlark value. It contains
// a Value message that has been built, which can be stored in fields of
// messages under construction.
type EncodedValue[TMetadata model_core.ReferenceMetadata] = model_core.PatchedMessage[protorecord.Built[model_starlark_pb.ValueView], TMetadata]

// newEncodedValue creates an EncodedValue from a builder of a Value
// message.
func newEncodedValue[TMetadata model_core.ReferenceMetadata](value *model_starlark_pb.ValueBuilder, patcher *model_core.ReferencePatcher[TMetadata]) EncodedValue[TMetadata] {
	return model_core.NewPatchedMessage(value.Build(), patcher)
}

// newSimpleEncodedValue creates an EncodedValue from a builder of a
// Value message that does not contain any references.
func newSimpleEncodedValue[TMetadata model_core.ReferenceMetadata](value *model_starlark_pb.ValueBuilder) EncodedValue[TMetadata] {
	return newEncodedValue(value, model_core.NewReferencePatcher[TMetadata]())
}

// EncodableValue is implemented by Starlark value types in this package
// that can be converted to a Protobuf message. This includes values
// that are backed by storage, which encode by returning their original
// message.
type EncodableValue[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	// EncodeValue encodes the value. path contains the mutable
	// composite values that are being encoded, which is used to
	// detect cycles. currentIdentifier is set if the value is being
	// assigned to a global, which is needed by values that track
	// their own name, such as rules and providers.
	EncodeValue(thread *eval.Thread, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error)
}

// EncodeValue converts a Starlark value to a Protobuf message, so that
// it can be written to storage. path contains the mutable composite
// values that are currently being encoded, and should be nil when
// called on a value that is not contained in another value.
func EncodeValue[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, value eval.Value, path []eval.Value, currentIdentifier *pg_label.CanonicalStarlarkIdentifier, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	if identifier, ok := options.lookUpGlobalReference(value); ok {
		return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetGlobalReference(identifier.String())), nil
	}

	if encodableValue, ok := value.(EncodableValue[TReference, TMetadata]); ok {
		return encodableValue.EncodeValue(thread, path, currentIdentifier, options)
	}

	switch value.(type) {
	case eval.List, eval.Dict, eval.Set:
		for _, v := range path {
			if v == value {
				return EncodedValue[TMetadata]{}, errors.New("value is defined recursively")
			}
		}
		path = append(path, value)
	}

	switch typedValue := value.(type) {
	case eval.NoneType:
		return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetNone((&wellknown.EmptyBuilder{}).Build())), nil
	case eval.Bool:
		return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetBool(bool(typedValue))), nil
	case eval.Int:
		return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetInt(EncodeInt(typedValue.BigInt()))), nil
	case eval.String:
		return encodeString(string(typedValue), options)
	case *eval.LargeString:
		return encodeLargeString(thread, typedValue, options)
	case *eval.Builtin:
		if typedValue.Receiver() != nil {
			// Builtins are encoded by name, meaning the
			// receiver of methods would get lost.
			return EncodedValue[TMetadata]{}, fmt.Errorf("method %s of %s value cannot be encoded", typedValue.Name(), typedValue.Receiver().Type())
		}
		return newSimpleEncodedValue[TMetadata]((&model_starlark_pb.ValueBuilder{}).SetBuiltin(typedValue.Name())), nil
	case eval.Function:
		return encodeFunctionValue(thread, typedValue, path, options)
	case eval.List:
		elements, err := encodeIterable(thread, typedValue, path, options)
		if err != nil {
			return EncodedValue[TMetadata]{}, err
		}
		list := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).SetElements(BuildListElements(elements.Message))
		return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetList(list.Build()), elements.Patcher), nil
	case eval.Set:
		elements, err := encodeIterable(thread, typedValue, path, options)
		if err != nil {
			return EncodedValue[TMetadata]{}, err
		}
		set := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).SetElements(BuildListElements(elements.Message))
		return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetSet(set.Build()), elements.Patcher), nil
	case eval.Tuple:
		elements, err := encodeIterable(thread, typedValue, path, options)
		if err != nil {
			return EncodedValue[TMetadata]{}, err
		}
		tuple := (&list_pb.ListBuilder[model_starlark_pb.ValueListView]{}).SetElements(BuildListElements(elements.Message))
		return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetTuple(tuple.Build()), elements.Patcher), nil
	case eval.Dict:
		return encodeDict(thread, typedValue, path, options)
	case nil:
		return EncodedValue[TMetadata]{}, errors.New("no value provided")
	default:
		return EncodedValue[TMetadata]{}, fmt.Errorf("value of type %s cannot be encoded", value.Type())
	}
}

// EncodeStructFields encodes a set of named values to a Struct.Fields
// message, such as the attributes of a module extension tag or repo.
func EncodeStructFields[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, fields map[string]eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[*model_starlark_pb.Struct_FieldsBuilder, TMetadata], error) {
	keys := slices.Sorted(maps.Keys(fields))
	values, err := EncodeListElements(thread, func(yield func(eval.Value) bool) {
		for _, key := range keys {
			if !yield(fields[key]) {
				return
			}
		}
	}, nil, options)
	if err != nil {
		return model_core.PatchedMessage[*model_starlark_pb.Struct_FieldsBuilder, TMetadata]{}, err
	}
	structFields := (&model_starlark_pb.Struct_FieldsBuilder{}).
		SetKeys(protorecord.BuildRepeatedString(keys...)).
		SetValues(BuildListElements(values.Message))
	return model_core.NewPatchedMessage(structFields, values.Patcher), nil
}

// encodeIterable encodes the elements of an iterable value, such as a
// list, set or tuple, to a B-tree of Protobuf messages.
func encodeIterable[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, iterable eval.Iterable, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[[]ListElement, TMetadata], error) {
	var errIter error
	elements, err := EncodeListElements(thread, iterable.Iterate(thread, &errIter), path, options)
	if err != nil {
		return model_core.PatchedMessage[[]ListElement, TMetadata]{}, err
	}
	if errIter != nil {
		elements.Discard()
		return model_core.PatchedMessage[[]ListElement, TMetadata]{}, errIter
	}
	return elements, nil
}

// EncodeListElements encodes a sequence of values to a B-tree of
// Protobuf messages.
func EncodeListElements[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, values func(func(eval.Value) bool), path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (model_core.PatchedMessage[[]ListElement, TMetadata], error) {
	listBuilder := NewListBuilder[TReference, TMetadata](options)
	defer listBuilder.Discard()

	i := 0
	var errEncode error
	for value := range values {
		encodedValue, err := EncodeValue(thread, value, path, nil, options)
		if err != nil {
			errEncode = fmt.Errorf("at index %d: %w", i, err)
			break
		}
		if err := listBuilder.PushChild(model_core.NewPatchedMessage(
			NewListElementLeaf(encodedValue.Message),
			encodedValue.Patcher,
		)); err != nil {
			errEncode = err
			break
		}
		i++
	}
	if errEncode != nil {
		return model_core.PatchedMessage[[]ListElement, TMetadata]{}, errEncode
	}
	return listBuilder.FinalizeList()
}

// encodeDict encodes a dict to a B-tree of Protobuf messages,
// preserving insertion order.
func encodeDict[TReference any, TMetadata model_core.ReferenceMetadata](thread *eval.Thread, d eval.Dict, path []eval.Value, options *ValueEncodingOptions[TReference, TMetadata]) (EncodedValue[TMetadata], error) {
	treeBuilder := btree.NewBuilder(
		options.Context,
		options.btreeOptions(),
		btree.Summarizer[model_starlark_pb.Dict_EntryView, wellknown.EmptyView, struct{}](btree.NoSummarizer[model_starlark_pb.Dict_EntryView]{}),
	)
	defer treeBuilder.Discard()

	var errIter error
	for key, value := range d.Items(thread, &errIter) {
		encodedKey, err := EncodeValue(thread, key, path, nil, options)
		if err != nil {
			return EncodedValue[TMetadata]{}, fmt.Errorf("in key: %w", err)
		}
		encodedValue, err := EncodeValue(thread, value, path, nil, options)
		if err != nil {
			encodedKey.Discard()
			return EncodedValue[TMetadata]{}, fmt.Errorf("in value: %w", err)
		}
		encodedKey.Patcher.Merge(encodedValue.Patcher)
		if err := treeBuilder.PushLeaf(
			model_core.NewPatchedMessage(
				(&model_starlark_pb.Dict_EntryBuilder{}).
					SetKey(encodedKey.Message).
					SetValue(encodedValue.Message).
					Build(),
				encodedKey.Patcher,
			),
			struct{}{},
		); err != nil {
			return EncodedValue[TMetadata]{}, err
		}
	}
	if errIter != nil {
		return EncodedValue[TMetadata]{}, errIter
	}
	entries, err := treeBuilder.FinalizeList()
	if err != nil {
		return EncodedValue[TMetadata]{}, err
	}
	dict := (&model_starlark_pb.DictBuilder{}).SetEntries(btree.BuildAll(entries.Message))
	return newEncodedValue((&model_starlark_pb.ValueBuilder{}).SetDict(dict.Build()), entries.Patcher), nil
}
