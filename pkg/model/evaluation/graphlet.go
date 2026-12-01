package evaluation

import (
	"context"

	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/spill"
	model_parser "bonanza.build/pkg/model/parser"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GraphletGetEvaluation obtains the evaluation contained in a graphlet.
// If the evaluation is spilled, the spill object is read using the
// provided reader of graphlets.
func GraphletGetEvaluation[TReference any](
	ctx context.Context,
	reader model_parser.MessageObjectReader[TReference, model_evaluation_pb.GraphletView],
	graphlet model_core.Message[model_evaluation_pb.GraphletView, TReference],
) (model_core.Message[model_evaluation_pb.EvaluationView, TReference], error) {
	evaluation, err := spill.Get(ctx, reader, graphlet, model_evaluation_pb.GraphletView.GetEvaluation)
	if err != nil {
		return model_core.Message[model_evaluation_pb.EvaluationView, TReference]{}, err
	}
	if !evaluation.Message.IsSet() {
		return model_core.Message[model_evaluation_pb.EvaluationView, TReference]{}, status.Error(codes.InvalidArgument, "Graphlet node has no evaluation")
	}
	return evaluation, nil
}
