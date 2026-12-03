package evaluation_test

import (
	"bytes"
	"context"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_parser "bonanza.build/pkg/model/parser"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// graphletTestStore captures objects that are created while building
// graphlets, and allows them to be read back.
type graphletTestStore struct {
	objects map[object.LocalReference]*object.Contents
}

func (s *graphletTestStore) CaptureCreatedObject(ctx context.Context, createdObject model_core.CreatedObject[model_core.NoopReferenceMetadata]) (model_core.NoopReferenceMetadata, error) {
	s.objects[createdObject.Contents.GetLocalReference()] = createdObject.Contents
	return model_core.NoopReferenceMetadata{}, nil
}

func (s *graphletTestStore) ReadObject(ctx context.Context, reference object.LocalReference) (model_core.Message[[]byte, object.LocalReference], error) {
	contents, ok := s.objects[reference]
	if !ok {
		return model_core.Message[[]byte, object.LocalReference]{}, status.Error(codes.NotFound, "Object not found")
	}
	return model_core.NewRawMessage(contents), nil
}

func TestGraphletGetEvaluation(t *testing.T) {
	encoder := util.Must(model_encoding.NewEncryptingDeterministicBinaryEncoder(make([]byte, 32), nil))
	store := &graphletTestStore{objects: map[object.LocalReference]*object.Contents{}}
	spillOptions := spill.Options[model_core.NoopReferenceMetadata]{
		Capturer:         store,
		Encoder:          encoder,
		ReferenceFormat:  object.SHA256V1ReferenceFormat,
		MinimumSizeBytes: 1024,
	}
	graphletReader := model_parser.NewParsedObjectReader(
		store,
		model_parser.NewChainedObjectParser(
			model_parser.NewEncodedObjectParser[object.LocalReference](encoder),
			model_parser.NewProtoObjectParser[object.LocalReference, model_evaluation_pb.GraphletView](),
		),
	)
	// buildGraphlet builds a graphlet containing an evaluation,
	// stores it in an object, and reads it back.
	buildGraphlet := func(t *testing.T, value []byte) model_core.Message[model_evaluation_pb.GraphletView, object.LocalReference] {
		evaluation := (&model_evaluation_pb.EvaluationBuilder{}).
			SetValue((&model_core_pb.OpaqueBuilder{}).
				SetValue(value).
				SetReferences((&model_core_pb.ReferenceSetBuilder{}).Build()).
				Build()).
			Build()
		graphlet, err := spill.Build(
			t.Context(),
			spillOptions,
			model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](&model_evaluation_pb.GraphletBuilder{}),
			spill.NewField((*model_evaluation_pb.GraphletBuilder).SetEvaluation, model_core.NewSimplePatchedMessage[model_core.NoopReferenceMetadata](evaluation)),
			spill.NewListField(
				(*model_evaluation_pb.GraphletBuilder).SetDependencyEvaluations,
				model_core.PatchedMessage[protorecord.Built[protorecord.RepeatedMessage[model_evaluation_pb.EvaluationsView]], model_core.NoopReferenceMetadata]{},
			),
		)
		require.NoError(t, err)

		createdObject := util.Must(model_core.MarshalAndEncodeDeterministic(
			model_core.NewPatchedMessage[protorecord.PayloadBuilder](graphlet.Message, graphlet.Patcher),
			spillOptions.ReferenceFormat,
			spillOptions.Encoder,
		))
		capturedObject := util.Must(createdObject.Value.Capture(t.Context(), store))
		return util.Must(graphletReader.ReadObject(t.Context(), model_core.CopyDecodable(createdObject, capturedObject.LocalReference)))
	}

	t.Run("Inline", func(t *testing.T) {
		// If the graphlet is small, the evaluation should be
		// stored inline.
		value := bytes.Repeat([]byte("value"), 100)
		graphlet := buildGraphlet(t, value)
		require.Equal(t, model_core_spill_pb.Spillable_Inline_case, graphlet.Message.GetEvaluation().WhichLocation())
		require.False(t, graphlet.Message.GetDependencyEvaluations().IsSet())
		evaluation, err := model_evaluation.GraphletGetEvaluation(t.Context(), graphletReader, graphlet)
		require.NoError(t, err)
		require.Equal(t, value, evaluation.Message.GetValue().GetValue())
	})

	t.Run("Spilled", func(t *testing.T) {
		// If the graphlet is at least the minimum size, the
		// evaluation should be stored in a spill object of type
		// Graphlet, from which it can be read transparently.
		value := bytes.Repeat([]byte("value"), 300)
		graphlet := buildGraphlet(t, value)
		require.Equal(t, model_core_spill_pb.Spillable_Spilled_case, graphlet.Message.GetEvaluation().WhichLocation())
		evaluation, err := model_evaluation.GraphletGetEvaluation(t.Context(), graphletReader, graphlet)
		require.NoError(t, err)
		require.Equal(t, value, evaluation.Message.GetValue().GetValue())
	})

	t.Run("NoEvaluation", func(t *testing.T) {
		graphlet := model_core.NewSimpleMessage[object.LocalReference](model_evaluation_pb.GraphletView{})
		_, err := model_evaluation.GraphletGetEvaluation(t.Context(), graphletReader, graphlet)
		require.Equal(t, status.Error(codes.InvalidArgument, "Graphlet node has no evaluation"), err)
	})
}
