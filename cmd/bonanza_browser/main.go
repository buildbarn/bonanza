package main

import (
	"context"
	"net/http"
	"os"

	"bonanza.build/pkg/encoding/protorecord/reflection"
	model_parser "bonanza.build/pkg/model/parser"
	buildqueuestate_pb "bonanza.build/pkg/proto/buildqueuestate"
	"bonanza.build/pkg/proto/configuration/bonanza_browser"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_cache_pb "bonanza.build/pkg/proto/model/evaluation/cache"
	model_executewithstorage_pb "bonanza.build/pkg/proto/model/executewithstorage"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_format_pb "bonanza.build/pkg/proto/model/format"
	model_initialsizeclass_pb "bonanza.build/pkg/proto/model/initialsizeclass"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	model_tag_pb "bonanza.build/pkg/proto/model/tag"
	object_pb "bonanza.build/pkg/proto/storage/object"
	object_grpc "bonanza.build/pkg/storage/object/grpc"
	object_local "bonanza.build/pkg/storage/object/local"
	object_readcaching "bonanza.build/pkg/storage/object/readcaching"

	"github.com/buildbarn/bb-storage/pkg/global"
	http_server "github.com/buildbarn/bb-storage/pkg/http/server"
	"github.com/buildbarn/bb-storage/pkg/program"
	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func main() {
	program.RunMain(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		if len(os.Args) != 2 {
			return status.Error(codes.InvalidArgument, "Usage: bonanza_browser bonanza_browser.jsonnet")
		}
		var configuration bonanza_browser.ApplicationConfiguration
		if err := util.UnmarshalConfigurationFromFile(os.Args[1], &configuration); err != nil {
			return util.StatusWrapf(err, "Failed to read configuration from %s", os.Args[1])
		}
		lifecycleState, grpcClientFactory, err := global.ApplyConfiguration(configuration.GetGlobal(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to apply global configuration options")
		}

		buildQueueStateGRPCClient, err := grpcClientFactory.NewClientFromConfiguration(configuration.GetBuildQueueStateGrpcClient(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to create build queue state gRPC client")
		}

		storageGRPCClient, err := grpcClientFactory.NewClientFromConfiguration(configuration.GetStorageGrpcClient(), dependenciesGroup)
		if err != nil {
			return util.StatusWrap(err, "Failed to create storage gRPC client")
		}
		objectDownloader := object_grpc.NewDownloader(
			object_pb.NewDownloaderClient(storageGRPCClient),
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

		// Message types that can be displayed. As the set of
		// descriptors is fixed, creating the registry cannot fail.
		registry := util.Must(reflection.NewRegistry(
			model_analysis_pb.AnalysisFileDescriptor,
			model_chunking_pb.ChunkingFileDescriptor,
			model_command_pb.CommandFileDescriptor,
			model_core_pb.CoreFileDescriptor,
			model_encoding_pb.EncodingFileDescriptor,
			model_evaluation_cache_pb.CacheFileDescriptor,
			model_evaluation_pb.EvaluationFileDescriptor,
			model_executewithstorage_pb.ExecutewithstorageFileDescriptor,
			model_fetch_pb.FetchFileDescriptor,
			model_filesystem_pb.FilesystemFileDescriptor,
			model_format_pb.FormatFileDescriptor,
			model_initialsizeclass_pb.InitialsizeclassFileDescriptor,
			model_starlark_pb.StarlarkFileDescriptor,
			model_tag_pb.TagFileDescriptor,
			object_pb.ObjectFileDescriptor,
		))

		mux := http.NewServeMux()
		browserService := NewBrowserService(
			buildqueuestate_pb.NewBuildQueueStateClient(buildQueueStateGRPCClient),
			objectDownloader,
			parsedObjectPool,
			registry,
		)
		browserService.RegisterHandlers(mux)
		http_server.NewServersFromConfigurationAndServe(
			configuration.GetHttpServers(),
			http_server.NewMetricsHandler(mux, "BrowserUI"),
			siblingsGroup,
			grpcClientFactory,
		)

		lifecycleState.MarkReadyAndWait(siblingsGroup)
		return nil
	})
}
