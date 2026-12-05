package executewithstorage_test

import (
	"context"
	"crypto/ecdh"
	"iter"
	"testing"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/executewithstorage"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	encryptedaction_pb "bonanza.build/pkg/proto/encryptedaction"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"
	model_executewithstorage_pb "bonanza.build/pkg/proto/model/executewithstorage"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	"bonanza.build/pkg/remoteexecution"
	"bonanza.build/pkg/remoteworker"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// loopbackClient is a remote execution client that directly invokes a
// remote worker executor, so that the payloads sent by clients can be
// tested against the ones expected by workers.
type loopbackClient struct {
	executor remoteworker.Executor[[]byte, []byte, []byte]
}

func (c loopbackClient) RunAction(ctx context.Context, platformECDHPublicKey *ecdh.PublicKey, action []byte, actionAdditionalData *encryptedaction_pb.Action_AdditionalData, resultOut *[]byte, errOut *error) iter.Seq[remoteexecution.ExecutionUpdate[[]byte]] {
	return func(yield func(remoteexecution.ExecutionUpdate[[]byte]) bool) {
		events := make(chan []byte)
		done := make(chan struct{})
		go func() {
			defer close(done)
			*resultOut, _, _, *errOut = c.executor.Execute(ctx, action, time.Minute, events)
			close(events)
		}()
		for event := range events {
			yield(remoteexecution.ExecutionUpdate[[]byte]{
				Stage:    remoteexecution.ExecutionStageExecuting,
				Event:    event,
				HasEvent: true,
			})
		}
		<-done
	}
}

// fakeExecutor records the action it receives, and reports a single
// execution event and result.
type fakeExecutor struct {
	action          *executewithstorage.NamespacedAction
	eventReference  model_core.Decodable[object.LocalReference]
	resultReference model_core.Decodable[object.LocalReference]
}

func (fakeExecutor) CheckReadiness(ctx context.Context) error {
	return nil
}

func (e *fakeExecutor) Execute(ctx context.Context, action *executewithstorage.NamespacedAction, executionTimeout time.Duration, executionEvents chan<- *model_core.Decodable[object.LocalReference]) (*model_core.Decodable[object.LocalReference], time.Duration, remoteworker_pb.CurrentState_Completed_Result, error) {
	e.action = action
	executionEvents <- &e.eventReference
	return &e.resultReference, 3 * time.Second, remoteworker_pb.CurrentState_Completed_SUCCEEDED, nil
}

func TestRoundTrip(t *testing.T) {
	// Actions, execution events and results should be transmitted
	// from clients to workers and back without any loss.
	namespace := object.Namespace{
		InstanceName:    util.Must(object.NewInstanceName("hello")),
		ReferenceFormat: object.SHA256V1ReferenceFormat,
	}
	newReference := func(hash, decodingParameters string) model_core.Decodable[object.LocalReference] {
		return util.Must(model_core.NewDecodable(object.MustNewSHA256V1LocalReference(hash, 123, 0, 0, 0), []byte(decodingParameters)))
	}
	executor := &fakeExecutor{
		eventReference:  newReference("2222222222222222222222222222222222222222222222222222222222222222", "event"),
		resultReference: newReference("3333333333333333333333333333333333333333333333333333333333333333", "result"),
	}
	client := executewithstorage.NewClient(
		remoteexecution.NewProtoClient[*model_executewithstorage_pb.ActionBuilder, model_executewithstorage_pb.EventView, model_executewithstorage_pb.ResultView](
			loopbackClient{
				executor: remoteworker.NewProtoExecutor(executewithstorage.NewExecutor(executor)),
			},
			(model_executewithstorage_pb.ActionView{}).Type(),
		),
	)

	actionReference := newReference("1111111111111111111111111111111111111111111111111111111111111111", "action")
	encoders := model_core.MustBuildRepeatedMessage[model_encoding_pb.BinaryEncoderView](
		(&model_encoding_pb.BinaryEncoderBuilder{}).SetZstdCompressing((&wellknown.EmptyBuilder{}).Build()),
	)
	var resultReference *model_core.Decodable[object.LocalReference]
	var err error
	var eventReferences []*model_core.Decodable[object.LocalReference]
	for update := range client.RunAction(
		context.Background(),
		nil,
		&executewithstorage.NamespacedAction{
			Namespace: namespace,
			Action: executewithstorage.Action[object.LocalReference]{
				Reference: &actionReference,
				Encoders:  encoders,
				Type:      util.Must(protorecord.NewKey(messagetype_pb.NewType("foo", messagetype_pb.NewMessage("Action")))),
			},
		},
		nil,
		&resultReference,
		&err,
	) {
		require.True(t, update.HasEvent)
		eventReferences = append(eventReferences, update.Event)
	}
	require.NoError(t, err)

	require.Equal(t, namespace, executor.action.Namespace)
	require.Equal(t, &actionReference, executor.action.Reference)
	require.Equal(t, "foo.Action", executor.action.Type.View().String())
	require.Equal(t, 1, executor.action.Encoders.Len())
	require.Equal(t, encoders.At(0).Raw(), executor.action.Encoders.At(0).Raw())
	require.Equal(t, []*model_core.Decodable[object.LocalReference]{&executor.eventReference}, eventReferences)
	require.Equal(t, &executor.resultReference, resultReference)
}

func TestMisroutedAction(t *testing.T) {
	// Workers should reject actions of a type that they don't
	// support.
	executor := remoteworker.NewProtoExecutor(executewithstorage.NewExecutor(&fakeExecutor{}))
	action := model_core.PackAny(messagetype_pb.NewType("foo", messagetype_pb.NewMessage("OtherAction")), &model_executewithstorage_pb.ActionBuilder{})
	_, _, _, err := executor.Execute(context.Background(), action.Raw(), time.Minute, make(chan []byte))
	testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Action is of type \"foo.OtherAction\", while \"bonanza.model.executewithstorage.Action\" was expected"), err)
}
