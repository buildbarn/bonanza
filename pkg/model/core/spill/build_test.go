package spill_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	testmessages_pb "bonanza.build/pkg/proto/model/core/spill/testmessages"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// inMemoryObjectStore captures objects that are created while building
// messages, and allows them to be read back.
type inMemoryObjectStore struct {
	objects map[object.LocalReference]*object.Contents
}

func (s *inMemoryObjectStore) CaptureCreatedObject(ctx context.Context, createdObject model_core.CreatedObject[model_core.NoopReferenceMetadata]) (model_core.NoopReferenceMetadata, error) {
	s.objects[createdObject.Contents.GetLocalReference()] = createdObject.Contents
	return model_core.NoopReferenceMetadata{}, nil
}

func (s *inMemoryObjectStore) ReadObject(ctx context.Context, reference object.LocalReference) (model_core.Message[[]byte, object.LocalReference], error) {
	contents, ok := s.objects[reference]
	if !ok {
		return model_core.Message[[]byte, object.LocalReference]{}, status.Error(codes.NotFound, "Object not found")
	}
	return model_core.NewRawMessage(contents), nil
}

// spillTester contains the state that is shared by the tests.
type spillTester struct {
	t       *testing.T
	store   *inMemoryObjectStore
	options spill.Options[model_core.NoopReferenceMetadata]
	reader  model_parser.MessageObjectReader[object.LocalReference, testmessages_pb.OuterView]
}

func newSpillTester(t *testing.T) *spillTester {
	encoder := util.Must(model_encoding.NewEncryptingDeterministicBinaryEncoder(make([]byte, 32), nil))
	store := &inMemoryObjectStore{objects: map[object.LocalReference]*object.Contents{}}
	return &spillTester{
		t:     t,
		store: store,
		// Objects are between 1024 and 2047 bytes in size.
		options: spill.Options[model_core.NoopReferenceMetadata]{
			Capturer:         store,
			Encoder:          encoder,
			ReferenceFormat:  object.SHA256V1ReferenceFormat,
			MinimumSizeBytes: 1024,
		},
		reader: model_parser.NewParsedObjectReader(
			store,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](encoder),
				model_parser.NewProtoObjectParser[object.LocalReference, testmessages_pb.OuterView](),
			),
		),
	}
}

// newInner creates the value of a field, containing a given amount of
// data. If withChild is set, it refers to an object, causing its
// height to be greater than that of values that don't.
func (st *spillTester) newInner(sizeBytes int, withChild bool) model_core.PatchedMessage[protorecord.Built[testmessages_pb.InnerView], model_core.NoopReferenceMetadata] {
	patcher := model_core.NewReferencePatcher[model_core.NoopReferenceMetadata]()
	inner := (&testmessages_pb.InnerBuilder{}).SetData(bytes.Repeat([]byte("x"), sizeBytes))
	if withChild {
		child := util.Must(model_core.MarshalAndEncodeDeterministic(
			model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](protorecord.PayloadBuilder((&wellknown.BytesValueBuilder{}).SetValue([]byte("child")))),
			st.options.ReferenceFormat,
			st.options.Encoder,
		))
		reference := util.Must(patcher.CaptureAndAddDecodableReference(st.t.Context(), child, st.store))
		inner.SetChild(reference.Build())
	}
	return model_core.NewPatchedMessage(inner.Build(), patcher)
}

// build calls spill.Build() against an Outer message. The name of the
// message is not spillable, which allows for controlling the size of
// the part of the message that is always stored inline.
func (st *spillTester) build(nameSizeBytes int, a, b, c model_core.PatchedMessage[protorecord.Built[testmessages_pb.InnerView], model_core.NoopReferenceMetadata]) (model_core.PatchedMessage[*testmessages_pb.OuterBuilder, model_core.NoopReferenceMetadata], error) {
	return spill.Build(
		st.t.Context(),
		st.options,
		model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](
			(&testmessages_pb.OuterBuilder{}).SetName(strings.Repeat("n", nameSizeBytes)),
		),
		spill.NewField((*testmessages_pb.OuterBuilder).SetA, a),
		spill.NewField((*testmessages_pb.OuterBuilder).SetB, b),
		spill.NewField((*testmessages_pb.OuterBuilder).SetC, c),
	)
}

// toView stores a message in an object, and reads it back.
func (st *spillTester) toView(m model_core.PatchedMessage[*testmessages_pb.OuterBuilder, model_core.NoopReferenceMetadata]) model_core.Message[testmessages_pb.OuterView, object.LocalReference] {
	createdObject := util.Must(model_core.MarshalAndEncodeDeterministic(
		model_core.NewPatchedMessage[protorecord.PayloadBuilder](m.Message, m.Patcher),
		st.options.ReferenceFormat,
		st.options.Encoder,
	))
	capturedObject := util.Must(createdObject.Value.Capture(st.t.Context(), st.store))
	return util.Must(st.reader.ReadObject(st.t.Context(), model_core.CopyDecodable(createdObject, capturedObject.LocalReference)))
}

// getData returns the data of a field, using spill.Get().
func (st *spillTester) getData(outer model_core.Message[testmessages_pb.OuterView, object.LocalReference], getField func(testmessages_pb.OuterView) model_core_spill_pb.SpillableView[testmessages_pb.OuterView, testmessages_pb.InnerView]) []byte {
	inner, err := spill.Get(st.t.Context(), st.reader, outer, getField)
	require.NoError(st.t, err)
	require.True(st.t, inner.Message.IsSet())
	return inner.Message.GetData()
}

// Locations of the value of a field. The type of these constants is
// not exported, which is why requireLocations() is generic.
var (
	notSet  = model_core_spill_pb.Spillable_Location_not_set_case
	inline  = model_core_spill_pb.Spillable_Inline_case
	spilled = model_core_spill_pb.Spillable_Spilled_case
)

// requireLocations checks which fields of a message are stored inline
// and which are spilled.
func requireLocations[TLocation comparable](t *testing.T, outer testmessages_pb.OuterView, a, b, c TLocation) {
	require.Equal(
		t,
		[]any{a, b, c},
		[]any{outer.GetA().WhichLocation(), outer.GetB().WhichLocation(), outer.GetC().WhichLocation()},
	)
}

func TestBuild(t *testing.T) {
	data := func(sizeBytes int) []byte {
		return bytes.Repeat([]byte("x"), sizeBytes)
	}
	unset := model_core.PatchedMessage[protorecord.Built[testmessages_pb.InnerView], model_core.NoopReferenceMetadata]{}

	t.Run("AllInline", func(t *testing.T) {
		// If the message is smaller than the minimum size, all
		// fields should be stored inline, and no spill objects
		// should be created.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(100, false), st.newInner(200, false), st.newInner(300, false))
		require.NoError(t, err)
		outer := st.toView(m)
		require.Len(t, st.store.objects, 1)
		requireLocations(t, outer.Message, inline, inline, inline)
		require.Equal(t, data(200), st.getData(outer, testmessages_pb.OuterView.GetB))
		require.Equal(t, "nnnnn", outer.Message.GetName())
	})

	t.Run("SpillAll", func(t *testing.T) {
		// If the message is at least the minimum size, all
		// fields should be spilled. As they can't be split into
		// spill objects that are each at least the minimum size,
		// they should be stored in a single spill object. The
		// spill object should not contain the fields that aren't
		// spillable.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(400, false), st.newInner(500, false), st.newInner(300, false))
		require.NoError(t, err)
		outer := st.toView(m)
		require.Len(t, st.store.objects, 2)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
		require.Equal(t, 1, outer.OutgoingReferences.GetDegree())
		require.Equal(t, data(400), st.getData(outer, testmessages_pb.OuterView.GetA))
		require.Equal(t, data(500), st.getData(outer, testmessages_pb.OuterView.GetB))
		require.Equal(t, data(300), st.getData(outer, testmessages_pb.OuterView.GetC))

		spillObject := util.Must(model_parser.Dereference(t.Context(), st.reader, model_core.Nested(outer, outer.Message.GetB().GetSpilled())))
		requireLocations(t, spillObject.Message, inline, inline, inline)
		require.Empty(t, spillObject.Message.GetName())
	})

	t.Run("Unset", func(t *testing.T) {
		// Fields without a value should be left unset, both
		// when everything is stored inline and when fields are
		// spilled.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(1100, false), unset, st.newInner(100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, notSet, spilled)
		inner, err := spill.Get(t.Context(), st.reader, outer, testmessages_pb.OuterView.GetB)
		require.NoError(t, err)
		require.False(t, inner.Message.IsSet())
	})

	t.Run("SpilledFieldsTooSmall", func(t *testing.T) {
		// The message is at least the minimum size, but only
		// due to fields that aren't spillable. Spilling the
		// other fields would create a spill object that is
		// smaller than the minimum size, which is not needed
		// for the message to fit.
		st := newSpillTester(t)
		m, err := st.build(1100, st.newInner(100, false), st.newInner(200, false), st.newInner(300, false))
		require.NoError(t, err)
		outer := st.toView(m)
		require.Len(t, st.store.objects, 1)
		requireLocations(t, outer.Message, inline, inline, inline)
	})

	t.Run("TinyFields", func(t *testing.T) {
		// Fields whose values are no larger than a reference to
		// a spill object should always be stored inline, as
		// spilling them would only make the message larger. This
		// is the case even if all other fields are spilled.
		st := newSpillTester(t)
		m, err := st.build(1850, st.newInner(100, false), st.newInner(5, false), st.newInner(100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, inline, spilled)
		require.Equal(t, data(5), st.getData(outer, testmessages_pb.OuterView.GetB))
	})

	t.Run("SpilledFieldsTooSmallButNeeded", func(t *testing.T) {
		// If the message is at least twice the minimum size,
		// fields should be spilled, even if the resulting spill
		// object is smaller than the minimum size.
		st := newSpillTester(t)
		m, err := st.build(1850, st.newInner(100, false), st.newInner(100, false), st.newInner(100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		require.Len(t, st.store.objects, 2)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
	})

	t.Run("PreferLowerHeight", func(t *testing.T) {
		// Field A refers to an object, giving it the greatest
		// height. Storing only field A inline makes the
		// message smaller than the minimum size, meaning that
		// fields B and C should be spilled, as that keeps the
		// height of the message unchanged.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(200, true), st.newInner(1100, false), st.newInner(100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, inline, spilled, spilled)
		require.Equal(t, data(200), st.getData(outer, testmessages_pb.OuterView.GetA))
		require.Equal(t, data(1100), st.getData(outer, testmessages_pb.OuterView.GetB))
	})

	t.Run("LowerHeightTooSmall", func(t *testing.T) {
		// Storing only field A inline would make the message
		// smaller than the minimum size. However, fields B and
		// C are too small to be spilled separately. All fields
		// should thus be spilled.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(1000, true), st.newInner(100, false), st.newInner(200, false))
		require.NoError(t, err)
		outer := st.toView(m)
		require.Len(t, st.store.objects, 3)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
	})

	t.Run("HeightIncreasesAnyway", func(t *testing.T) {
		// Storing only field A inline leaves the message at
		// least the minimum size, meaning that all fields
		// should be spilled. Field A should be placed in a spill
		// object of its own. Field C should be placed in the
		// spill object of field B, as it is smaller than the
		// minimum size.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(1100, true), st.newInner(1100, false), st.newInner(100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
		require.Equal(t, 2, outer.OutgoingReferences.GetDegree())
		require.Equal(t, util.Must(model_core.GetIndexFromReference(outer.Message.GetB().GetSpilled().GetReference())), util.Must(model_core.GetIndexFromReference(outer.Message.GetC().GetSpilled().GetReference())))
		require.Equal(t, data(1100), st.getData(outer, testmessages_pb.OuterView.GetA))
		require.Equal(t, data(100), st.getData(outer, testmessages_pb.OuterView.GetC))
	})

	t.Run("CutsByFieldNumber", func(t *testing.T) {
		// Cuts are attempted at field numbers in the order in
		// which bits.Reverse() enumerates them. The cut before
		// field C (4) is attempted before the one before field B
		// (3). The former leaves both spill objects at least the
		// minimum size, while the latter would leave field B in
		// a spill object that is too small.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(1100, false), st.newInner(200, false), st.newInner(1100, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
		require.Equal(t, 2, outer.OutgoingReferences.GetDegree())
		require.Equal(t, util.Must(model_core.GetIndexFromReference(outer.Message.GetA().GetSpilled().GetReference())), util.Must(model_core.GetIndexFromReference(outer.Message.GetB().GetSpilled().GetReference())))
		require.Equal(t, data(200), st.getData(outer, testmessages_pb.OuterView.GetB))
		require.Equal(t, data(1100), st.getData(outer, testmessages_pb.OuterView.GetC))
	})

	t.Run("StableCuts", func(t *testing.T) {
		// Changing the size of field A should not affect the
		// spill object containing field C, even though field A
		// is at least the minimum size in one case, and smaller
		// than it in the other.
		st := newSpillTester(t)
		spillObjectOfC := func(aSizeBytes int) object.LocalReference {
			outer := st.toView(util.Must(st.build(5, st.newInner(aSizeBytes, false), st.newInner(200, false), st.newInner(1100, false))))
			require.Equal(t, 2, outer.OutgoingReferences.GetDegree())
			return outer.OutgoingReferences.GetOutgoingReference(util.Must(model_core.GetIndexFromReference(outer.Message.GetC().GetSpilled().GetReference())))
		}
		require.Equal(t, spillObjectOfC(900), spillObjectOfC(1100))
	})

	t.Run("LargeSpillObject", func(t *testing.T) {
		// Fields A and B together are at least the minimum
		// size, but field C isn't. As no cut leaves both spill
		// objects at least the minimum size, all fields are
		// placed in a single spill object, even though it is
		// more than twice the minimum size.
		st := newSpillTester(t)
		m, err := st.build(5, st.newInner(500, false), st.newInner(1400, false), st.newInner(300, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
		require.Equal(t, 1, outer.OutgoingReferences.GetDegree())
		require.Equal(t, data(300), st.getData(outer, testmessages_pb.OuterView.GetC))
	})

	t.Run("FieldOrder", func(t *testing.T) {
		// Fields are sorted by field number, meaning that the
		// order in which they are provided should not affect
		// the result. Use sizes that cause the fields to be
		// placed in multiple spill objects.
		st := newSpillTester(t)
		inOrder := st.toView(util.Must(st.build(5, st.newInner(1100, false), st.newInner(1100, false), st.newInner(1100, false))))
		reversed := st.toView(util.Must(spill.Build(
			t.Context(),
			st.options,
			model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](
				(&testmessages_pb.OuterBuilder{}).SetName("nnnnn"),
			),
			spill.NewField((*testmessages_pb.OuterBuilder).SetC, st.newInner(1100, false)),
			spill.NewField((*testmessages_pb.OuterBuilder).SetB, st.newInner(1100, false)),
			spill.NewField((*testmessages_pb.OuterBuilder).SetA, st.newInner(1100, false)),
		)))
		require.Equal(t, 3, inOrder.OutgoingReferences.GetDegree())
		require.Equal(t, inOrder.Message.Raw(), reversed.Message.Raw())
		require.Equal(t, inOrder.OutgoingReferences, reversed.OutgoingReferences)
	})

	t.Run("DuplicateField", func(t *testing.T) {
		// Providing the same field multiple times is a
		// programming error. This is only detected if the
		// message is at least the minimum size, as field
		// numbers are not computed otherwise. As the second
		// value overwrites the first, it must be large enough
		// by itself.
		st := newSpillTester(t)
		require.PanicsWithValue(t, "field 2 is provided multiple times", func() {
			spill.Build(
				t.Context(),
				st.options,
				model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](&testmessages_pb.OuterBuilder{}),
				spill.NewField((*testmessages_pb.OuterBuilder).SetA, st.newInner(1100, false)),
				spill.NewField((*testmessages_pb.OuterBuilder).SetA, st.newInner(1200, false)),
			)
		})
	})

	t.Run("MessageTooLarge", func(t *testing.T) {
		// Fields that aren't spillable may cause the message to
		// be at least twice the minimum size. Spillable fields should be
		// spilled, but the message should be returned anyway.
		st := newSpillTester(t)
		m, err := st.build(2100, st.newInner(100, false), st.newInner(200, false), st.newInner(300, false))
		require.NoError(t, err)
		outer := st.toView(m)
		requireLocations(t, outer.Message, spilled, spilled, spilled)
	})
}

func TestSpillableNotDirectlyEmbeddable(t *testing.T) {
	// Spillable fields can't be copied into other fields on their
	// own, as a spilled value would then be read from the wrong
	// field of the spill object.
	_, ok := any(model_core_spill_pb.SpillableView[testmessages_pb.OuterView, testmessages_pb.InnerView]{}).(protorecord.Embeddable)
	require.False(t, ok)
	_, ok = any(testmessages_pb.OuterView{}).(protorecord.Embeddable)
	require.True(t, ok)
}

func TestGet(t *testing.T) {
	t.Run("NotInlineInSpillObject", func(t *testing.T) {
		// Spill objects must store spilled fields inline, as
		// they never refer to other spill objects.
		st := newSpillTester(t)
		spillObject := util.Must(model_core.MarshalAndEncodeDeterministic(
			model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata, protorecord.PayloadBuilder]((&testmessages_pb.OuterBuilder{}).SetName("spill object")),
			st.options.ReferenceFormat,
			st.options.Encoder,
		))
		patcher := model_core.NewReferencePatcher[model_core.NoopReferenceMetadata]()
		reference := util.Must(patcher.CaptureAndAddDecodableReference(t.Context(), spillObject, st.store))
		outer := st.toView(model_core.NewPatchedMessage(
			(&testmessages_pb.OuterBuilder{}).SetA(
				(&model_core_spill_pb.SpillableBuilder[testmessages_pb.OuterView, testmessages_pb.InnerView]{}).
					SetSpilled(reference.Build()).
					Build(),
			),
			patcher,
		))
		_, err := spill.Get(t.Context(), st.reader, outer, testmessages_pb.OuterView.GetA)
		require.EqualError(t, err, "field is not stored inline in the spill object it refers to")
	})
}
