package evaluation

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/buffered"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	model_tag "bonanza.build/pkg/model/tag"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_cache_pb "bonanza.build/pkg/proto/model/evaluation/cache"
	model_tag_pb "bonanza.build/pkg/proto/model/tag"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	dag_pb "bonanza.build/pkg/proto/storage/dag"
	"bonanza.build/pkg/remoteworker"
	"bonanza.build/pkg/storage/object"
	object_namespacemapping "bonanza.build/pkg/storage/object/namespacemapping"
	"bonanza.build/pkg/storage/tag"
	tag_namespacemapping "bonanza.build/pkg/storage/tag/namespacemapping"

	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/eviction"
	"github.com/buildbarn/bb-storage/pkg/program"
	eviction_pb "github.com/buildbarn/bb-storage/pkg/proto/configuration/eviction"
	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ComputerFactory is called into by the executor to obtain an instance
// of Computer whenever an evaluation request is received.
type ComputerFactory[TReference any, TMetadata model_core.ReferenceMetadata] interface {
	NewComputer(
		namespace object.Namespace,
		parsedObjectPoolIngester *model_parser.ParsedObjectPoolIngester[TReference],
		objectExporter model_core.ObjectExporter[TReference, object.LocalReference],
		chunkingParameters chunking.Parameters,
	) Computer[TReference, TMetadata]
}

type executor struct {
	objectDownloader                       object.Downloader[object.GlobalReference]
	computerFactory                        ComputerFactory[buffered.Reference, *model_core.LeakCheckingReferenceMetadata[buffered.ReferenceMetadata]]
	evaluationQueuesFactory                RecursiveComputerEvaluationQueuesFactory[buffered.Reference, buffered.ReferenceMetadata]
	parsedObjectPool                       *model_parser.ParsedObjectPool
	dagUploaderClient                      dag_pb.UploaderClient
	bufferedObjectsLimit                   object.Limit
	bufferedObjectsCacheReplacementPolicy  eviction_pb.CacheReplacementPolicy
	tagResolver                            tag.Resolver[object.Namespace]
	cacheTagSignaturePrivateKey            ed25519.PrivateKey
	uploadConcurrency                      uint32
	cacheLookupResultIndirectionMaximumAge time.Duration
	binaryEncoderFactory                   model_encoding.BinaryEncoderFactory
	clock                                  clock.Clock
	registry                               *reflection.Registry
}

// NewExecutor creates a remote worker that is capable of executing
// remote evaluation requests.
func NewExecutor(
	objectDownloader object.Downloader[object.GlobalReference],
	computerFactory ComputerFactory[buffered.Reference, *model_core.LeakCheckingReferenceMetadata[buffered.ReferenceMetadata]],
	evaluationQueuesFactory RecursiveComputerEvaluationQueuesFactory[buffered.Reference, buffered.ReferenceMetadata],
	parsedObjectPool *model_parser.ParsedObjectPool,
	dagUploaderClient dag_pb.UploaderClient,
	bufferedObjectsLimit object.Limit,
	bufferedObjectsCacheReplacementPolicy eviction_pb.CacheReplacementPolicy,
	tagResolver tag.Resolver[object.Namespace],
	cacheTagSignaturePrivateKey ed25519.PrivateKey,
	uploadConcurrency uint32,
	cacheLookupResultIndirectionMaximumAge time.Duration,
	binaryEncoderFactory model_encoding.BinaryEncoderFactory,
	clock clock.Clock,
	registry *reflection.Registry,
) remoteworker.Executor[*model_executewithstorage.NamespacedAction, *model_core.Decodable[object.LocalReference], *model_core.Decodable[object.LocalReference]] {
	return &executor{
		objectDownloader:                       objectDownloader,
		computerFactory:                        computerFactory,
		evaluationQueuesFactory:                evaluationQueuesFactory,
		parsedObjectPool:                       parsedObjectPool,
		dagUploaderClient:                      dagUploaderClient,
		bufferedObjectsLimit:                   bufferedObjectsLimit,
		bufferedObjectsCacheReplacementPolicy:  bufferedObjectsCacheReplacementPolicy,
		tagResolver:                            tagResolver,
		cacheTagSignaturePrivateKey:            cacheTagSignaturePrivateKey,
		uploadConcurrency:                      uploadConcurrency,
		cacheLookupResultIndirectionMaximumAge: cacheLookupResultIndirectionMaximumAge,
		binaryEncoderFactory:                   binaryEncoderFactory,
		clock:                                  clock,
		registry:                               registry,
	}
}

func (executor) CheckReadiness(ctx context.Context) error {
	return nil
}

var actionObjectFormat = model_format.NewProto[model_evaluation_pb.ActionView]().Format()

func (e *executor) Execute(ctx context.Context, action *model_executewithstorage.NamespacedAction, executionTimeout time.Duration, executionEvents chan<- *model_core.Decodable[object.LocalReference]) (*model_core.Decodable[object.LocalReference], time.Duration, remoteworker_pb.CurrentState_Completed_Result, error) {
	// Objects created during evaluation are buffered in memory,
	// and written to storage in the background. If writing fails,
	// evaluation is interrupted and the error is returned.
	evictionSet, err := eviction.NewSetFromConfiguration[object.LocalReference](e.bufferedObjectsCacheReplacementPolicy)
	if err != nil {
		return nil, 0, 0, util.StatusWrap(err, "Failed to create eviction set for buffered objects")
	}
	objectPool := buffered.NewObjectPool(
		e.bufferedObjectsLimit,
		eviction.NewMetricsSet(evictionSet, "BufferedObjectPool"),
	)
	var resultReference *model_core.Decodable[object.LocalReference]
	var resultCode remoteworker_pb.CurrentState_Completed_Result
	if err := program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
		dependenciesGroup.Go(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			return objectPool.SendQueuedObjects(ctx, e.dagUploaderClient, action.Namespace)
		})

		var err error
		resultReference, resultCode, err = e.execute(ctx, action, executionEvents, objectPool)
		return err
	}); err != nil {
		return nil, 0, 0, err
	}
	return resultReference, 0, resultCode, nil
}

func (e *executor) execute(ctx context.Context, action *model_executewithstorage.NamespacedAction, executionEvents chan<- *model_core.Decodable[object.LocalReference], objectPool *buffered.ObjectPool) (*model_core.Decodable[object.LocalReference], remoteworker_pb.CurrentState_Completed_Result, error) {
	if action.Format != actionObjectFormat {
		return nil, 0, status.Error(codes.InvalidArgument, "This worker cannot execute actions of this type")
	}

	instanceName := action.Namespace.InstanceName
	referenceFormat := action.Namespace.ReferenceFormat

	deterministicActionEncoder, err := e.binaryEncoderFactory.NewDeterministicBinaryEncoder(
		action.Encoders,
		uint32(referenceFormat.GetMaximumObjectSizeBytes()),
	)
	if err != nil {
		return nil, 0, util.StatusWrap(err, "Failed to create deterministic action encoder")
	}
	keyedActionEncoder, err := e.binaryEncoderFactory.NewKeyedBinaryEncoder(
		action.Encoders,
		uint32(referenceFormat.GetMaximumObjectSizeBytes()),
	)
	if err != nil {
		return nil, 0, util.StatusWrap(err, "Failed to create keyed action encoder")
	}

	objectManager := buffered.NewObjectManager(objectPool)
	objectExporter := buffered.ObjectExporter
	resultMessage := model_core.MustBuildPatchedMessage(func(resultPatcher *model_core.ReferenceMessagePatcher[buffered.ReferenceMetadata]) *model_evaluation_pb.ResultBuilder {
		result := &model_evaluation_pb.ResultBuilder{}
		setFailure := func(s *status.Status) {
			result.SetFailure((&model_evaluation_pb.Result_FailureBuilder{}).
				SetStatus(wellknown.NewStatusBuilderFromProto(s.Proto()).Build()).Build())
		}
		parsedObjectPoolIngester := model_parser.NewParsedObjectPoolIngester[buffered.Reference](
			e.parsedObjectPool,
			buffered.NewObjectReader(
				model_parser.NewDownloadingObjectReader(
					object_namespacemapping.NewNamespaceAddingDownloader(e.objectDownloader, instanceName),
				),
				objectPool,
			),
		)
		actionReader := model_parser.LookupParsedObjectReader(
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[buffered.Reference](deterministicActionEncoder),
				model_parser.NewProtoObjectParser[buffered.Reference, model_evaluation_pb.ActionView](),
			),
		)
		// An action that is not backed by an object is empty.
		actionMessage := model_core.NewSimpleMessage[buffered.Reference](model_evaluation_pb.ActionView{})
		if action.Reference != nil {
			var err error
			actionMessage, err = actionReader.ReadObject(
				ctx,
				model_core.CopyDecodable(
					*action.Reference,
					objectExporter.ImportReference(action.Reference.Value),
				),
			)
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
		}
		chunkingParameters, err := chunking.NewParametersFromView(actionMessage.Message.GetChunkingParameters(), referenceFormat)
		if err != nil {
			setFailure(status.Convert(util.StatusWrap(err, "Invalid chunking parameters")))
			return result
		}

		// Keys for which we have overrides in place.
		evaluationsReader := model_parser.LookupParsedObjectReader(
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[buffered.Reference](deterministicActionEncoder),
				model_parser.NewProtoListObjectParser[buffered.Reference, model_evaluation_pb.EvaluationsView](),
			),
		)
		overrides, err := model_parser.MaybeDereference(
			ctx,
			evaluationsReader,
			model_core.Nested(actionMessage, actionMessage.Message.GetOverridesReference()),
		)
		if err != nil {
			setFailure(status.Convert(err))
			return result
		}

		// Compute a hash of all the keys for which overrides
		// are present, as this determines the shape of the
		// build graph. This hash needs to be included in the
		// hashes of cache tags.
		var errIterOverrideKeys error
		keyReferencesWithOverridesHasher := sha256.New()
		var previousKeyReferenceWithOverride []byte
		for override := range btree.AllLeaves(
			ctx,
			evaluationsReader,
			overrides,
			/* traverser = */ func(evaluation model_core.Message[model_evaluation_pb.EvaluationsView, buffered.Reference]) (model_core_pb.DecodableReferenceView, error) {
				return evaluation.Message.GetParent().GetReference(), nil
			},
			&errIterOverrideKeys,
		) {
			overrideLeaf := override.Message.GetLeaf()
			if !overrideLeaf.IsSet() {
				setFailure(status.New(codes.InvalidArgument, "Override is not a valid leaf"))
				return result
			}
			keyReference, err := referenceFormat.NewLocalReference(overrideLeaf.GetKeyReference())
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			rawKeyReference := keyReference.GetRawReference()
			if bytes.Compare(previousKeyReferenceWithOverride, rawKeyReference) >= 0 {
				setFailure(status.New(codes.InvalidArgument, "Overrides are not sorted by key reference, or contain duplicates"))
				return result
			}
			previousKeyReferenceWithOverride = rawKeyReference
			keyReferencesWithOverridesHasher.Write(rawKeyReference)
		}
		if errIterOverrideKeys != nil {
			setFailure(status.Convert(errIterOverrideKeys))
			return result
		}

		cacheTagSignaturePublicKey := e.cacheTagSignaturePrivateKey.Public().(ed25519.PublicKey)
		cacheTagSignaturePKIXPublicKey, err := x509.MarshalPKIXPublicKey(cacheTagSignaturePublicKey)
		if err != nil {
			setFailure(status.Convert(err))
			return result
		}

		commonTagKeyData := (&model_tag_pb.CommonKeyDataBuilder{}).
			SetSignaturePublicKey(cacheTagSignaturePKIXPublicKey).
			SetReferenceFormat(referenceFormat.ToProto())
		for encoder := range action.Encoders.Values() {
			commonTagKeyData.AddObjectEncoders(protorecord.EmbedVerbatim(encoder))
		}
		actionTagKeyData := (&model_evaluation_cache_pb.ActionTagKeyDataBuilder{}).
			SetCommonTagKeyData(commonTagKeyData.Build()).
			SetKeyReferencesWithOverridesHash(keyReferencesWithOverridesHasher.Sum(nil)).
			SetChunkingParameters(model_core.EmbedViewWithoutReferences(actionMessage.Message.GetChunkingParameters()))
		actionTagKeyReference, err := object.NewLocalReferenceFromData(referenceFormat, object.OutgoingReferencesList[object.LocalReference]{}, protorecord.Marshal(actionTagKeyData))
		if err != nil {
			setFailure(status.Convert(err))
			return result
		}

		queues := e.evaluationQueuesFactory.NewQueues()
		keysReader := model_parser.LookupParsedObjectReader(
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[buffered.Reference](deterministicActionEncoder),
				model_parser.NewProtoListObjectParser[buffered.Reference, model_evaluation_pb.KeysView](),
			),
		)
		evaluationReader := model_parser.LookupParsedObjectReader(
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[buffered.Reference](deterministicActionEncoder),
				model_parser.NewProtoObjectParser[buffered.Reference, model_evaluation_pb.EvaluationView](),
			),
		)
		recursiveComputer := NewRecursiveComputer(
			NewLeakCheckingComputer(
				e.computerFactory.NewComputer(
					action.Namespace,
					parsedObjectPoolIngester,
					objectExporter,
					chunkingParameters,
				),
				e.registry,
				referenceFormat,
			),
			queues,
			referenceFormat,
			chunkingParameters,
			objectManager,
			model_tag.NewBoundStore(
				model_tag.NewObjectImportingBoundResolver(
					model_tag.NewStorageBackedBoundResolver(
						tag_namespacemapping.NewNamespaceAddingResolver(
							e.tagResolver,
							object.Namespace{
								InstanceName:    instanceName,
								ReferenceFormat: referenceFormat,
							},
						),
						*(*[ed25519.PublicKeySize]byte)(cacheTagSignaturePublicKey),
					),
					objectExporter,
				),
				buffered.NewTagBoundUpdater(
					objectPool,
					e.cacheTagSignaturePrivateKey,
					e.clock,
				),
			),
			actionTagKeyReference,
			evaluationReader,
			model_parser.LookupParsedObjectReader(
				parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[buffered.Reference](keyedActionEncoder),
					model_parser.NewProtoObjectParser[buffered.Reference, model_evaluation_cache_pb.LookupResultView](),
				),
			),
			keysReader,
			deterministicActionEncoder,
			keyedActionEncoder,
			e.clock,
			e.cacheLookupResultIndirectionMaximumAge,
		)

		// Create KeyState for keys for which overrides are present.
		var errIterRegisterOverrides error
		for override := range btree.AllLeaves(
			ctx,
			evaluationsReader,
			overrides,
			/* traverser = */ func(evaluation model_core.Message[model_evaluation_pb.EvaluationsView, buffered.Reference]) (model_core_pb.DecodableReferenceView, error) {
				return evaluation.Message.GetParent().GetReference(), nil
			},
			&errIterRegisterOverrides,
		) {
			overrideLeaf := override.Message.GetLeaf()
			if !overrideLeaf.IsSet() {
				setFailure(status.New(codes.InvalidArgument, "Override is not a valid leaf"))
				return result
			}
			keyReference, err := referenceFormat.NewLocalReference(overrideLeaf.GetKeyReference())
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			evaluation, err := GraphletGetEvaluation(ctx, evaluationReader, model_core.Nested(override, overrideLeaf.GetGraphlet()))
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			value, err := model_core.FlattenOpaque(model_core.Nested(evaluation, evaluation.Message.GetValue()))
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			if err := recursiveComputer.OverrideKeyState(keyReference, value); err != nil {
				setFailure(status.Convert(err))
				return result
			}
		}
		if errIterRegisterOverrides != nil {
			setFailure(status.Convert(errIterRegisterOverrides))
			return result
		}

		// Determine which keys are requested. For each of them
		// create a KeyState so that its value will be computed.
		var errIterRequestedKeys error
		var requestedKeys []model_core.TopLevelMessage[model_core_pb.TopLevelAnyView, buffered.Reference]
		var requestedKeyReferences []object.LocalReference
		for requestedKeyNode := range btree.AllLeaves(
			ctx,
			keysReader,
			model_core.Nested(actionMessage, actionMessage.Message.GetRequestedKeys()),
			/* traverser = */ func(evaluation model_core.Message[model_evaluation_pb.KeysView, buffered.Reference]) (model_core_pb.DecodableReferenceView, error) {
				return evaluation.Message.GetParent().GetReference(), nil
			},
			&errIterRequestedKeys,
		) {
			requestedKeyLeaf := requestedKeyNode.Message.GetLeaf()
			if !requestedKeyLeaf.IsSet() {
				setFailure(status.New(codes.InvalidArgument, "Key is not a valid leaf"))
				return result
			}

			requestedKey, err := model_core.FlattenAny(model_core.Nested(requestedKeyNode, requestedKeyLeaf))
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			requestedKeys = append(requestedKeys, requestedKey)

			requestedKeyReference, err := model_core.ComputeTopLevelMessageReference(requestedKey, referenceFormat)
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			requestedKeyReferences = append(requestedKeyReferences, requestedKeyReference)

		}
		if errIterRequestedKeys != nil {
			setFailure(status.Convert(errIterRequestedKeys))
			return result
		}

		var requestedKeyStates []*KeyState[buffered.Reference, buffered.ReferenceMetadata]
		for _, requestedKey := range requestedKeys {
			keyState, err := recursiveComputer.GetOrCreateKeyState(requestedKey)
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			requestedKeyStates = append(requestedKeyStates, keyState)
		}

		// Perform the build.
		errComputeAndUpload := program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
			// Launch a goroutine for reporting progress.
			dependenciesGroup.Go(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				for {
					t, tChan := e.clock.NewTimer(2 * time.Second)
					select {
					case <-ctx.Done():
						t.Stop()
						return nil
					case <-tChan:
					}

					progress, err := recursiveComputer.GetProgress(ctx)
					if err != nil {
						return err
					}

					// Store the progress in an object. As
					// objects cannot be empty, don't provide
					// a reference if the progress message is
					// empty (e.g., if all counters are zero).
					var progressReference *model_core.Decodable[object.LocalReference]
					if builtProgress := model_core.BuildPatched(progress); builtProgress.Message.SizeBytes() > 0 {
						createdProgress, err := model_core.MarshalAndEncodeDeterministic(
							builtProgress.ToMarshaler(model_format.Builder[protorecord.Built[model_evaluation_pb.ProgressView]]{}),
							referenceFormat,
							deterministicActionEncoder,
						)
						if err != nil {
							return err
						}
						capturedProgress, err := createdProgress.Value.Capture(ctx, objectManager)
						if err != nil {
							if ctx.Err() != nil {
								return nil
							}
							return err
						}
						exportedProgressReference, err := objectExporter.ExportReference(ctx, objectManager.ReferenceObject(capturedProgress))
						if err != nil {
							if ctx.Err() != nil {
								return nil
							}
							return err
						}
						decodableProgressReference := model_core.CopyDecodable(createdProgress, exportedProgressReference)
						progressReference = &decodableProgressReference
					}

					select {
					case <-ctx.Done():
					case executionEvents <- progressReference:
					}
				}
			})

			// Launch goroutines for uploading evaluation
			// results, so that subsequent builds can skip
			// evaluation.
			for i := uint32(0); i < e.uploadConcurrency; i++ {
				siblingsGroup.Go(func(ctx context.Context, siblingsGroup, group program.Group) error {
					for {
						if shouldContinue, err := recursiveComputer.ProcessNextUploadableKey(ctx); err != nil {
							return util.StatusWrap(err, "Failed to upload evaluation results")
						} else if !shouldContinue {
							return nil
						}
					}
				})
			}

			return program.RunLocal(ctx, func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
				// Launch goroutines for performing evaluation.
				queues.ProcessAllEvaluatableKeys(dependenciesGroup, recursiveComputer)

				// Launch goroutines for waiting for build completion.
				for i, requestedKeyState := range requestedKeyStates {
					siblingsGroup.Go(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
						if err := recursiveComputer.WaitForEvaluation(ctx, requestedKeyState); err != nil {
							return NestedError[buffered.Reference, buffered.ReferenceMetadata]{
								KeyState: requestedKeyStates[i],
								Err:      err,
							}
						}
						return nil
					})
				}

				// Once we've gathered all of the values we
				// are waiting for, we may also stop
				// uploading evaluation results.
				//
				// TODO: This nesting of program.RunLocal()
				// feels and calling this method against
				// recursiveComputer feels a bit convoluted.
				// Is there a way to simplify?
				dependenciesGroup.Go(func(ctx context.Context, siblingsGroup, dependenciesGroup program.Group) error {
					<-ctx.Done()
					recursiveComputer.GracefullyStopUploading()
					return nil
				})
				return nil
			})
		})

		outcomes, err := recursiveComputer.GetEvaluations(ctx, requestedKeyStates)
		if err != nil {
			setFailure(status.Convert(err))
			return result
		}
		if len(outcomes.Message) > 0 {
			createdEvaluations, err := model_core.MarshalAndEncodeDeterministic(
				outcomes.ToMarshaler(model_format.MessageListMarshaler[evaluationsNode]{}),
				referenceFormat,
				deterministicActionEncoder,
			)
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			capturedEvaluations, err := createdEvaluations.Value.Capture(ctx, objectManager)
			if err != nil {
				setFailure(status.Convert(err))
				return result
			}
			result.SetOutcomesReference(resultPatcher.AddDecodableReference(model_core.CopyDecodable(createdEvaluations, capturedEvaluations)).Build())
		}

		if errComputeAndUpload != nil {
			failure := &model_evaluation_pb.Result_FailureBuilder{}
			for {
				var nestedErr NestedError[buffered.Reference, buffered.ReferenceMetadata]
				if !errors.As(errComputeAndUpload, &nestedErr) {
					break
				}

				key, err := recursiveComputer.GetKeyStateKeyMessage(ctx, nestedErr.KeyState)
				if err != nil {
					setFailure(status.Convert(err))
					return result
				}
				failure.AddStackTraceKeys(model_core.EmbedTopLevelAny(resultPatcher, objectManager, key).Build())

				errComputeAndUpload = nestedErr.Err
			}

			result.SetFailure(failure.SetStatus(wellknown.NewStatusBuilderFromProto(status.Convert(errComputeAndUpload).Proto()).Build()).Build())
			return result
		}
		return result
	})

	// Store the result in an object. As objects cannot be empty,
	// don't return a result reference if the result message is
	// empty (e.g., if evaluation succeeded without yielding any
	// outcomes).
	var resultReference *model_core.Decodable[object.LocalReference]
	if builtResult := model_core.BuildPatched(resultMessage); builtResult.Message.SizeBytes() > 0 {
		createdResult, err := model_core.MarshalAndEncodeDeterministic(
			builtResult.ToMarshaler(model_format.Builder[protorecord.Built[model_evaluation_pb.ResultView]]{}),
			referenceFormat,
			deterministicActionEncoder,
		)
		if err != nil {
			return nil, 0, util.StatusWrap(err, "Failed to create marshal and encode result")
		}
		capturedResult, err := createdResult.Value.Capture(ctx, objectManager)
		if err != nil {
			return nil, 0, util.StatusWrap(err, "Failed to capture result")
		}
		exportedResultReference, err := objectExporter.ExportReference(ctx, objectManager.ReferenceObject(capturedResult))
		if err != nil {
			return nil, 0, util.StatusWrap(err, "Failed to export result")
		}
		decodableResultReference := model_core.CopyDecodable(createdResult, exportedResultReference)
		resultReference = &decodableResultReference
	}

	// Tags are created asynchronously. Wait for them to be written,
	// so that subsequent builds can make use of the cached
	// evaluation results.
	if err := objectPool.FlushTags(ctx); err != nil {
		return nil, 0, util.StatusWrap(err, "Failed to write cached evaluation results")
	}

	resultCode := remoteworker_pb.CurrentState_Completed_SUCCEEDED
	if resultMessage.Message.HasFailure() {
		resultCode = remoteworker_pb.CurrentState_Completed_FAILED
	}
	return resultReference, resultCode, nil
}
