package remoteworker

import (
	"context"
	"encoding"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	model_format "bonanza.build/pkg/model/format"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"

	"github.com/buildbarn/bb-storage/pkg/util"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type protoExecutor[
	TAction any,
	TEvent encoding.BinaryMarshaler,
	TResult encoding.BinaryMarshaler,
	TActionPtr model_format.ViewParser[TAction],
] struct {
	Executor[TAction, TEvent, TResult]
}

// NewProtoExecutor creates a decorator for Executor that assumes that
// all payloads of an action (i.e., its action, execution event and
// completion event message) are messages stored in the record layout.
// Actions are provided to the base executor in the form of views, while
// execution events and results are returned in marshalable form (e.g.,
// builders).
//
// Actions are expected to be wrapped in a
// bonanza.model.core.TopLevelAny, so that incorrectly routed requests
// can be denied reliably.
func NewProtoExecutor[
	TAction any,
	TEvent encoding.BinaryMarshaler,
	TResult encoding.BinaryMarshaler,
	TActionPtr model_format.ViewParser[TAction],
](
	base Executor[TAction, TEvent, TResult],
) Executor[[]byte, []byte, []byte] {
	return &protoExecutor[TAction, TEvent, TResult, TActionPtr]{
		Executor: base,
	}
}

func (e *protoExecutor[TAction, TEvent, TResult, TActionPtr]) Execute(ctx context.Context, action []byte, executionTimeout time.Duration, executionEvents chan<- []byte) ([]byte, time.Duration, remoteworker_pb.CurrentState_Completed_Result, error) {
	// Payloads exchanged through the remote execution protocol don't
	// have any outgoing references.
	actionAny, err := protorecord.Parse[model_core_pb.TopLevelAnyView](action, 0)
	if err != nil {
		return nil, 0, 0, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse action")
	}
	if actionType, expectedType := model_format.NewFormatFromView(actionAny.GetFormat()), model_format.NewProtoFormat(model_format.TypeName(TActionPtr(new(TAction)).Type())); actionType != expectedType {
		return nil, 0, 0, status.Errorf(codes.InvalidArgument, "Action is of type %#v, while %#v was expected", actionType.View().GetProto().GetName(), expectedType.View().GetProto().GetName())
	}
	actionMessage, err := model_format.NewProto[TAction, TActionPtr]().Unmarshal(actionAny.GetValue(), 0)
	if err != nil {
		return nil, 0, 0, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse action")
	}

	// Invoke the base executor. Marshal any execution events that
	// are generated during execution.
	var completedEvent TResult
	var virtualExecutionDuration time.Duration
	var result remoteworker_pb.CurrentState_Completed_Result
	executionEventMessages := make(chan TEvent, 1)
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() error {
		gotError := false
		for executionEventMessage := range executionEventMessages {
			if !gotError {
				if executionEvent, err := executionEventMessage.MarshalBinary(); err == nil {
					executionEvents <- executionEvent
				} else {
					// Stop processing any further
					// execution events and propagate
					// the error to the caller.
					gotError = true
					group.Go(func() error {
						return util.StatusWrapWithCode(err, codes.Internal, "Failed to marshal execution event")
					})
				}
			}
		}
		return nil
	})
	group.Go(func() (err error) {
		completedEvent, virtualExecutionDuration, result, err = e.Executor.Execute(groupCtx, actionMessage, executionTimeout, executionEventMessages)
		close(executionEventMessages)
		return err
	})
	if err := group.Wait(); err != nil {
		return nil, 0, 0, err
	}

	// Marshal the completion event.
	marshaledCompletedEvent, err := completedEvent.MarshalBinary()
	if err != nil {
		return nil, 0, 0, util.StatusWrapWithCode(err, codes.Internal, "Failed to marshal result")
	}
	return marshaledCompletedEvent, virtualExecutionDuration, result, nil
}
