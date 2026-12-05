package evaluation_test

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_core_spill_pb "bonanza.build/pkg/proto/model/core/spill"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_cache_pb "bonanza.build/pkg/proto/model/evaluation/cache"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/program"
	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"go.uber.org/mock/gomock"
)

// Unmarshalers that are provided to Environment.GetValue() to
// unmarshal values used by these tests.
var (
	uint32ValueUnmarshaler = model_core.EraseUnmarshaler(model_core.NewViewUnmarshaler[wellknown.UInt32ValueView]())
	uint64ValueUnmarshaler = model_core.EraseUnmarshaler(model_core.NewViewUnmarshaler[wellknown.UInt64ValueView]())
)

// Name of the type of keys of type google.protobuf.UInt32Value, as
// provided to Computer.IsLookup() and Computer.ComputeObject().
var uint32ValueKeyTypeName = messagetype_pb.Name(wellknown.UInt32ValueView{}.Type())

// protoValue converts a Protobuf message to a value that can be
// returned by Computer.ComputeValue().
func protoValue(m proto.Message) model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata] {
	return model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](
		protorecord.BuildPayload[protorecord.Message](toTestBuilder(m)),
	)
}

// testChunkingParameters are the chunking parameters that are used by
// RecursiveComputer in these tests.
var testChunkingParameters = util.Must(chunking.NewParameters(1<<16, 8<<16, object.SHA256V1ReferenceFormat))

func TestRecursiveComputer(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	t.Run("Fibonacci", func(t *testing.T) {
		// Example usage, where we provide a very basic
		// implementation of Computer that attempts to compute
		// the Fibonacci sequence recursively. Due to
		// memoization, this should run in polynomial time.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				// Base case: fib(0) and fib(1).
				k := decodeTestKey(key).(*wrapperspb.UInt32Value)
				if k.Value <= 1 {
					return protoValue(
						&wrapperspb.UInt64Value{
							Value: uint64(k.Value),
						},
					), nil
				}

				// Recursion: fib(n) = fib(n-2) + fib(n-1).
				v0 := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{
					Value: k.Value - 2,
				})), uint64ValueUnmarshaler)
				v1 := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{
					Value: k.Value - 1,
				})), uint64ValueUnmarshaler)
				if !v0.IsSet() || !v1.IsSet() {
					return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
				}
				return protoValue(
					&wrapperspb.UInt64Value{
						Value: v0.Message.(wellknown.UInt64ValueView).GetValue() + v1.Message.(wellknown.UInt64ValueView).GetValue(),
					},
				), nil
			}).
			AnyTimes()
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := model_encoding.NewChainedDeterministicBinaryEncoder(nil)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("f07997aa26d63ad33c8b2e6f920ae9b42c93bacb67c84ae529d065c6d572d342", 2323, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 93,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)

		objectManager.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).
			Return(model_core.NoopReferenceMetadata{}, nil).
			AnyTimes()
		objectManager.EXPECT().CaptureExistingObject(gomock.Any()).
			Return(model_core.NoopReferenceMetadata{}).
			AnyTimes()
		objectManager.EXPECT().ReferenceObject(gomock.Any()).
			DoAndReturn(func(metadataEntry model_core.MetadataEntry[model_core.ReferenceMetadata]) object.LocalReference {
				return metadataEntry.LocalReference
			}).
			AnyTimes()

		patchedEvaluations, err := recursiveComputer.GetEvaluations(
			ctx,
			[]*model_evaluation.KeyState[object.LocalReference, model_core.ReferenceMetadata]{
				keyState,
			},
		)
		require.NoError(t, err)

		// As the requested key does not depend on any keys for
		// which overrides are provided, its value is constant.
		// It should nevertheless be part of the evaluations, as
		// the caller needs to be able to obtain its value. The
		// key itself is not embedded, as the caller already
		// knows it.
		patchedEvaluations.Patcher.SortAndSetReferences()
		evaluations := patchedEvaluations
		require.Len(t, evaluations.Message, 1)
		protorecordtest.RequireEqual(t, (&model_evaluation_pb.EvaluationsBuilder{}).
			SetLeaf((&model_evaluation_pb.EvaluatedKeyBuilder{}).
				// &wrapperspb.UInt32Value{Value: 93}
				SetKeyReference([]byte{
					0xc1, 0x4a, 0x3c, 0x33, 0xd8, 0x92, 0x98, 0x82,
					0x2b, 0x3e, 0xa8, 0x56, 0xd6, 0x71, 0xc5, 0x00,
					0xac, 0xea, 0xcb, 0x56, 0x88, 0xfb, 0x91, 0xd9,
					0xcd, 0x11, 0xaa, 0xfc, 0x21, 0x0c, 0xce, 0x55,
					0x21, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
				}).
				SetGraphlet((&model_evaluation_pb.GraphletBuilder{}).
					SetEvaluation((&model_core_spill_pb.SpillableBuilder[model_evaluation_pb.GraphletView, model_evaluation_pb.EvaluationView]{}).
						SetInline((&model_evaluation_pb.EvaluationBuilder{}).
							SetValue((&model_core_pb.OpaqueBuilder{}).
								SetValue(marshalTestMessage(&wrapperspb.UInt64Value{
									Value: 12200160415121876738,
								})).Build()).Build()).
						Build()).Build()).Build()), evaluations.Message[0])
	})

	t.Run("ReportProgress", func(t *testing.T) {
		for name, reportedValue := range map[string]string{
			"NonEmpty": "Halfway there",
			// Progress messages whose fields all have
			// default values marshal to an empty byte
			// sequence.
			"Empty": "",
		} {
			t.Run(name, func(t *testing.T) {
				// Progress reported by the evaluation function should
				// be returned by GetProgress() while the key is being
				// evaluated, and be discarded afterwards.
				progressReported := make(chan struct{})
				finishEvaluation := make(chan struct{})
				computer := NewMockComputerForTesting(ctrl)
				computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
					DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
						e.ReportProgress((&wellknown.StringValueBuilder{}).SetValue(reportedValue))
						close(progressReported)
						<-finishEvaluation
						return protoValue(&wrapperspb.UInt64Value{Value: 42}), nil
					})
				computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
				objectManager := NewMockObjectManagerForTesting(ctrl)
				tagStore := NewMockBoundStoreForTesting(ctrl)
				tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
				lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
				lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
				lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()

				queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
				queues := queuesFactory.NewQueues()
				recursiveComputer := model_evaluation.NewRecursiveComputer(
					computer,
					queues,
					object.SHA256V1ReferenceFormat,
					testChunkingParameters,
					objectManager,
					tagStore,
					/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("f07997aa26d63ad33c8b2e6f920ae9b42c93bacb67c84ae529d065c6d572d342", 2323, 0, 0, 0),
					NewMockGraphletReaderForTesting(ctrl),
					lookupResultReader,
					lookupResultInitialReader,
					NewMockKeysReaderForTesting(ctrl),
					model_encoding.NewChainedDeterministicBinaryEncoder(nil),
					NewMockKeyedBinaryEncoder(ctrl),
					clock.SystemClock,
					/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
				)

				keyState, err := recursiveComputer.GetOrCreateKeyState(
					util.Must(
						marshalTestTopLevelAny(
							model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
								&wrapperspb.UInt32Value{Value: 7},
							),
						),
					),
				)
				require.NoError(t, err)

				require.NoError(
					t,
					program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
						queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)

						<-progressReported
						progress, err := recursiveComputer.GetProgress(ctx)
						require.NoError(t, err)
						// Progress messages that marshal to an
						// empty byte sequence should still be
						// sent to the client.
						marshaledProgress := util.Must(protorecord.Marshal(progress.Message.Build()))
						receivedProgress, err := protorecord.Parse[model_evaluation_pb.ProgressView](marshaledProgress, protorecord.UnknownLinkTableSize)
						require.NoError(t, err)
						require.Equal(t, 1, receivedProgress.GetOldestEvaluatingKeys().Len())
						require.NotNil(t, receivedProgress.GetOldestEvaluatingKeys().At(0).GetProgress())
						var gotProgress wrapperspb.StringValue
						require.NoError(t, unmarshalTestMessage(receivedProgress.GetOldestEvaluatingKeys().At(0).GetProgress(), &gotProgress))
						testutil.RequireEqualProto(t, &wrapperspb.StringValue{Value: reportedValue}, &gotProgress)
						progress.Discard()

						close(finishEvaluation)
						if err := recursiveComputer.WaitForEvaluation(ctx, keyState); err != nil {
							return err
						}

						progress, err = recursiveComputer.GetProgress(ctx)
						require.NoError(t, err)
						marshaledProgress = util.Must(protorecord.Marshal(progress.Message.Build()))
						progressView, err := protorecord.Parse[model_evaluation_pb.ProgressView](marshaledProgress, protorecord.UnknownLinkTableSize)
						require.NoError(t, err)
						require.True(t, progressView.GetOldestEvaluatingKeys().IsEmpty())
						progress.Discard()
						return nil
					}),
				)
			})
		}
	})

	t.Run("Cycle", func(t *testing.T) {
		// Provide a computer that does nothing more than
		// request its own value recursively. This should
		// immediately trigger cycle detection.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				v := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(decodeTestKey(key))), uint64ValueUnmarshaler)
				require.False(t, v.IsSet())
				return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
			})
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("0e847672a7a34ba848ec92f4000a9f86049e5557496cfcede0db7744bf77c12b", 8575, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 42,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		// The error should contain the cycle, starting and
		// ending with the key that depends on itself.
		err = program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
			return recursiveComputer.WaitForEvaluation(ctx, keyState)
		})
		require.Equal(t, []uint32{42, 42}, getCycleTestStackTrace(t, ctx, recursiveComputer, err))
	})

	t.Run("CycleBehindDependency", func(t *testing.T) {
		// The requested key does not take part in a cycle, but
		// depends on keys that do. Cycle detection should
		// cause the keys on the cycle to fail, as opposed to
		// picking the requested key and making no progress.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				// 100 -> 1 -> 2 -> 1.
				dependency := uint32(1)
				if decodeTestKey(key).(*wrapperspb.UInt32Value).Value == 1 {
					dependency = 2
				}
				v := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{
					Value: dependency,
				})), uint64ValueUnmarshaler)
				require.False(t, v.IsSet())
				return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
			}).
			AnyTimes()
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("0e847672a7a34ba848ec92f4000a9f86049e5557496cfcede0db7744bf77c12b", 8575, 0, 0, 0),
			NewMockGraphletReaderForTesting(ctrl),
			lookupResultReader,
			lookupResultInitialReader,
			NewMockKeysReaderForTesting(ctrl),
			NewMockDeterministicBinaryEncoder(ctrl),
			NewMockKeyedBinaryEncoder(ctrl),
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 100,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err = program.RunLocal(timeoutCtx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
			return recursiveComputer.WaitForEvaluation(ctx, keyState)
		})
		// The error should contain the cycle between keys 1
		// and 2, starting and ending with the key on the cycle
		// that the requested key depends on.
		require.Equal(t, []uint32{1, 2, 1}, getCycleTestStackTrace(t, ctx, recursiveComputer, err))
	})

	t.Run("CycleWithInterdependentBlockedKeys", func(t *testing.T) {
		// Key 1 is part of a cycle, and blocks keys 2 and 3.
		// Key 3 is also blocked on key 2. Failing key 2 should
		// not interfere with unblocking key 3.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				// 100 -> 2, 2 -> 1, 1 -> {1, 3}, 3 -> {1, 2}.
				dependencies := map[uint32][]uint32{
					100: {2},
					2:   {1},
					1:   {1, 3},
					3:   {1, 2},
				}[decodeTestKey(key).(*wrapperspb.UInt32Value).Value]
				for _, dependency := range dependencies {
					v := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{
						Value: dependency,
					})), uint64ValueUnmarshaler)
					require.False(t, v.IsSet())
				}
				return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
			}).
			AnyTimes()
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("0e847672a7a34ba848ec92f4000a9f86049e5557496cfcede0db7744bf77c12b", 8575, 0, 0, 0),
			NewMockGraphletReaderForTesting(ctrl),
			lookupResultReader,
			lookupResultInitialReader,
			NewMockKeysReaderForTesting(ctrl),
			NewMockDeterministicBinaryEncoder(ctrl),
			NewMockKeyedBinaryEncoder(ctrl),
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 100,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err = program.RunLocal(timeoutCtx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
			return recursiveComputer.WaitForEvaluation(ctx, keyState)
		})
		require.ErrorContains(t, err, "cyclic dependency detected")
	})

	t.Run("ErrorPropagation", func(t *testing.T) {
		// Have a simple function that calls a couple of levels
		// deep. At some point this will return an error, which
		// should be propagated all the way back up.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				k := decodeTestKey(key).(*wrapperspb.UInt32Value)
				if k.Value == 0 {
					return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, errors.New("reached zero")
				}

				v := e.GetValue(model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{
					Value: k.Value - 1,
				})), uint64ValueUnmarshaler)
				if !v.IsSet() {
					return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
				}
				return protoValue(
					&emptypb.Empty{},
				), nil
			}).
			Times(6)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("e5283197708f96f2368701a89fcdd72367106497f0335bd2d5f3403a826d71da", 8584, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState2, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 2,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		errCompute := program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
			return recursiveComputer.WaitForEvaluation(ctx, keyState2)
		})

		keyState0, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 0,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		keyState1, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 1,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		require.Equal(
			t,
			model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
				KeyState: keyState1,
				Err: model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
					KeyState: keyState0,
					Err:      errors.New("reached zero"),
				},
			},
			errCompute,
		)

		// A subsequent evaluation of a new key that depends on
		// a previously computed key that is already in the
		// error state should also propagate the error.
		keyState3, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 3,
						},
					),
				),
			),
		)
		require.NoError(t, err)
		require.Equal(
			t,
			model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
				KeyState: keyState2,
				Err: model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
					KeyState: keyState1,
					Err: model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
						KeyState: keyState0,
						Err:      errors.New("reached zero"),
					},
				},
			},
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState3)
			}),
		)
	})

	t.Run("CacheLookupNotFound", func(t *testing.T) {
		// For every key for which evaluation is requested, we
		// should first see a call to ResolveTag() to obtain the
		// set of expected dependencies. If this returns
		// NOT_FOUND, evaluation should be performed.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("10479a81dafa74a2f72438cbce7d472cb9e8ea3648a9a2ec3622a27620a02925", 23721, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 67,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		tagStore.EXPECT().ResolveTag(
			gomock.Any(),
			[...]byte{
				0x2e, 0xe6, 0xdd, 0xe8, 0xf7, 0xe3, 0xe5, 0x6e,
				0x93, 0xa1, 0xd0, 0x6d, 0x3e, 0x0f, 0xb7, 0x11,
				0x17, 0xf4, 0xbd, 0xdb, 0x86, 0x0b, 0xf0, 0x02,
				0x0e, 0x3a, 0x77, 0xf4, 0x9a, 0x71, 0xd7, 0xf0,
			},
		).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist"))
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				return protoValue(
					&wrapperspb.UInt64Value{Value: 42},
				), nil
			})

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
		/*
			testutil.RequireEqualProto(t, &wrapperspb.UInt64Value{
				Value: 42,
			}, value.Message)
		*/
	})

	t.Run("CacheLookupReadNotFound", func(t *testing.T) {
		// Even though we require that tags of cached results
		// resolve to complete graphs, flaky storage may always
		// cause subsequent reads to return NOT_FOUND. In such
		// cases we simply assume there's a cache miss.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("0c1c0eacebd721476e1a158da2e3ee0281c9c6fe9e8f9e2941f2a05153869b32", 48374, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 67,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		tagStore.EXPECT().ResolveTag(
			gomock.Any(),
			[...]byte{
				0x03, 0x32, 0x16, 0x38, 0x8b, 0xe0, 0xee, 0xa0,
				0xb0, 0x81, 0x4a, 0x20, 0xb5, 0xcc, 0xc2, 0x5b,
				0x2b, 0xef, 0xff, 0xd8, 0x96, 0x52, 0xb4, 0xef,
				0x24, 0xec, 0x13, 0xed, 0x78, 0xb5, 0xfd, 0xe8,
			},
		).Return(object.MustNewSHA256V1LocalReference("12271f9d66852891725166bd460656b9a2b9a5c6697a51311963ac7d5acd2d0c", 48374, 0, 0, 0), nil)
		lookupResultReader.EXPECT().ReadObject(
			gomock.Any(),
			util.Must(
				model_core.NewDecodable(
					object.MustNewSHA256V1LocalReference("12271f9d66852891725166bd460656b9a2b9a5c6697a51311963ac7d5acd2d0c", 48374, 0, 0, 0),
					[]byte{
						0x6b, 0x03, 0x75, 0xcb, 0x2c, 0x2f, 0x0b, 0xc7,
						0x38, 0x81, 0x38, 0x2d, 0x90, 0x5f, 0x56, 0x51,
					},
				),
			),
		).Return(model_core.Message[model_evaluation_cache_pb.LookupResultView, object.LocalReference]{}, status.Error(codes.NotFound, "Object does not exist"))
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				return protoValue(
					&wrapperspb.UInt64Value{Value: 42},
				), nil
			})

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
		/*
			testutil.RequireEqualProto(t, &wrapperspb.UInt64Value{
				Value: 42,
			}, value.Message)
		*/
	})

	t.Run("CacheLookupReturningUnexpectedResult", func(t *testing.T) {
		// The first cache lookup should typically contain an
		// Initial message, describing the initial set of
		// dependencies that need to be considered. If the
		// message is malformed and contains another type of
		// message, we should just ignore it.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("4466f601ba900ce4e0d606dc68dd0c35c5e976792784400514f42905d6deba6e", 64722, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 12,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		tagStore.EXPECT().ResolveTag(
			gomock.Any(),
			[...]byte{
				0x50, 0x1e, 0x86, 0x26, 0xf9, 0xef, 0xf3, 0x34,
				0xdc, 0x93, 0xb1, 0x60, 0x6d, 0xeb, 0xf8, 0xe7,
				0x0f, 0x9d, 0xf7, 0x1d, 0x37, 0xb5, 0x70, 0xb9,
				0xc5, 0x3e, 0xda, 0x5d, 0x96, 0xdb, 0x85, 0x16,
			},
		).Return(object.MustNewSHA256V1LocalReference("829d56c5c910ff51bb09192f5655cd51c02e54c3e16b00d2fde8a6b7e3d814fc", 95938, 0, 0, 0), nil)
		lookupResultReader.EXPECT().ReadObject(
			gomock.Any(),
			util.Must(
				model_core.NewDecodable(
					object.MustNewSHA256V1LocalReference("829d56c5c910ff51bb09192f5655cd51c02e54c3e16b00d2fde8a6b7e3d814fc", 95938, 0, 0, 0),
					[]byte{
						0x52, 0x30, 0x44, 0x66, 0x42, 0xcb, 0x1d, 0xab,
						0xd0, 0x53, 0x94, 0x22, 0x65, 0x58, 0x2c, 0x49,
					},
				),
			),
		).Return(lookupResultView(
			(&model_evaluation_cache_pb.LookupResultBuilder{}).
				SetMissingDependencies((&list_pb.ListBuilder[model_evaluation_pb.KeysView]{}).Build()),
		), nil)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				return protoValue(
					&wrapperspb.UInt64Value{Value: 13},
				), nil
			})

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
		/*
			testutil.RequireEqualProto(t, &wrapperspb.UInt64Value{
				Value: 13,
			}, value.Message)
		*/
	})

	t.Run("CacheLookupWithoutDependencies", func(t *testing.T) {
		// In the extremely rare case that a key has no
		// dependencies, the initial lookup result may a value
		// directly. There should be no need to call into the
		// computer, as the cached value can be used.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("2fbd13f1ee48876ec1e85961b59877c3916fb10ae23e7e1e45083feecafe1804", 57483, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(
			util.Must(
				marshalTestTopLevelAny(
					model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
						&wrapperspb.UInt32Value{
							Value: 24,
						},
					),
				),
			),
		)
		require.NoError(t, err)

		tagStore.EXPECT().ResolveTag(
			gomock.Any(),
			[...]byte{
				0xbd, 0x89, 0x99, 0x88, 0x28, 0xb5, 0xbd, 0x90,
				0x35, 0x26, 0x71, 0xed, 0x42, 0x31, 0x38, 0x41,
				0x27, 0xcf, 0x38, 0x0f, 0xf5, 0xa4, 0x25, 0x9a,
				0x28, 0xa0, 0xf8, 0x50, 0x3f, 0x50, 0xc9, 0xbb,
			},
		).Return(object.MustNewSHA256V1LocalReference("e1749fb7b82448ae6941d4f7e515818efbf781e6fe2738465bd9ce876b8d9866", 2345, 0, 0, 0), nil)
		lookupResultReader.EXPECT().ReadObject(
			gomock.Any(),
			util.Must(
				model_core.NewDecodable(
					object.MustNewSHA256V1LocalReference("e1749fb7b82448ae6941d4f7e515818efbf781e6fe2738465bd9ce876b8d9866", 2345, 0, 0, 0),
					[]byte{
						0xa5, 0x5d, 0xc9, 0x15, 0x99, 0xda, 0x96, 0x39,
						0x74, 0xd6, 0x0c, 0xfc, 0xf6, 0xb8, 0x82, 0x5b,
					},
				),
			),
		).Return(lookupResultView(
			(&model_evaluation_cache_pb.LookupResultBuilder{}).
				SetHitValue((&model_core_pb.OpaqueBuilder{}).
					SetValue(marshalTestMessage(&wrapperspb.UInt64Value{Value: 26})).Build()),
		), nil)

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
		/*
			testutil.RequireEqualProto(t, &wrapperspb.UInt64Value{
				Value: 26,
			}, value.Message)
		*/
	})

	t.Run("CacheLookupUnsortedKeys", func(t *testing.T) {
		// Lists of keys stored in cache entries are sorted by
		// key reference. Lists that are not sorted must be
		// treated as malformed. This should cause the key to be
		// evaluated, without creating KeyStates for any of the
		// keys contained in the list.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		objectManager := NewMockObjectManagerForTesting(ctrl)
		tagStore := NewMockBoundStoreForTesting(ctrl)
		graphletReader := NewMockGraphletReaderForTesting(ctrl)
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		keysReader := NewMockKeysReaderForTesting(ctrl)
		cacheDeterministicEncoder := NewMockDeterministicBinaryEncoder(ctrl)
		cacheKeyedEncoder := NewMockKeyedBinaryEncoder(ctrl)

		queuesFactory := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1)
		queues := queuesFactory.NewQueues()
		recursiveComputer := model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			objectManager,
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("bf1b2cdd5f58461827eb9285ee37dd45fea02ebc4e278f28678ea2722f590337", 57483, 0, 0, 0),
			graphletReader,
			lookupResultReader,
			lookupResultInitialReader,
			keysReader,
			cacheDeterministicEncoder,
			cacheKeyedEncoder,
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		)

		keyState, err := recursiveComputer.GetOrCreateKeyState(cacheTestKey(18))
		require.NoError(t, err)

		// Initial lookup for &wrapperspb.UInt32Value{Value: 18},
		// returning lists of keys in descending order.
		newKeysLeaf := func(n uint32) *model_evaluation_pb.KeysBuilder {
			return (&model_evaluation_pb.KeysBuilder{}).SetLeaf((&model_core_pb.AnyBuilder{}).
				SetValue(protorecordtest.EmbedWithSameLinks(util.Must(marshalTestTopLevelAny(model_core.NewSimpleTopLevelMessage[object.LocalReference](proto.Message(&wrapperspb.UInt32Value{Value: n})))).Message)).Build())
		}
		inlineKeys := func(keys ...protorecord.Built[model_evaluation_pb.KeysView]) protorecord.Built[model_core_spill_pb.SpillableListView[model_evaluation_cache_pb.LookupResult_InitialView, model_evaluation_pb.KeysView]] {
			return (&model_core_spill_pb.SpillableListBuilder[model_evaluation_cache_pb.LookupResult_InitialView, model_evaluation_pb.KeysView]{}).
				SetInline((&list_pb.ListBuilder[model_evaluation_pb.KeysView]{}).SetElements(protorecord.BuildRepeatedMessage(keys...)).Build()).
				Build()
		}
		low, high := uint32(16), uint32(17)
		if bytes.Compare(cacheTestKeyReference(low).GetRawReference(), cacheTestKeyReference(high).GetRawReference()) > 0 {
			low, high = high, low
		}
		tagStore.EXPECT().ResolveTag(
			gomock.Any(),
			[...]byte{
				0x9f, 0xb6, 0x7a, 0x20, 0x3a, 0x01, 0xfc, 0x24,
				0xa3, 0x84, 0x2b, 0xa1, 0x49, 0x4c, 0xc5, 0x2b,
				0x26, 0x99, 0x33, 0x2f, 0xd2, 0xde, 0x5d, 0x70,
				0x8d, 0xb7, 0x2e, 0x21, 0x8c, 0xf9, 0xda, 0x57,
			},
		).Return(object.MustNewSHA256V1LocalReference("cd897b5bbc720746ba0740100714e8f98f36e3c3cda42b3d3e8c0c26884c0780", 43984, 0, 0, 0), nil)
		lookupResultReader.EXPECT().ReadObject(gomock.Any(), gomock.Any()).Return(lookupResultView(
			(&model_evaluation_cache_pb.LookupResultBuilder{}).
				SetInitial((&model_evaluation_cache_pb.LookupResult_InitialBuilder{}).
					SetGraphletVariableDependencyKeys(inlineKeys(newKeysLeaf(high).Build(), newKeysLeaf(low).Build())).
					SetValueVariableDependencyKeys(inlineKeys(newKeysLeaf(high).Build(), newKeysLeaf(low).Build())).Build()),
		), nil)

		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				testutil.RequireEqualProto(t, &wrapperspb.UInt32Value{
					Value: 18,
				}, decodeTestKey(key))
				return protoValue(
					&wrapperspb.UInt32Value{
						Value: 42,
					},
				), nil
			})

		require.NoError(
			t,
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
	})
}

func TestRecursiveComputerObject(t *testing.T) {
	ctrl, ctx := gomock.WithContext(context.Background(), t)

	sourceKey := func(value uint32) model_core.PatchedMessage[protorecord.Built[model_core_pb.TopLevelAnyView], model_core.ReferenceMetadata] {
		return model_core.NewSimplePatchedMessage[model_core.ReferenceMetadata](newTestKey(&wrapperspb.UInt32Value{Value: value}))
	}
	marshalKey := func(value uint32) model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference] {
		return util.Must(
			marshalTestTopLevelAny(
				model_core.NewSimpleTopLevelMessage[object.LocalReference, proto.Message](
					&wrapperspb.UInt32Value{Value: value},
				),
			),
		)
	}
	newRecursiveComputer := func(computer *MockComputerForTesting) (*model_evaluation.RecursiveComputer[object.LocalReference, model_core.ReferenceMetadata], model_evaluation.RecursiveComputerEvaluationQueues[object.LocalReference, model_core.ReferenceMetadata]) {
		computer.EXPECT().IsLookup(uint32ValueKeyTypeName).Return(false).AnyTimes()
		tagStore := NewMockBoundStoreForTesting(ctrl)
		tagStore.EXPECT().ResolveTag(gomock.Any(), gomock.Any()).Return(object.LocalReference{}, status.Error(codes.NotFound, "Tag does not exist")).AnyTimes()
		lookupResultReader := NewMockLookupResultReaderForTesting(ctrl)
		lookupResultInitialReader := NewMockLookupResultInitialReaderForTesting(ctrl)
		lookupResultReader.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
		queues := model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[object.LocalReference, model_core.ReferenceMetadata](1).NewQueues()
		return model_evaluation.NewRecursiveComputer(
			computer,
			queues,
			object.SHA256V1ReferenceFormat,
			testChunkingParameters,
			NewMockObjectManagerForTesting(ctrl),
			tagStore,
			/* actionTagKeyReference = */ object.MustNewSHA256V1LocalReference("f07997aa26d63ad33c8b2e6f920ae9b42c93bacb67c84ae529d065c6d572d342", 2323, 0, 0, 0),
			NewMockGraphletReaderForTesting(ctrl),
			lookupResultReader,
			lookupResultInitialReader,
			NewMockKeysReaderForTesting(ctrl),
			model_encoding.NewChainedDeterministicBinaryEncoder(nil),
			NewMockKeyedBinaryEncoder(ctrl),
			clock.SystemClock,
			/* cacheLookupResultIndirectionMaximumAge = */ 24*time.Hour,
		), queues
	}
	computeValue := func(onObject func(any)) func(context.Context, model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
		return func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
			// Key 0 is the source of the object. Key
			// 3 depends on keys 1 and 2, which both request
			// the object.
			switch k := decodeTestKey(key).(*wrapperspb.UInt32Value).Value; k {
			case 0:
				return protoValue(&wrapperspb.UInt32Value{Value: 1000}), nil
			case 3:
				v1 := e.GetValue(sourceKey(1), uint32ValueUnmarshaler)
				v2 := e.GetValue(sourceKey(2), uint32ValueUnmarshaler)
				if !v1.IsSet() || !v2.IsSet() {
					return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
				}
				return protoValue(&wrapperspb.UInt32Value{Value: 3}), nil
			default:
				object, ok := e.GetObject(sourceKey(0))
				if !ok {
					return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
				}
				onObject(object)
				return protoValue(&wrapperspb.UInt32Value{Value: k}), nil
			}
		}
	}

	t.Run("Success", func(t *testing.T) {
		// The conversion should only be performed once, and be
		// given the value of the key. All consumers should see
		// the same instance.
		var objects []any
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(computeValue(func(object any) {
				objects = append(objects, object)
			})).
			AnyTimes()
		instance := new(int)
		computer.EXPECT().ComputeObject(uint32ValueKeyTypeName, gomock.Any()).
			DoAndReturn(func(keyTypeName string, value model_core.TopLevelMessage[[]byte, object.LocalReference]) (any, error) {
				v, err := model_core.NewViewUnmarshaler[wellknown.UInt32ValueView]().Unmarshal(value.Message, value.OutgoingReferences.GetDegree())
				require.NoError(t, err)
				require.Equal(t, uint32(1000), v.GetValue())
				return instance, nil
			})
		recursiveComputer, queues := newRecursiveComputer(computer)

		keyState, err := recursiveComputer.GetOrCreateKeyState(marshalKey(3))
		require.NoError(t, err)
		require.NoError(t, program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
			return recursiveComputer.WaitForEvaluation(ctx, keyState)
		}))
		require.Len(t, objects, 2)
		require.Same(t, instance, objects[0])
		require.Same(t, instance, objects[1])
	})

	t.Run("ConversionFailure", func(t *testing.T) {
		// Failures to perform the conversion should be reported
		// against the key whose value is being converted.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(computeValue(func(any) {
				t.Error("Object should not have been provided")
			})).
			AnyTimes()
		computer.EXPECT().ComputeObject(uint32ValueKeyTypeName, gomock.Any()).Return(nil, errors.New("invalid value"))
		recursiveComputer, queues := newRecursiveComputer(computer)

		keyState, err := recursiveComputer.GetOrCreateKeyState(marshalKey(1))
		require.NoError(t, err)
		sourceKeyState, err := recursiveComputer.GetOrCreateKeyState(marshalKey(0))
		require.NoError(t, err)
		require.Equal(
			t,
			model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
				KeyState: sourceKeyState,
				Err:      errors.New("invalid value"),
			},
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
	})

	t.Run("UnmarshalFailure", func(t *testing.T) {
		// Failures to unmarshal the value of a dependency
		// should be reported against the dependency.
		computer := NewMockComputerForTesting(ctrl)
		computer.EXPECT().ComputeValue(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(ctx context.Context, key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference], e model_evaluation.Environment[object.LocalReference, model_core.ReferenceMetadata]) (model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata], error) {
				if decodeTestKey(key).(*wrapperspb.UInt32Value).Value == 0 {
					return protoValue(&wrapperspb.UInt32Value{Value: 1000}), nil
				}
				if v := e.GetValue(sourceKey(0), failingUnmarshaler{}); v.IsSet() {
					t.Error("Value should not have been provided")
				}
				return model_core.PatchedMessage[protorecord.Built[protorecord.Message], model_core.ReferenceMetadata]{}, model_evaluation.ErrMissingDependency
			}).
			AnyTimes()
		recursiveComputer, queues := newRecursiveComputer(computer)

		keyState, err := recursiveComputer.GetOrCreateKeyState(marshalKey(1))
		require.NoError(t, err)
		sourceKeyState, err := recursiveComputer.GetOrCreateKeyState(marshalKey(0))
		require.NoError(t, err)
		require.Equal(
			t,
			model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]{
				KeyState: sourceKeyState,
				Err:      errors.New("corrupt value"),
			},
			program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)
				return recursiveComputer.WaitForEvaluation(ctx, keyState)
			}),
		)
	})
}

// failingUnmarshaler is an implementation of model_core.Unmarshaler
// that always fails.
type failingUnmarshaler struct{}

func (failingUnmarshaler) Unmarshal(data []byte, degree int) (any, error) {
	return nil, errors.New("corrupt value")
}

// getCycleTestStackTrace returns the keys contained in a chain of
// NestedErrors, and checks that the chain ends with an error
// indicating that a cyclic dependency was detected.
func getCycleTestStackTrace(t *testing.T, ctx context.Context, recursiveComputer *model_evaluation.RecursiveComputer[object.LocalReference, model_core.ReferenceMetadata], err error) []uint32 {
	var keys []uint32
	for {
		var nestedErr model_evaluation.NestedError[object.LocalReference, model_core.ReferenceMetadata]
		if !errors.As(err, &nestedErr) {
			break
		}
		key, errKey := recursiveComputer.GetKeyStateKeyMessage(ctx, nestedErr.KeyState)
		require.NoError(t, errKey)
		keys = append(keys, decodeTestKey(key).(*wrapperspb.UInt32Value).Value)
		err = nestedErr.Err
	}
	require.EqualError(t, err, "cyclic dependency detected")
	return keys
}

func lookupResultView(result *model_evaluation_cache_pb.LookupResultBuilder) model_core.Message[model_evaluation_cache_pb.LookupResultView, object.LocalReference] {
	return model_core.NewSimpleMessage[object.LocalReference](util.Must(protorecord.Parse[model_evaluation_cache_pb.LookupResultView](util.Must(protorecord.Marshal(result.Build())), protorecord.UnknownLinkTableSize)))
}

// decodeTestKey converts a key used by the tests to a regular message.
func decodeTestKey(key model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, object.LocalReference]) proto.Message {
	messageType := util.Must(protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(key.Message.GetType().String())))
	message := messageType.New().Interface()
	if err := unmarshalTestMessage(key.Message.GetValue(), message); err != nil {
		panic(err)
	}
	return message
}
