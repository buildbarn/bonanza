package main

import (
	"context"
	"crypto/x509"
	"os"
	"runtime"
	"time"

	"bonanza.build/pkg/crypto"
	"bonanza.build/pkg/encoding/protorecord"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_parser "bonanza.build/pkg/model/parser"
	model_tag "bonanza.build/pkg/model/tag"
	buildqueuestate_pb "bonanza.build/pkg/proto/buildqueuestate"
	"bonanza.build/pkg/proto/configuration/bonanza_scheduler"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"
	model_tag_pb "bonanza.build/pkg/proto/model/tag"
	remoteexecution_pb "bonanza.build/pkg/proto/remoteexecution"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	dag_pb "bonanza.build/pkg/proto/storage/dag"
	object_pb "bonanza.build/pkg/proto/storage/object"
	tag_pb "bonanza.build/pkg/proto/storage/tag"
	"bonanza.build/pkg/scheduler"
	"bonanza.build/pkg/scheduler/initialsizeclass"
	"bonanza.build/pkg/scheduler/routing"
	dag_grpc "bonanza.build/pkg/storage/dag/grpc"
	dag_namespacemapping "bonanza.build/pkg/storage/dag/namespacemapping"
	"bonanza.build/pkg/storage/object"
	object_grpc "bonanza.build/pkg/storage/object/grpc"
	object_namespacemapping "bonanza.build/pkg/storage/object/namespacemapping"
	tag_grpc "bonanza.build/pkg/storage/tag/grpc"
	tag_namespacemapping "bonanza.build/pkg/storage/tag/namespacemapping"

	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/global"
	bb_grpc "github.com/buildbarn/bb-storage/pkg/grpc"
	"github.com/buildbarn/bb-storage/pkg/program"
	"github.com/buildbarn/bb-storage/pkg/random"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/google/uuid"

	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type previousExecutionStatsReader struct {
	model_parser.MessageObjectReader[object.LocalReference, model_initialsizeclass_pb.PreviousExecutionStatsView]
}

func (r previousExecutionStatsReader) ReadObject(ctx context.Context, reference model_core.Decodable[object.LocalReference]) (model_core.Message[*initialsizeclass.PreviousExecutionStats, object.LocalReference], error) {
	history, err := r.MessageObjectReader.ReadObject(ctx, reference)
	if err != nil {
		return model_core.Message[*initialsizeclass.PreviousExecutionStats, object.LocalReference]{}, err
	}
	return model_core.Nested(history, initialsizeclass.NewPreviousExecutionStatsFromView(history.Message)), nil
}

func main() {
	program.RunMain(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		if len(os.Args) != 2 {
			return status.Error(codes.InvalidArgument, "Usage: bonanza_scheduler bonanza_scheduler.jsonnet")
		}
		var configuration bonanza_scheduler.ApplicationConfiguration
		if err := util.UnmarshalConfigurationFromFile(os.Args[1], &configuration); err != nil {
			return util.StatusWrapf(err, "Failed to read configuration from %s", os.Args[1])
		}
		lifecycleState, grpcClientFactory, err := global.ApplyConfiguration(configuration.GetGlobal(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to apply global configuration options")
		}

		var previousExecutionStatsStore initialsizeclass.PreviousExecutionStatsStore
		var previousExecutionStatsCommonKeyDataReference object.LocalReference
		var previousExecutionStatsDecodingParametersSizeBytes int
		if storeConfiguration := configuration.GetPreviousExecutionStatsStore(); storeConfiguration != nil {
			grpcClient, err := grpcClientFactory.NewClientFromConfiguration(storeConfiguration.GetGrpcClient(), dependenciesGroup)
			if err != nil {
				return util.StatusWrap(err, "Failed to create gRPC client for PreviousExecutionStats store")
			}
			namespace, err := object.NewNamespace(storeConfiguration.GetNamespace())
			if err != nil {
				return util.StatusWrap(err, "Invalid namespace for PreviousExecutionStats store")
			}

			tagSignaturePrivateKey, err := crypto.ParsePEMWithEd25519PrivateKey([]byte(storeConfiguration.GetTagSignaturePrivateKey()))
			if err != nil {
				return util.StatusWrap(err, "Failed to create tag signature private key")
			}

			referenceFormat := namespace.ReferenceFormat
			// Encoders are provided by the operator, meaning
			// there is no need to enforce the use of encryption.
			objectEncoder, err := model_encoding.NewBinaryEncoderFactory(true).NewKeyedBinaryEncoderFromProto(
				storeConfiguration.GetObjectEncoders(),
				uint32(referenceFormat.GetMaximumObjectSizeBytes()),
			)
			if err != nil {
				return util.StatusWrap(err, "Failed to create object encoder for PreviousExecutionStats store")
			}

			tagSignaturePublicKey, err := x509.MarshalPKIXPublicKey(tagSignaturePrivateKey.Public())
			if err != nil {
				return util.StatusWrap(err, "Failed to create tag signature public key")
			}
			objectEncoders := make([]protorecord.Built[model_encoding_pb.BinaryEncoderView], 0, len(storeConfiguration.GetObjectEncoders()))
			for _, encoder := range storeConfiguration.GetObjectEncoders() {
				objectEncoders = append(objectEncoders, model_encoding_pb.NewBinaryEncoderBuilderFromProto(encoder).Build())
			}
			previousExecutionStatsCommonKeyData := (&model_tag_pb.CommonKeyDataBuilder{}).
				SetSignaturePublicKey(tagSignaturePublicKey).
				SetReferenceFormat(referenceFormat.ToProto()).
				SetObjectEncoders(protorecord.BuildRepeatedMessage(objectEncoders...))
			previousExecutionStatsCommonKeyDataReference, err = object.NewLocalReferenceFromData(referenceFormat, object.OutgoingReferencesList[object.LocalReference]{}, util.Must(protorecord.Marshal(previousExecutionStatsCommonKeyData.Build())))
			if err != nil {
				return util.StatusWrap(err, "Failed to create common key data for PreviousExecutionStats")
			}

			previousExecutionStatsStore = model_tag.NewStorageBackedMutableProtoStore[initialsizeclass.PreviousExecutionStats, *initialsizeclass.PreviousExecutionStats](
				referenceFormat,
				tag_namespacemapping.NewNamespaceAddingResolver(
					tag_grpc.NewResolver(tag_pb.NewResolverClient(grpcClient) /* leaseValidationContextSource = */, nil),
					namespace,
				),
				tagSignaturePrivateKey,
				previousExecutionStatsReader{MessageObjectReader: model_parser.NewParsedObjectReader(
					model_parser.NewDownloadingObjectReader(
						object_namespacemapping.NewNamespaceAddingDownloader(
							object_grpc.NewDownloader(object_pb.NewDownloaderClient(grpcClient)),
							namespace.InstanceName,
						),
					),
					model_parser.NewChainedObjectParser(
						model_parser.NewEncodedObjectParser[object.LocalReference](objectEncoder),
						model_parser.NewProtoObjectParser[object.LocalReference, model_initialsizeclass_pb.PreviousExecutionStatsView](),
					),
				)},
				(*initialsizeclass.PreviousExecutionStats).Builder,
				(*initialsizeclass.PreviousExecutionStats).Clone,
				objectEncoder,
				dag_namespacemapping.NewNamespaceAddingUploader(
					dag_grpc.NewUploader(
						dag_pb.NewUploaderClient(grpcClient),
						semaphore.NewWeighted(int64(runtime.NumCPU())),
						// Assume everything we attempt to upload is memory backed.
						object.Unlimited,
					),
					namespace.InstanceName,
				),
				clock.SystemClock,
			)
			previousExecutionStatsDecodingParametersSizeBytes = objectEncoder.GetDecodingParametersSizeBytes()
		}

		// Create an action router that is responsible for analyzing
		// incoming execution requests and determining how they are
		// scheduled.
		actionRouter, err := routing.NewActionRouterFromConfiguration(
			configuration.GetActionRouter(),
			previousExecutionStatsStore,
			previousExecutionStatsCommonKeyDataReference,
			previousExecutionStatsDecodingParametersSizeBytes,
		)
		if err != nil {
			return util.StatusWrap(err, "Failed to create action router")
		}

		platformQueueWithNoWorkersTimeout := configuration.GetPlatformQueueWithNoWorkersTimeout()
		if err := platformQueueWithNoWorkersTimeout.CheckValid(); err != nil {
			return util.StatusWrap(err, "Invalid platform queue with no workers timeout")
		}

		// Create in-memory build queue.
		generator := random.NewFastSingleThreadedGenerator()
		buildQueue := scheduler.NewInMemoryBuildQueue(
			clock.SystemClock,
			uuid.NewRandom,
			random.CryptoThreadSafeGenerator,
			&scheduler.InMemoryBuildQueueConfiguration{
				ExecutionUpdateInterval:           time.Minute,
				OperationWithNoWaitersTimeout:     time.Minute,
				PlatformQueueWithNoWorkersTimeout: platformQueueWithNoWorkersTimeout.AsDuration(),
				BusyWorkerSynchronizationInterval: 2 * time.Second,
				GetIdleWorkerSynchronizationInterval: func() time.Duration {
					// Let synchronization calls block somewhere
					// between 0 and 2 minutes. Add jitter to
					// prevent recurring traffic spikes.
					return random.Duration(generator, 2*time.Minute)
				},
				WorkerTaskRetryCount:                  9,
				WorkerWithNoSynchronizationsTimeout:   time.Minute,
				VerificationPrivateKeyRefreshInterval: time.Hour,
			},
			actionRouter,
		)

		// Create predeclared platform queues.
		for platformQueueIndex, platformQueue := range configuration.GetPredeclaredPlatformQueues() {
			stickinessLimits := platformQueue.GetWorkerInvocationStickinessLimits()
			workerInvocationStickinessLimits := make([]time.Duration, 0, len(stickinessLimits))
			for i, d := range stickinessLimits {
				if err := d.CheckValid(); err != nil {
					return util.StatusWrapf(err, "Invalid worker invocation stickiness limit at index %d of predeclared platform queue at index %d", i, platformQueueIndex)
				}
				workerInvocationStickinessLimits = append(workerInvocationStickinessLimits, d.AsDuration())
			}

			if err := buildQueue.RegisterPredeclaredPlatformQueue(
				platformQueue.GetPkixPublicKeys(),
				workerInvocationStickinessLimits,
				int(platformQueue.GetMaximumQueuedBackgroundLearningOperations()),
				platformQueue.GetBackgroundLearningOperationPriority(),
				platformQueue.GetSizeClasses(),
			); err != nil {
				return util.StatusWrapf(err, "Failed to register predeclared platform queue at index %d", platformQueueIndex)
			}
		}

		// Spawn gRPC servers for client and worker traffic.
		if err := bb_grpc.NewServersFromConfigurationAndServe(
			configuration.GetClientGrpcServers(),
			func(s grpc.ServiceRegistrar) {
				remoteexecution_pb.RegisterExecutionServer(s, buildQueue)
			},
			siblingsGroup,
			grpcClientFactory,
		); err != nil {
			return util.StatusWrap(err, "Client gRPC server failure")
		}
		if err := bb_grpc.NewServersFromConfigurationAndServe(
			configuration.GetWorkerGrpcServers(),
			func(s grpc.ServiceRegistrar) {
				remoteworker_pb.RegisterOperationQueueServer(s, buildQueue)
			},
			siblingsGroup,
			grpcClientFactory,
		); err != nil {
			return util.StatusWrap(err, "Worker gRPC server failure")
		}
		if err := bb_grpc.NewServersFromConfigurationAndServe(
			configuration.GetBuildQueueStateGrpcServers(),
			func(s grpc.ServiceRegistrar) {
				buildqueuestate_pb.RegisterBuildQueueStateServer(s, buildQueue)
			},
			siblingsGroup,
			grpcClientFactory,
		); err != nil {
			return util.StatusWrap(err, "Build queue state gRPC server failure")
		}

		lifecycleState.MarkReadyAndWait(siblingsGroup)
		return nil
	})
}
