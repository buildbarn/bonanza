package spill

import (
	"cmp"
	"context"
	"fmt"
	"math/bits"
	"slices"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"

	"github.com/buildbarn/bb-storage/pkg/util"
)

// Build a message by storing the values of its fields whose types are
// instances of the bonanza.model.core.spill.Spillable template either
// inline, or in spill objects.
//
// The message is provided with all fields that are not spillable set.
// Ownership of the message and of the values of the fields is
// transferred to Build(), which returns the message with the
// spillable fields set. As builders can't be read back, the values of
// the spillable fields are provided separately, in the form of
// instances of Field. Fields may be provided in any order, as they are
// sorted by field number before being placed in spill objects. At most
// 64 fields may be provided.
//
// Fields that take up no more space inline than when spilled are
// stored inline first, and are treated as fields that aren't spillable
// from then on, as spilling them would only make the message larger.
//
// Similar to how B-trees are constructed, the decision whether to spill
// the remaining fields is based on the minimum size of objects, as
// provided by the options. Messages are considered too large if they
// are at least twice the minimum size, which is also the limit that
// chunking imposes on the size of objects:
//
//   - If the message is smaller than the minimum size with all fields
//     stored inline, nothing is spilled.
//   - If the message is smaller than the minimum size when only storing
//     the fields with the highest values inline, all other fields are
//     spilled, as this keeps the height of the message unchanged. This
//     is only done if the spilled fields are at least the minimum size,
//     so that no tiny spill objects are created.
//   - Otherwise, all fields are spilled. If the spilled fields are
//     smaller than the minimum size, they are only spilled if the
//     message would otherwise be too large.
//
// Fields that aren't spillable may still cause the resulting message
// to be too large.
//
// This ensures that spill objects are generally at least the minimum
// size, while messages that contain spilled fields remain small.
func Build[
	TBuilder any,
	TBuilderPtr interface {
		*TBuilder
		protorecord.PayloadBuilder
		Build() protorecord.Built[TOuterView]
	},
	TOuterView messagetype.TemplateArgument[TOuterView],
	TMetadata model_core.ReferenceMetadata,
](
	ctx context.Context,
	options Options[TMetadata],
	message model_core.PatchedMessage[TBuilderPtr, TMetadata],
	fields ...Field[TBuilderPtr, TOuterView, TMetadata],
) (model_core.PatchedMessage[TBuilderPtr, TMetadata], error) {
	b := builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]{
		options: options,
		message: message,
		fields:  fields,
	}
	if err := b.build(ctx); err != nil {
		b.discard()
		return model_core.PatchedMessage[TBuilderPtr, TMetadata]{}, err
	}
	return b.message, nil
}

// builder holds the state of a call to Build().
type builder[
	TBuilder any,
	TBuilderPtr interface {
		*TBuilder
		protorecord.PayloadBuilder
		Build() protorecord.Built[TOuterView]
	},
	TOuterView messagetype.TemplateArgument[TOuterView],
	TMetadata model_core.ReferenceMetadata,
] struct {
	options Options[TMetadata]
	message model_core.PatchedMessage[TBuilderPtr, TMetadata]
	fields  []Field[TBuilderPtr, TOuterView, TMetadata]

	// Field numbers of the fields, which are computed when the
	// fields are sorted by field number.
	fieldNumbers []protorecord.FieldNumber
	// Fields that may be spilled. Once it has been determined that
	// the message is at least the minimum size, fields are sorted
	// by field number, meaning that iterating over this set yields
	// fields in order of field number.
	candidates fieldSet

	// Size of the message with all fields stored inline, including
	// the size of its outgoing references.
	sizeBytes int
	// For each field, the number of bytes by which spilling it
	// reduces the size of the message, not counting the reference
	// to the spill object.
	spilledSavingsSizeBytes []int
	// For each field, an upper bound on the number of bytes it
	// contributes to the size of a spill object.
	spillObjectFieldSizeBytes []int
}

// discard all values whose ownership has not been transferred
// elsewhere, as Build() failed.
func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) discard() {
	b.message.Discard()
	for _, field := range b.fields {
		if patcher := field.getPatcher(); patcher != nil {
			patcher.Discard()
		}
	}
}

func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) build(ctx context.Context) error {
	if len(b.fields) > maximumFields {
		panic(fmt.Sprintf("%d fields are provided, while at most %d are supported", len(b.fields), maximumFields))
	}

	// Store all fields inline. Fields without a value are left
	// unset.
	referencesSizeBytes := b.message.Patcher.GetReferencesSizeBytes()
	for i, field := range b.fields {
		if field.getValue().IsSet() {
			field.setInline(b.message.Message)
			referencesSizeBytes += field.getPatcher().GetReferencesSizeBytes()
			b.candidates |= 1 << i
		}
	}
	if b.candidates == 0 {
		return nil
	}

	// Fast path: if the message is smaller than the minimum size
	// with all fields stored inline, nothing is spilled, meaning
	// only the patchers of the fields need to be merged.
	minimumSizeBytes := b.options.MinimumSizeBytes
	// Messages that are too large to be marshaled have their size
	// saturated, which is still large enough to cause spilling.
	messageSizeBytes32, _ := b.message.Message.ComputeSize()
	messageSizeBytes := int(messageSizeBytes32)
	b.sizeBytes = messageSizeBytes + referencesSizeBytes
	if b.sizeBytes < minimumSizeBytes {
		for i := range b.candidates.indices() {
			b.message.Patcher.Merge(b.fields[i].getPatcher())
		}
		return nil
	}

	// Sort the fields by field number, so that the order in which
	// they are provided does not affect how they are placed in
	// spill objects. Fields without a value are dropped.
	fieldNumbers := make([]protorecord.FieldNumber, len(b.fields))
	for i := range b.candidates.indices() {
		fieldNumbers[i] = b.fields[i].getFieldNumber()
	}
	order := slices.SortedFunc(b.candidates.indices(), func(i, j int) int {
		return cmp.Compare(fieldNumbers[i], fieldNumbers[j])
	})
	for k := 1; k < len(order); k++ {
		if fieldNumbers[order[k-1]] == fieldNumbers[order[k]] {
			panic(fmt.Sprintf("field %d is provided multiple times", fieldNumbers[order[k]]))
		}
	}
	sortedFields := make([]Field[TBuilderPtr, TOuterView, TMetadata], 0, len(order))
	sortedFieldNumbers := make([]protorecord.FieldNumber, 0, len(order))
	for _, i := range order {
		sortedFields = append(sortedFields, b.fields[i])
		sortedFieldNumbers = append(sortedFieldNumbers, fieldNumbers[i])
	}
	b.fields = sortedFields
	b.fieldNumbers = sortedFieldNumbers
	b.candidates = allFields(len(sortedFields))

	// Compute the sizes of the fields, so that the sizes of the
	// message and of spill objects can be computed without encoding
	// them.
	//
	// Spilling a field replaces its Spillable by one containing a
	// reference, while leaving the set of fields in the message
	// unchanged. The size of the message thus decreases by at least
	// the difference in size between the two, meaning that its size
	// can be computed by subtracting these from the size of the
	// message with all fields stored inline. As a spilled Spillable
	// always contains a reference of the same size, and its encoding
	// does not depend on its type arguments, its size only needs to
	// be computed once, using arbitrary type arguments.
	//
	// Spill objects contain arbitrary subsets of the fields, which
	// affects the size of the presence mask and the number of
	// cumulative sizes. Their sizes are computed by summing the
	// worst-case sizes of the fields they contain. The width of the
	// cumulative sizes is bounded by the size of the message with
	// all fields stored inline. Spill objects are almost always
	// smaller than that message. They can only be larger if it
	// contains fields that aren't spillable and have empty payloads,
	// as leaving these out may cause the presence mask to grow. If
	// this causes a spill object to need wider cumulative sizes, its
	// computed size may be a few bytes too low. Otherwise, spill
	// objects are at most the computed size.
	spilledSizeBytes := int((&model_core_spill_pb.SpillableBuilder[wellknown.EmptyView, wellknown.EmptyView]{}).
		SetSpilled(
			(&model_core_pb.DecodableReferenceBuilder{}).
				SetReference(new(model_core_pb.Reference)).
				SetDecodingParameters(make([]byte, b.options.Encoder.GetDecodingParametersSizeBytes())).
				Build(),
		).
		Build().
		SizeBytes())
	b.spilledSavingsSizeBytes = make([]int, len(b.fields))
	b.spillObjectFieldSizeBytes = make([]int, len(b.fields))
	for i, field := range b.fields {
		inlineSizeBytes := field.getInlineSizeBytes()
		fieldReferencesSizeBytes := field.getPatcher().GetReferencesSizeBytes()
		b.spilledSavingsSizeBytes[i] = inlineSizeBytes + fieldReferencesSizeBytes - spilledSizeBytes
		b.spillObjectFieldSizeBytes[i] = protorecord.WorstCaseMessageFieldSizeBytes(messageSizeBytes, b.fieldNumbers[i], inlineSizeBytes) + fieldReferencesSizeBytes

		// Keep fields inline that take up no more space inline
		// than when spilled, as spilling them would only make
		// the message larger. The reference to the spill object
		// is not included, as it is shared by all fields stored
		// in it. From then on, these fields are part of the
		// message.
		if b.spilledSavingsSizeBytes[i] <= 0 {
			b.message.Patcher.Merge(field.getPatcher())
			b.candidates &^= 1 << i
		}
	}

	// Determine which fields to spill.
	tooLargeSizeBytes := 2 * minimumSizeBytes
	maximumHeight := b.message.Patcher.GetHeight()
	for i := range b.candidates.indices() {
		maximumHeight = max(maximumHeight, b.fields[i].getPatcher().GetHeight())
	}
	var spilledLower fieldSet
	for i := range b.candidates.indices() {
		if b.fields[i].getPatcher().GetHeight() < maximumHeight {
			spilledLower |= 1 << i
		}
	}
	var spilled, spillObjectStarts fieldSet
	spilledLowerSizeBytes, spillObjectStartsLower := b.computeSize(spilledLower)
	if spilledLower != 0 &&
		spilledLowerSizeBytes < minimumSizeBytes &&
		b.computeSpillObjectSize(spilledLower) >= minimumSizeBytes {
		// Spill everything below the maximum height. This
		// brings the message below the minimum size without
		// increasing its height, and yields spill objects that
		// are at least the minimum size.
		spilled, spillObjectStarts = spilledLower, spillObjectStartsLower
	} else if b.candidates != 0 &&
		(b.computeSpillObjectSize(b.candidates) >= minimumSizeBytes || b.sizeBytes >= tooLargeSizeBytes) {
		// Spill everything. This is done if it yields spill
		// objects that are at least the minimum size, or if
		// the message is too large to be kept as is, even if
		// that yields a spill object below the minimum size.
		spilled = b.candidates
		_, spillObjectStarts = b.computeSize(b.candidates)
	}
	// Otherwise, spill nothing, as spilling would only yield a spill
	// object below the minimum size, while the message is not too
	// large to be kept as is.

	// Create the spill objects, and let the spilled fields refer
	// to them. Fields stored in the same spill object share a
	// single outgoing reference. All other fields are already
	// stored inline.
	for spillObject := range spilled.split(spillObjectStarts) {
		reference, err := b.createSpillObject(ctx, spillObject)
		if err != nil {
			return err
		}
		for i := range spillObject.indices() {
			b.fields[i].setSpilled(b.message.Message, reference)
		}
	}
	for i := range (b.candidates &^ spilled).indices() {
		b.message.Patcher.Merge(b.fields[i].getPatcher())
	}
	return nil
}

// computeSize computes an upper bound on the size of the message if a
// given set of fields is spilled, including the size of its outgoing
// references. It also returns how the spilled fields are placed in
// spill objects, in the form returned by placeInSpillObjects().
//
// The size of the outgoing references is computed by summing those of
// all values stored inline. This may overestimate the actual size if
// multiple values refer to the same object, but is deterministic.
func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) computeSize(spilled fieldSet) (int, fieldSet) {
	spillObjectStarts := b.placeInSpillObjects(spilled)
	sizeBytes := b.sizeBytes + spillObjectStarts.count()*b.options.ReferenceFormat.GetReferenceSizeBytes()
	for i := range spilled.indices() {
		sizeBytes -= b.spilledSavingsSizeBytes[i]
	}
	return sizeBytes, spillObjectStarts
}

// placeInSpillObjects places the spilled fields in spill objects, in
// order of field number. All spilled fields start out in a single spill
// object, which is then repeatedly split by cutting between two
// consecutive spilled fields, but only if both resulting spill objects
// are at least the minimum size. Spill objects are thus at least the
// minimum size, unless all spilled fields together are smaller than
// that.
//
// Cuts are attempted in a fixed order of field numbers: first at field
// number 32, followed by 16 and 48, followed by 8, 40, 24 and 56, and
// so on, which is the order in which bits.Reverse() enumerates them. A
// cut between two consecutive spilled fields is attempted at the first
// field number in this order that lies between them. As cuts only
// split spill objects, a cut that is rejected would also be rejected
// if it were attempted later on, meaning that each pair of consecutive
// spilled fields only needs to be considered once.
//
// Compared to filling spill objects one by one, this causes the
// placement of cuts to depend on field numbers, as opposed to the
// sizes of all preceding fields. Changes to the size of a field thus
// tend to leave the spill objects that don't contain it unchanged,
// which is beneficial for deduplication.
//
// No upper bound on the size of spill objects is enforced. If no cut
// can be placed without creating a spill object that is smaller than
// the minimum size, a spill object may be twice the minimum size or
// larger. This only happens if its size is dominated by a small number
// of large fields, in which case cutting it would not reduce its size
// substantially. If a spill object exceeds the maximum object size of
// the reference format, creating it fails.
//
// As spill objects contain consecutive spilled fields, they are
// returned as the set of fields at which spill objects start. The
// spill objects can be obtained by calling fieldSet.split().
func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) placeInSpillObjects(spilled fieldSet) fieldSet {
	// Determine the cuts to attempt, each identified by the field
	// after it, and the order in which to attempt them.
	type cut struct {
		order uint64
		field fieldSet
	}
	var cuts [maximumFields]cut
	cutsCount := 0
	previousFieldNumber := protorecord.FieldNumber(0)
	for i := range spilled.indices() {
		fieldNumber := b.fieldNumbers[i]
		if previousFieldNumber != 0 {
			// Pick the field number with the most trailing
			// zeros in (previousFieldNumber, fieldNumber].
			cutPoint := uint64(fieldNumber)
			for cutPoint&(cutPoint-1) > uint64(previousFieldNumber) {
				cutPoint &= cutPoint - 1
			}
			cuts[cutsCount] = cut{
				order: bits.Reverse64(cutPoint),
				field: fieldSet(1) << i,
			}
			cutsCount++
		}
		previousFieldNumber = fieldNumber
	}
	slices.SortFunc(cuts[:cutsCount], func(a, b cut) int {
		return cmp.Compare(a.order, b.order)
	})

	minimumSizeBytes := b.options.MinimumSizeBytes
	starts := spilled.first()
	for _, cut := range cuts[:cutsCount] {
		// Determine the spill objects that are created by
		// splitting the one containing the cut.
		before := cut.field - 1
		left := spilled & before &^ ((starts & before).last() - 1)
		right := spilled &^ before
		if next := (starts &^ before).first(); next != 0 {
			right &= next - 1
		}
		if b.computeSpillObjectSize(left) >= minimumSizeBytes && b.computeSpillObjectSize(right) >= minimumSizeBytes {
			starts |= cut.field
		}
	}
	return starts
}

// computeSpillObjectSize computes an upper bound on the size of a
// spill object containing a given set of fields, including the size of
// its outgoing references.
func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) computeSpillObjectSize(spillObject fieldSet) int {
	sizeBytes := 0
	for i := range spillObject.indices() {
		sizeBytes += b.spillObjectFieldSizeBytes[i]
	}
	return sizeBytes
}

// createSpillObject creates a spill object containing a given set of
// fields, and returns a reference to it that is registered with the
// patcher of the message.
func (b *builder[TBuilder, TBuilderPtr, TOuterView, TMetadata]) createSpillObject(ctx context.Context, spillObject fieldSet) (protorecord.Built[model_core_pb.DecodableReferenceView], error) {
	message := TBuilderPtr(new(TBuilder))
	patcher := model_core.NewReferencePatcher[TMetadata]()
	for i := range spillObject.indices() {
		field := b.fields[i]
		field.setInline(message)
		patcher.Merge(field.getPatcher())
	}
	createdObject, err := model_core.MarshalAndEncodeDeterministic(
		model_core.NewPatchedMessage[protorecord.PayloadBuilder](message, patcher),
		b.options.ReferenceFormat,
		b.options.Encoder,
	)
	if err != nil {
		return protorecord.Built[model_core_pb.DecodableReferenceView]{}, util.StatusWrap(err, "Failed to create spill object")
	}
	reference, err := b.message.Patcher.CaptureAndAddDecodableReference(ctx, createdObject, b.options.Capturer)
	if err != nil {
		return protorecord.Built[model_core_pb.DecodableReferenceView]{}, util.StatusWrap(err, "Failed to capture spill object")
	}
	return reference.Build(), nil
}
