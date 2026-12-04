package main

import (
	"context"
	"encoding/json"
	"os"

	"bonanza.build/pkg/crypto"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	model_analysis "bonanza.build/pkg/model/analysis"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/buffered"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	"bonanza.build/pkg/proto/configuration/bonanza_builder"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_executewithstorage_pb "bonanza.build/pkg/proto/model/executewithstorage"
	remoteexecution_pb "bonanza.build/pkg/proto/remoteexecution"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	dag_pb "bonanza.build/pkg/proto/storage/dag"
	object_pb "bonanza.build/pkg/proto/storage/object"
	tag_pb "bonanza.build/pkg/proto/storage/tag"
	remoteexecution "bonanza.build/pkg/remoteexecution"
	"bonanza.build/pkg/remoteworker"
	"bonanza.build/pkg/storage/object"
	object_existenceprecondition "bonanza.build/pkg/storage/object/existenceprecondition"
	object_grpc "bonanza.build/pkg/storage/object/grpc"
	object_local "bonanza.build/pkg/storage/object/local"
	object_readcaching "bonanza.build/pkg/storage/object/readcaching"
	tag_grpc "bonanza.build/pkg/storage/tag/grpc"

	"github.com/buildbarn/bb-remote-execution/pkg/filesystem/pool"
	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/global"
	"github.com/buildbarn/bb-storage/pkg/program"
	"github.com/buildbarn/bb-storage/pkg/random"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/buildbarn/bb-storage/pkg/x509"

	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func main() {
	program.RunMain(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		if len(os.Args) != 2 {
			return status.Error(codes.InvalidArgument, "Usage: bonanza_builder bonanza_builder.jsonnet")
		}
		var configuration bonanza_builder.ApplicationConfiguration
		if err := util.UnmarshalConfigurationFromFile(os.Args[1], &configuration); err != nil {
			return util.StatusWrapf(err, "Failed to read configuration from %s", os.Args[1])
		}
		lifecycleState, grpcClientFactory, err := global.ApplyConfiguration(configuration.GetGlobal(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to apply global configuration options")
		}

		storageGRPCClient, err := grpcClientFactory.NewClientFromConfiguration(configuration.GetStorageGrpcClient(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to create storage gRPC client")
		}
		objectDownloader := object_existenceprecondition.NewDownloader(
			object_grpc.NewDownloader(
				object_pb.NewDownloaderClient(storageGRPCClient),
			),
		)
		if localObjectStoreConfiguration := configuration.GetLocalObjectStore(); localObjectStoreConfiguration != nil {
			localObjectStore, err := object_local.NewStoreFromConfiguration(
				dependenciesGroup,
				localObjectStoreConfiguration,
				/* leaseTracking = */ nil,
			)
			if err != nil {
				return util.StatusWrap(err, "Failed to create local object store")
			}
			objectDownloader = object_readcaching.NewDownloader(
				objectDownloader,
				localObjectStore,
			)
		}

		parsedObjectPool, err := model_parser.NewParsedObjectPoolFromConfiguration(configuration.GetParsedObjectPool())
		if err != nil {
			return util.StatusWrap(err, "Failed to create parsed object pool")
		}

		filePool, err := pool.NewFilePoolFromConfiguration(configuration.GetFilePool())
		if err != nil {
			return util.StatusWrap(err, "Failed to create file pool")
		}

		executionGRPCClient, err := grpcClientFactory.NewClientFromConfiguration(configuration.GetExecutionGrpcClient(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to create execution gRPC client")
		}

		executionClientPrivateKey, err := crypto.ParsePEMWithPKCS8ECDHPrivateKey([]byte(configuration.GetExecutionClientPrivateKey()))
		if err != nil {
			return util.StatusWrap(err, "Failed to parse execution client private key")
		}
		executionClientCertificateChain, err := crypto.ParsePEMWithCertificateChain([]byte(configuration.GetExecutionClientCertificateChain()))
		if err != nil {
			return util.StatusWrap(err, "Failed to parse execution client certificate chain")
		}

		remoteWorkerConnection, err := grpcClientFactory.NewClientFromConfiguration(configuration.GetRemoteWorkerGrpcClient(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to create remote worker RPC client")
		}
		remoteWorkerClient := remoteworker_pb.NewOperationQueueClient(remoteWorkerConnection)

		platformPrivateKeys, err := remoteworker.ParsePlatformPrivateKeys(configuration.GetPlatformPrivateKeys())
		if err != nil {
			return err
		}
		clientCertificateVerifier, err := x509.NewClientCertificateVerifierFromConfiguration(configuration.GetClientCertificateVerifier(), dependenciesGroup)
		if err != nil {
			return err
		}
		workerName, err := json.Marshal(configuration.GetWorkerId())
		if err != nil {
			return util.StatusWrap(err, "Failed to marshal worker ID")
		}

		cacheTagSignaturePrivateKey, err := crypto.ParsePEMWithEd25519PrivateKey([]byte(configuration.GetCacheTagSignaturePrivateKey()))
		if err != nil {
			return util.StatusWrap(err, "Failed to create cache tag signature private key")
		}

		bufferedObjectsLimit := configuration.GetBufferedObjectsLimit()
		if bufferedObjectsLimit == nil {
			return status.Error(codes.InvalidArgument, "No buffered objects limit provided")
		}
		cacheLookupResultIndirectionMaximumAge := configuration.GetCacheLookupResultIndirectionMaximumAge()
		if err := cacheLookupResultIndirectionMaximumAge.CheckValid(); err != nil {
			return util.StatusWrapWithCode(err, codes.InvalidArgument, "Invalid cache lookup result indirection maximum age")
		}
		binaryEncoderFactory := model_encoding.NewBinaryEncoderFactory(configuration.GetPermitUnencryptedBinaryEncoders())

		// Registry of the types of evaluation keys, so that keys
		// can be displayed when leaks of metadata are detected.
		keyRegistry := util.Must(reflection.NewRegistry(model_analysis_pb.AnalysisFileDescriptor))

		bzlFileBuiltins, buildFileBuiltins := model_starlark.GetBuiltins[buffered.Reference, *model_core.LeakCheckingReferenceMetadata[buffered.ReferenceMetadata]]()
		client, err := remoteworker.NewClient(
			remoteWorkerClient,
			remoteworker.NewProtoExecutor(
				model_executewithstorage.NewExecutor(
					model_evaluation.NewExecutor(
						objectDownloader,
						model_analysis.NewBaseComputerFactory[buffered.Reference, *model_core.LeakCheckingReferenceMetadata[buffered.ReferenceMetadata]](
							filePool,
							model_executewithstorage.NewClient(
								remoteexecution.NewProtoClient[*model_executewithstorage_pb.ActionBuilder, model_executewithstorage_pb.EventView, model_executewithstorage_pb.ResultView](
									remoteexecution.NewRemoteClient(
										remoteexecution_pb.NewExecutionClient(executionGRPCClient),
										executionClientPrivateKey,
										executionClientCertificateChain,
									),
									(model_executewithstorage_pb.ActionView{}).Type(),
								),
							),
							bzlFileBuiltins,
							buildFileBuiltins,
							semaphore.NewWeighted(configuration.GetObjectStoreConcurrency()),
							binaryEncoderFactory,
						),
						&queuesFactory[buffered.Reference, buffered.ReferenceMetadata]{
							local:  model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[buffered.Reference, buffered.ReferenceMetadata](configuration.GetLocalEvaluationConcurrency()),
							remote: model_evaluation.NewSimpleRecursiveComputerEvaluationQueuesFactory[buffered.Reference, buffered.ReferenceMetadata](configuration.GetRemoteEvaluationConcurrency()),
						},
						parsedObjectPool,
						dag_pb.NewUploaderClient(storageGRPCClient),
						object.NewLimit(bufferedObjectsLimit),
						configuration.GetBufferedObjectsCacheReplacementPolicy(),
						tag_grpc.NewResolver(
							tag_pb.NewResolverClient(storageGRPCClient),
							/* leaseValidationContextSource = */ nil,
						),
						cacheTagSignaturePrivateKey,
						configuration.GetUploadConcurrency(),
						cacheLookupResultIndirectionMaximumAge.AsDuration(),
						binaryEncoderFactory,
						clock.SystemClock,
						keyRegistry,
					),
				),
			),
			clock.SystemClock,
			random.CryptoThreadSafeGenerator,
			platformPrivateKeys,
			clientCertificateVerifier,
			configuration.GetWorkerId(),
			/* sizeClass = */ 0,
			/* isLargestSizeClass = */ true,
		)
		if err != nil {
			return util.StatusWrap(err, "Failed to create remote worker client")
		}
		remoteworker.LaunchWorkerThread(siblingsGroup, client.Run, string(workerName))

		lifecycleState.MarkReadyAndWait(siblingsGroup)
		return nil
	})
}

// queuesFactory is responsible for creating scheduling queues used by
// RecursiveComputer. In our case we want to let it be backed by two
// queues: one for running local evaluation steps (having a lower
// concurrency) and one for running remote evaluation steps (having a
// higher concurrency).
type queuesFactory[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	local  model_evaluation.RecursiveComputerEvaluationQueuesFactory[TReference, TMetadata]
	remote model_evaluation.RecursiveComputerEvaluationQueuesFactory[TReference, TMetadata]
}

func (qf *queuesFactory[TReference, TMetadata]) NewQueues() model_evaluation.RecursiveComputerEvaluationQueues[TReference, TMetadata] {
	return &queues[TReference, TMetadata]{
		local:  qf.local.NewQueues(),
		remote: qf.remote.NewQueues(),
	}
}

type queues[TReference object.BasicReference, TMetadata model_core.ReferenceMetadata] struct {
	local  model_evaluation.RecursiveComputerEvaluationQueues[TReference, TMetadata]
	remote model_evaluation.RecursiveComputerEvaluationQueues[TReference, TMetadata]
}

func (q *queues[TReference, TMetadata]) PickQueue(keyFormat model_format.Format) *model_evaluation.RecursiveComputerEvaluationQueue[TReference, TMetadata] {
	switch keyFormat.View().GetProto().String() {
	case "bonanza.model.analysis.HttpFileContents.Key",
		"bonanza.model.analysis.RawActionResult.Key":
		// Run evaluation steps that call into the remote
		// execution client with a higher concurrency.
		return q.remote.PickQueue(keyFormat)
	}

	// Run all other evaluation steps that run locally with a lower
	// concurrency.
	return q.local.PickQueue(keyFormat)
}

func (q *queues[TReference, TMetadata]) PickCacheLookupQueue() *model_evaluation.RecursiveComputerEvaluationQueue[TReference, TMetadata] {
	// Cache lookups mostly wait for storage. Process them with the
	// higher concurrency used for remote calls, so that they don't
	// occupy the slots for CPU bound evaluation.
	return q.remote.PickCacheLookupQueue()
}

func (q *queues[TReference, TMetadata]) ProcessAllEvaluatableKeys(group program.Group, computer *model_evaluation.RecursiveComputer[TReference, TMetadata]) {
	q.local.ProcessAllEvaluatableKeys(group, computer)
	q.remote.ProcessAllEvaluatableKeys(group, computer)
}
