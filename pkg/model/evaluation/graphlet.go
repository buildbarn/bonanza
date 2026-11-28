package evaluation

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	model_parser "bonanza.build/pkg/model/parser"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GraphletGetEvaluation obtains the evaluation contained in or referenced by a graphlet view.
func GraphletGetEvaluation[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, model_evaluation_pb.EvaluationView],
	graphlet model_core.Message[model_evaluation_pb.GraphletView, TReference],
) (model_core.Message[model_evaluation_pb.EvaluationView, TReference], error) {
	switch graphlet.Message.WhichEvaluation() {
	case model_evaluation_pb.Graphlet_EvaluationExternal_case:
		return model_parser.Dereference(ctx, reader, model_core.Nested(graphlet, graphlet.Message.GetEvaluationExternal()))
	case model_evaluation_pb.Graphlet_EvaluationInline_case:
		return model_core.Nested(graphlet, graphlet.Message.GetEvaluationInline()), nil
	default:
		return model_core.Message[model_evaluation_pb.EvaluationView, TReference]{}, status.Error(codes.InvalidArgument, "Graphlet node has no evaluation")
	}
}
