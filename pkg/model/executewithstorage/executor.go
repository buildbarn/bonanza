package executewithstorage

import (
	"context"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_executewithstorage_pb "bonanza.build/pkg/proto/model/executewithstorage"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	"bonanza.build/pkg/remoteworker"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
)

type executor struct {
	remoteworker.Executor[*NamespacedAction, *model_core.Decodable[object.LocalReference], *model_core.Decodable[object.LocalReference]]
}

// NewExecutor creates a decorator for the remote worker executor that
// makes it simpler to run actions on workers that make use of the
// "executewithstorage" protocol (i.e., workers that rely on actions,
// execution events, and results to be backed by object storage).
//
// The advantage of using this decorator is that the caller can use
// native types for decodable references, as opposed to sending and
// receiving their Protobuf message equivalents. Executors may provide
// nil execution event and result references to indicate that these
// messages are empty.
func NewExecutor(
	base remoteworker.Executor[*NamespacedAction, *model_core.Decodable[object.LocalReference], *model_core.Decodable[object.LocalReference]],
) remoteworker.Executor[model_executewithstorage_pb.ActionView, *model_executewithstorage_pb.EventBuilder, *model_executewithstorage_pb.ResultBuilder] {
	return &executor{
		Executor: base,
	}
}

func (e *executor) Execute(ctx context.Context, action model_executewithstorage_pb.ActionView, executionTimeout time.Duration, executionEventMessages chan<- *model_executewithstorage_pb.EventBuilder) (*model_executewithstorage_pb.ResultBuilder, time.Duration, remoteworker_pb.CurrentState_Completed_Result, error) {
	namespace, err := object.NewNamespaceFromView(action.GetNamespace())
	if err != nil {
		return nil, 0, 0, util.StatusWrap(err, "Invalid namespace")
	}

	actionReference, err := model_core.NewOptionalDecodableLocalReferenceFromWeak(
		namespace.ReferenceFormat,
		action.GetActionReference(),
	)
	if err != nil {
		return nil, 0, 0, util.StatusWrap(err, "Invalid action reference")
	}
	actionType, err := protorecord.NewKeyFromView(action.GetActionType())
	if err != nil {
		return nil, 0, 0, util.StatusWrapWithCode(err, codes.InvalidArgument, "Invalid action type")
	}

	executionEvents := make(chan *model_core.Decodable[object.LocalReference], 1)
	storedAllExecutionEvents := make(chan struct{})
	go func() {
		for executionEvent := range executionEvents {
			executionEventMessages <- (&model_executewithstorage_pb.EventBuilder{}).
				SetEventReference(model_core.OptionalDecodableLocalReferenceToWeakBuilder(executionEvent).Build())
		}
		close(storedAllExecutionEvents)
	}()

	resultReference, virtualExecutionDuration, resultCode, err := e.Executor.Execute(
		ctx,
		&NamespacedAction{
			Namespace: namespace,
			Action: Action[object.LocalReference]{
				Reference: actionReference,
				Encoders:  action.GetActionEncoders(),
				Type:      actionType,
			},
		},
		executionTimeout,
		executionEvents,
	)

	close(executionEvents)
	<-storedAllExecutionEvents

	if err != nil {
		return nil, 0, 0, err
	}
	return (&model_executewithstorage_pb.ResultBuilder{}).
		SetResultReference(model_core.OptionalDecodableLocalReferenceToWeakBuilder(resultReference).Build()), virtualExecutionDuration, resultCode, nil
}
