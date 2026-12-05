package remoteexecution

import (
	"context"
	"crypto/ecdh"
	"iter"

	"bonanza.build/pkg/encoding/protorecord"
	model_format "bonanza.build/pkg/model/format"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	encryptedaction_pb "bonanza.build/pkg/proto/encryptedaction"
	model_core_pb "bonanza.build/pkg/proto/model/core"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
)

type protoClient[
	TAction protorecord.PayloadBuilder,
	TEvent model_format.ViewParser[TEvent],
	TResult model_format.ViewParser[TResult],
] struct {
	Client[[]byte, []byte, []byte]
	actionMessageType protorecord.Built[messagetype_pb.TypeView]
}

// NewProtoClient creates a decorator for Client that assumes that all
// payloads (action, execution events and result) are messages stored in
// the record layout. Actions are provided in the form of builders,
// while execution events and results are returned in the form of
// views.
//
// Actions are wrapped in a bonanza.model.core.TopLevelAny, so that the
// worker can reliably reject actions that are not the right type for
// that kind of worker.
func NewProtoClient[
	TAction protorecord.PayloadBuilder,
	TEvent model_format.ViewParser[TEvent],
	TResult model_format.ViewParser[TResult],
](base Client[[]byte, []byte, []byte], actionMessageType protorecord.Built[messagetype_pb.TypeView]) Client[TAction, TEvent, TResult] {
	return &protoClient[TAction, TEvent, TResult]{
		Client:            base,
		actionMessageType: actionMessageType,
	}
}

func (c *protoClient[TAction, TEvent, TResult]) RunAction(ctx context.Context, platformECDHPublicKey *ecdh.PublicKey, action TAction, actionAdditionalData *encryptedaction_pb.Action_AdditionalData, resultOut *TResult, errOut *error) iter.Seq[ExecutionUpdate[TEvent]] {
	actionData, err := protorecord.Marshal((&model_core_pb.TopLevelAnyBuilder{}).
		SetFormat(model_format.NewProtoFormat(c.actionMessageType).Built()).
		SetValue(protorecord.BuildPayload[[]byte](action)).Build())
	if err != nil {
		return func(yield func(ExecutionUpdate[TEvent]) bool) {
			*errOut = util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to marshal action")
		}
	}

	var resultData []byte
	var baseErr error
	ctxWithCancel, cancel := context.WithCancel(ctx)
	baseEvents := c.Client.RunAction(ctxWithCancel, platformECDHPublicKey, actionData, actionAdditionalData, &resultData, &baseErr)
	return func(yield func(ExecutionUpdate[TEvent]) bool) {
		defer cancel()

		// Parse execution events.
		for baseUpdate := range baseEvents {
			update, err := MapExecutionUpdateEvent(baseUpdate, func(eventData []byte) (TEvent, error) {
				// Payloads exchanged through the remote
				// execution protocol don't have any
				// outgoing references.
				event, err := model_format.NewProto[TEvent]().Unmarshal(eventData, 0)
				if err != nil {
					return event, util.StatusWrapWithCode(err, codes.Internal, "Failed to parse event")
				}
				return event, nil
			})
			if err != nil {
				*errOut = err
				return
			}
			if !yield(update) {
				break
			}
		}
		if baseErr != nil {
			*errOut = baseErr
			return
		}

		// Parse result.
		result, err := model_format.NewProto[TResult]().Unmarshal(resultData, 0)
		if err != nil {
			*errOut = util.StatusWrapWithCode(err, codes.Internal, "Failed to parse result")
			return
		}
		*resultOut = result
		*errOut = nil
	}
}
