package command

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"
	"bonanza.build/pkg/model/core/btree"
	"bonanza.build/pkg/model/core/spill"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_executewithstorage "bonanza.build/pkg/model/executewithstorage"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_filesystem_virtual "bonanza.build/pkg/model/filesystem/virtual"
	model_parser "bonanza.build/pkg/model/parser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_command_pb "bonanza.build/pkg/proto/model/command"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	remoteworker_pb "bonanza.build/pkg/proto/remoteworker"
	"bonanza.build/pkg/remoteworker"
	"bonanza.build/pkg/storage/dag"
	"bonanza.build/pkg/storage/object"
	object_namespacemapping "bonanza.build/pkg/storage/object/namespacemapping"
	object_suspending "bonanza.build/pkg/storage/object/suspending"

	re_clock "github.com/buildbarn/bb-remote-execution/pkg/clock"
	"github.com/buildbarn/bb-remote-execution/pkg/filesystem/pool"
	"github.com/buildbarn/bb-remote-execution/pkg/filesystem/virtual"
	runner_pb "github.com/buildbarn/bb-remote-execution/pkg/proto/runner"
	re_runner "github.com/buildbarn/bb-remote-execution/pkg/runner"
	"github.com/buildbarn/bb-storage/pkg/clock"
	"github.com/buildbarn/bb-storage/pkg/filesystem"
	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/google/uuid"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Filenames of objects to be created inside the build directory.
var (
	stdoutComponent              = path.MustNewComponent("stdout")
	stderrComponent              = path.MustNewComponent("stderr")
	inputRootDirectoryComponent  = path.MustNewComponent("root")
	serverLogsDirectoryComponent = path.MustNewComponent("server_logs")
	temporaryDirectoryComponent  = path.MustNewComponent("tmp")
	checkReadinessComponent      = path.MustNewComponent("check_readiness")
	stableInputRootComponent     = path.MustNewComponent("stable")
)

// capturingErrorLogger is an error logger that stores up to a single
// error. When the error is stored, a context cancelation function is
// invoked. This is used by localBuildExecutor to kill a build action in
// case an I/O error occurs on the FUSE file system.
type capturingErrorLogger struct {
	lock   sync.Mutex
	cancel context.CancelFunc
	error  error
}

func (el *capturingErrorLogger) Log(err error) {
	el.lock.Lock()
	defer el.lock.Unlock()

	if el.cancel != nil {
		el.error = err
		el.cancel()
		el.cancel = nil
	}
}

func (el *capturingErrorLogger) GetError() error {
	el.lock.Lock()
	defer el.lock.Unlock()

	return el.error
}

// TopLevelDirectory represents the top-level directory that is exposed
// as a virtual file system in which builds take place.
//
// Whenever an action needs to be run, the executor creates a new
// virtual file system directory and attaches it to the top-level
// directory. It is removed after the action has finished executing.
type TopLevelDirectory interface {
	AddChild(ctx context.Context, name path.Component, child virtual.DirectoryChild) error
	RemoveChild(name path.Component)
}

type localExecutor struct {
	objectDownloader                    object.Downloader[object.GlobalReference]
	objectStoreSemaphore                *semaphore.Weighted
	parsedObjectPool                    *model_parser.ParsedObjectPool
	dagUploader                         dag.Uploader[object.InstanceName, object.GlobalReference]
	objectContentsWalkerSemaphore       *semaphore.Weighted
	topLevelDirectory                   TopLevelDirectory
	handleAllocator                     virtual.StatefulHandleAllocator
	filePool                            pool.FilePool
	symlinkFactory                      virtual.SymlinkFactory
	initialContentsSorter               virtual.Sorter
	hiddenFilesMatcher                  virtual.StringMatcher
	runner                              runner_pb.RunnerClient
	clock                               clock.Clock
	uuidGenerator                       util.UUIDGenerator
	maximumWritableFileUploadDelay      time.Duration
	environmentVariables                map[string]*runner_pb.StringTemplate
	defaultAttributesSetter             virtual.DefaultAttributesSetter
	readinessCheckingDirectory          virtual.Directory
	maximumExecutionTimeoutCompensation time.Duration
	workerID                            map[string]string
	binaryEncoderFactory                model_encoding.BinaryEncoderFactory
}

// NewLocalExecutor creates an executor of command actions, running them
// on the local system. The input root of the action is exposed via the
// virtual file system, and execution of the action is requested by
// calling into a bb_runner process.
func NewLocalExecutor(
	objectDownloader object.Downloader[object.GlobalReference],
	objectStoreSemaphore *semaphore.Weighted,
	parsedObjectPool *model_parser.ParsedObjectPool,
	dagUploader dag.Uploader[object.InstanceName, object.GlobalReference],
	objectContentsWalkerSemaphore *semaphore.Weighted,
	topLevelDirectory TopLevelDirectory,
	handleAllocator virtual.StatefulHandleAllocator,
	filePool pool.FilePool,
	symlinkFactory virtual.SymlinkFactory,
	initialContentsSorter virtual.Sorter,
	hiddenFilesMatcher virtual.StringMatcher,
	runner runner_pb.RunnerClient,
	clock clock.Clock,
	uuidGenerator util.UUIDGenerator,
	maximumWritableFileUploadDelay time.Duration,
	environmentVariables map[string]string,
	defaultAttributesSetter virtual.DefaultAttributesSetter,
	maximumExecutionTimeoutCompensation time.Duration,
	workerID map[string]string,
	binaryEncoderFactory model_encoding.BinaryEncoderFactory,
) remoteworker.Executor[*model_executewithstorage.NamespacedAction, *model_core.Decodable[object.LocalReference], *model_core.Decodable[object.LocalReference]] {
	e := &localExecutor{
		objectDownloader:               objectDownloader,
		objectStoreSemaphore:           objectStoreSemaphore,
		parsedObjectPool:               parsedObjectPool,
		dagUploader:                    dagUploader,
		objectContentsWalkerSemaphore:  objectContentsWalkerSemaphore,
		topLevelDirectory:              topLevelDirectory,
		handleAllocator:                handleAllocator,
		filePool:                       filePool,
		symlinkFactory:                 symlinkFactory,
		initialContentsSorter:          initialContentsSorter,
		hiddenFilesMatcher:             hiddenFilesMatcher,
		runner:                         runner,
		clock:                          clock,
		uuidGenerator:                  uuidGenerator,
		maximumWritableFileUploadDelay: maximumWritableFileUploadDelay,
		environmentVariables:           make(map[string]*runner_pb.StringTemplate, len(environmentVariables)),
		defaultAttributesSetter:        defaultAttributesSetter,
		readinessCheckingDirectory: handleAllocator.New().AsStatelessDirectory(
			virtual.NewStaticDirectory(
				virtual.CaseSensitiveComponentNormalizer,
				nil,
			),
		),
		maximumExecutionTimeoutCompensation: maximumExecutionTimeoutCompensation,
		workerID:                            workerID,
		binaryEncoderFactory:                binaryEncoderFactory,
	}
	for name, value := range environmentVariables {
		e.environmentVariables[name] = re_runner.NewPlainStringTemplate(value)
	}
	return e
}

func (e *localExecutor) CheckReadiness(ctx context.Context) error {
	// Create a randomly named directory.
	directoryName := path.MustNewComponent(util.Must(e.uuidGenerator()).String())
	if err := e.topLevelDirectory.AddChild(
		ctx,
		directoryName,
		virtual.DirectoryChild{}.FromDirectory(e.readinessCheckingDirectory),
	); err != nil {
		return util.StatusWrap(err, "Failed to attach readiness checking directory")
	}
	defer e.topLevelDirectory.RemoveChild(directoryName)

	// Ask the runner to validate its existence.
	_, err := e.runner.CheckReadiness(ctx, &runner_pb.CheckReadinessRequest{
		Path: directoryName.String(),
	})
	return err
}

// captureLog captures the contents of a file in the server logs
// directory, so that it can be stored as a log in the outputs of the
// command. If the file is not a regular file, false is returned.
func captureLog(ctx context.Context, file virtual.LinkableLeaf, writableFileUploadDelay <-chan struct{}, fileCreationParameters *model_filesystem.FileCreationParameters) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker], bool, error) {
	openReadFrozen := virtual.ApplyOpenReadFrozen{
		WritableFileDelay: writableFileUploadDelay,
	}
	if !file.VirtualApply(&openReadFrozen) {
		return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, false, nil
	}
	if openReadFrozen.Err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, false, util.StatusWrap(openReadFrozen.Err, "Failed to open file")
	}
	fileContents, err := model_filesystem.CreateChunkDiscardingFileMerkleTree(ctx, fileCreationParameters, openReadFrozen.Reader)
	if err != nil {
		return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, false, util.StatusWrap(err, "Failed to create file Merkle tree")
	}
	return fileContents, true, nil
}

var actionObjectType = util.Must(protorecord.NewKey(model_command_pb.ActionView{}.Type()))

func (e *localExecutor) Execute(ctx context.Context, action *model_executewithstorage.NamespacedAction, executionTimeout time.Duration, executionEvents chan<- *model_core.Decodable[object.LocalReference]) (*model_core.Decodable[object.LocalReference], time.Duration, remoteworker_pb.CurrentState_Completed_Result, error) {
	// Reject actions that this worker can't process.
	if action.Type != actionObjectType {
		return nil, 0, 0, status.Error(codes.InvalidArgument, "This worker cannot execute actions of this type")
	}

	// Create a clock that compensates for time that's spent
	// downloading objects from storage. This is needed to
	// accurately enforce execution timeouts.
	suspendableClock := re_clock.NewSuspendableClock(
		e.clock,
		e.maximumExecutionTimeoutCompensation,
		/* timeoutThreshold = */ time.Second/10,
	)
	parsedObjectPoolIngester := model_parser.NewParsedObjectPoolIngester(
		e.parsedObjectPool,
		model_parser.NewDownloadingObjectReader(
			object_suspending.NewDownloader(
				object_namespacemapping.NewNamespaceAddingDownloader(
					e.objectDownloader,
					action.Namespace.InstanceName,
				),
				suspendableClock,
			),
		),
	)

	referenceFormat := action.Namespace.ReferenceFormat
	actionEncoder, err := e.binaryEncoderFactory.NewDeterministicBinaryEncoder(
		action.Encoders,
		uint32(referenceFormat.GetMaximumObjectSizeBytes()),
	)
	if err != nil {
		return nil, 0, 0, util.StatusWrapWithCode(err, codes.InvalidArgument, "Invalid action encoders")
	}

	var virtualExecutionDuration time.Duration
	var resultStatusCode codes.Code
	result := model_core.MustBuildPatchedMessage(func(resultPatcher *model_core.ReferencePatcher[dag.ObjectContentsWalker]) *model_command_pb.ResultBuilder {
		// Fetch the Command message, so that we know the arguments
		// and environment variables of the process to spawn.
		result := &model_command_pb.ResultBuilder{}
		workerID := make([]protorecord.Built[model_command_pb.WorkerIdPropertyView], 0, len(e.workerID))
		for _, key := range slices.Sorted(maps.Keys(e.workerID)) {
			workerID = append(
				workerID,
				(&model_command_pb.WorkerIdPropertyBuilder{}).
					SetKey(key).
					SetValue(e.workerID[key]).
					Build(),
			)
		}
		result.SetWorkerId(protorecord.BuildRepeatedMessage(workerID...))
		setStatus := func(s *status.Status) {
			resultStatusCode = s.Code()
			result.SetStatus(wellknown.NewStatusBuilderFromProto(s.Proto()).Build())
		}
		actionReader := model_parser.LookupParsedObjectReader[object.LocalReference](
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_command_pb.ActionView](),
			),
		)
		// An action that is not backed by an object is empty.
		actionMessage := model_core.NewSimpleMessage[object.LocalReference](model_command_pb.ActionView{})
		if action.Reference != nil {
			var err error
			actionMessage, err = actionReader.ReadObject(ctx, *action.Reference)
			if err != nil {
				setStatus(status.Convert(util.StatusWrap(err, "Failed to read action")))
				return result
			}
		}

		commandReader := model_parser.LookupParsedObjectReader[object.LocalReference](
			parsedObjectPoolIngester,
			model_parser.NewChainedObjectParser(
				model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
				model_parser.NewProtoObjectParser[object.LocalReference, model_command_pb.CommandView](),
			),
		)
		command, err := model_parser.Dereference(ctx, commandReader, model_core.Nested(actionMessage, actionMessage.Message.GetCommandReference()))
		if err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Failed to read command")))
			return result
		}

		// If the command requires a stable input root path, we
		// should attach the build directory name under a fixed
		// name. We ideally don't want to do this, because it
		// limits prevents any form of parallelism.
		var buildDirectoryUUID uuid.UUID
		if u := command.Message.GetStableInputRootPathUuid(); u != "" {
			buildDirectoryUUID, err = uuid.Parse(u)
			if err != nil {
				setStatus(status.Convert(util.StatusWrap(err, "Invalid stable input root path UUID")))
				return result
			}
		} else {
			buildDirectoryUUID = util.Must(e.uuidGenerator())
		}

		buildDirectoryName := path.MustNewComponent(buildDirectoryUUID.String())
		buildDirectoryPath := (*path.Trace)(nil).Append(buildDirectoryName)
		inputRootDirectory := buildDirectoryPath.Append(inputRootDirectoryComponent).GetUNIXString()

		// Convert arguments and environment variables stored in B-trees
		// backed by storage to plain lists, so that they can be sent to
		// the runner.
		argumentsRoot, err := spill.GetList(ctx, commandReader, command, model_command_pb.CommandView.GetArguments)
		if err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Failed to read arguments")))
			return result
		}
		var arguments []*runner_pb.StringTemplate
		var errIter error
		for argument := range btree.AllLeaves(
			ctx,
			model_parser.LookupParsedObjectReader(
				parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
					model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[model_command_pb.Command_ArgumentNodeView]](),
				),
			),
			argumentsRoot,
			&errIter,
		) {
			runnerArgument, err := newRunnerStringTemplate(argument.Message, inputRootDirectory)
			if err != nil {
				setStatus(status.Convert(util.StatusWrapf(err, "Invalid argument at index %d", len(arguments))))
				return result
			}
			arguments = append(arguments, runnerArgument)
		}
		if errIter != nil {
			setStatus(status.Convert(util.StatusWrap(errIter, "Failed to iterate arguments")))
			return result
		}

		environmentVariablesRoot, err := spill.GetList(ctx, commandReader, command, model_command_pb.CommandView.GetEnvironmentVariables)
		if err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Failed to read environment variables")))
			return result
		}
		environmentVariables := maps.Clone(e.environmentVariables)
		for environmentVariable := range btree.AllLeaves(
			ctx,
			model_parser.LookupParsedObjectReader(
				parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
					model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[model_command_pb.EnvironmentVariableListView]](),
				),
			),
			environmentVariablesRoot,
			&errIter,
		) {
			name := environmentVariable.Message.GetName()
			value, err := newRunnerStringTemplate(environmentVariable.Message.GetValue(), inputRootDirectory)
			if err != nil {
				setStatus(status.Convert(util.StatusWrapf(err, "Invalid value of environment variable %#v", name)))
				return result
			}
			if environmentVariables == nil {
				environmentVariables = map[string]*runner_pb.StringTemplate{}
			}
			environmentVariables[name] = value
		}
		if errIter != nil {
			setStatus(status.Convert(util.StatusWrap(errIter, "Failed to iterate environment variables")))
			return result
		}

		// Error logger to terminate execution and capture I/O error events.
		ctxWithIOError, cancelIOError := context.WithCancel(ctx)
		defer cancelIOError()
		ioErrorCapturer := &capturingErrorLogger{cancel: cancelIOError}

		fileCreationParameters, err := model_filesystem.NewFileCreationParameters(
			command.Message.GetFileCreationParameters(),
			referenceFormat,
			e.binaryEncoderFactory,
		)
		if err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Invalid file creation parameters")))
			return result
		}
		directoryCreationParameters, err := model_filesystem.NewDirectoryCreationParameters(
			command.Message.GetDirectoryCreationParameters(),
			referenceFormat,
			e.binaryEncoderFactory,
		)
		if err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Invalid directory creation parameters")))
			return result
		}
		directoryEncoder := directoryCreationParameters.GetEncoder()

		// Create build directory and expose it via the virtual file system.
		namedAttributesFactory := virtual.NewInMemoryNamedAttributesFactory(
			virtual.NewHandleAllocatingFileAllocator(
				virtual.NewPoolBackedFileAllocator(
					e.filePool,
					ioErrorCapturer,
					e.defaultAttributesSetter,
					virtual.InNamedAttributeDirectoryNamedAttributesFactory,
				),
				e.handleAllocator,
			),
			e.symlinkFactory,
			ioErrorCapturer,
			e.handleAllocator,
			e.clock,
		)
		fileAllocator := virtual.NewPoolBackedFileAllocator(
			e.filePool,
			ioErrorCapturer,
			e.defaultAttributesSetter,
			namedAttributesFactory,
		)
		buildDirectory := virtual.NewInMemoryPrepopulatedDirectory(
			virtual.NewHandleAllocatingFileAllocator(fileAllocator, e.handleAllocator),
			e.symlinkFactory,
			ioErrorCapturer,
			e.handleAllocator,
			e.initialContentsSorter,
			e.hiddenFilesMatcher,
			e.clock,
			virtual.CaseSensitiveComponentNormalizer,
			e.defaultAttributesSetter,
			namedAttributesFactory,
		)
		defer buildDirectory.RemoveAllChildren(true)

		// For regular build actions we want input files to be
		// read-only. This matches the behavior of existing
		// tools like Bazel and Buildbarn. However, repository
		// rules require input files to be writable.
		inputFileReader := model_filesystem.NewFileReader(
			model_parser.LookupParsedObjectReader(
				parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[object.LocalReference](fileCreationParameters.GetFileContentsListEncoder()),
					model_filesystem.NewFileContentsListObjectParser[object.LocalReference](),
				),
			),
			model_parser.LookupParsedObjectReader(
				parsedObjectPoolIngester,
				model_parser.NewChainedObjectParser(
					model_parser.NewEncodedObjectParser[object.LocalReference](fileCreationParameters.GetChunkEncoder()),
					model_parser.NewBytesValueObjectParser[object.LocalReference](),
				),
			),
			e.objectStoreSemaphore,
		)
		var inputFileFactory model_filesystem_virtual.FileFactory
		if command.Message.GetNeedsWritableInputFiles() {
			inputFileFactory = model_filesystem_virtual.NewStatefulHandleAllocatingFileFactory(
				model_filesystem_virtual.NewMutationTrackingFileFactory(
					model_filesystem_virtual.NewObjectInitializedFileFactory(
						ctxWithIOError,
						inputFileReader,
						fileAllocator,
					),
				),
				e.handleAllocator,
			)
		} else {
			inputFileFactory = model_filesystem_virtual.NewStatelessHandleAllocatingFileFactory(
				model_filesystem_virtual.NewObjectBackedFileFactory(
					ctxWithIOError,
					inputFileReader,
					ioErrorCapturer,
				),
				e.handleAllocator.New(),
			)
		}

		// Create subdirectories that should be present when the command
		// is executed, such as the input root directory.
		// Empty input roots are not backed by an object.
		inputRootContentsFetcher := virtual.EmptyInitialContentsFetcher
		if inputRootReferenceMessage := actionMessage.Message.GetInputRootReference().GetReference(); inputRootReferenceMessage.IsSet() {
			inputRootReference, err := model_core.FlattenDecodableReference(model_core.Nested(actionMessage, inputRootReferenceMessage))
			if err != nil {
				setStatus(status.Convert(util.StatusWrap(err, "Invalid input root reference")))
				return result
			}
			inputRootContentsFetcher = model_filesystem_virtual.NewObjectBackedInitialContentsFetcher(
				ctxWithIOError,
				model_parser.LookupParsedObjectReader(
					parsedObjectPoolIngester,
					model_parser.NewChainedObjectParser(
						model_parser.NewEncodedObjectParser[object.LocalReference](directoryEncoder),
						model_filesystem.NewDirectoryClusterObjectParser[object.LocalReference](),
					),
				),
				inputFileFactory,
				e.symlinkFactory,
				inputRootReference,
			)
		}
		if err := buildDirectory.CreateChildren(map[path.Component]virtual.InitialChild{
			inputRootDirectoryComponent:  virtual.InitialChild{}.FromDirectory(inputRootContentsFetcher),
			serverLogsDirectoryComponent: virtual.InitialChild{}.FromDirectory(virtual.EmptyInitialContentsFetcher),
			temporaryDirectoryComponent:  virtual.InitialChild{}.FromDirectory(virtual.EmptyInitialContentsFetcher),
		}, false); err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Failed to create initial children of build directory")))
			return result
		}

		if err := e.topLevelDirectory.AddChild(ctx, buildDirectoryName, virtual.DirectoryChild{}.FromDirectory(buildDirectory)); err != nil {
			setStatus(status.Convert(util.StatusWrap(err, "Failed to attach build directory")))
			return result
		}
		defer e.topLevelDirectory.RemoveChild(buildDirectoryName)

		// TODO: This is currently needed, because NFSv4 caches
		// directory entries even if we fully disable any form of
		// caching. Figure out what's going on here, so we can get rid
		// of this unnecessary delay.
		if command.Message.GetStableInputRootPathUuid() != "" {
			time.Sleep(1)
		}

		// Invoke the command. Standard output and standard
		// error are written into the server logs directory, so
		// that they are captured together with any other logs
		// the runner chooses to write.
		serverLogsDirectoryPath := buildDirectoryPath.Append(serverLogsDirectoryComponent)
		ctxWithTimeout, cancelTimeout := suspendableClock.NewContextWithTimeout(ctxWithIOError, executionTimeout)
		runResponse, runErr := e.runner.Run(ctxWithTimeout, &runner_pb.RunRequest{
			Arguments:            arguments,
			EnvironmentVariables: environmentVariables,
			WorkingDirectory:     command.Message.GetWorkingDirectory(),
			StdoutPath:           serverLogsDirectoryPath.Append(stdoutComponent).GetUNIXString(),
			StderrPath:           serverLogsDirectoryPath.Append(stderrComponent).GetUNIXString(),
			InputRootDirectory:   inputRootDirectory,
			TemporaryDirectory:   buildDirectoryPath.Append(temporaryDirectoryComponent).GetUNIXString(),
			ServerLogsDirectory:  serverLogsDirectoryPath.GetUNIXString(),
		})

		// Determine the amount of time the action ran, minus the time
		// it was delayed reading data from storage.
		cancelTimeout()
		<-ctxWithTimeout.Done()
		if d, ok := ctxWithTimeout.Value(re_clock.UnsuspendedDurationKey{}).(time.Duration); ok {
			virtualExecutionDuration = d
		}

		setError := func(err error) {
			if !result.HasStatus() {
				setStatus(status.Convert(err))
			}
		}

		// If an I/O error occurred during execution, attach any errors
		// related to it to the response first. These errors should be
		// preferred over the cancelation errors that are a result of it.
		if err := ioErrorCapturer.GetError(); err != nil {
			setError(err)
		}

		// Attach the exit code or execution error.
		if runErr == nil {
			result.SetExitCode(runResponse.ExitCode)
			auxiliaryMetadata := make([]protorecord.Built[wellknown.AnyView], 0, len(runResponse.ResourceUsage))
			for _, usage := range runResponse.ResourceUsage {
				auxiliaryMetadata = append(auxiliaryMetadata, wellknown.NewAnyBuilderFromProto(usage).Build())
			}
			result.SetAuxiliaryMetadata(protorecord.BuildRepeatedMessage(auxiliaryMetadata...))
		} else {
			setError(util.StatusWrap(runErr, "Failed to run command"))
		}

		writableFileUploadDelayCtx, writableFileUploadDelayCancel := e.clock.NewContextWithTimeout(ctx, e.maximumWritableFileUploadDelay)
		defer writableFileUploadDelayCancel()
		writableFileUploadDelayChan := writableFileUploadDelayCtx.Done()

		// Capture logs and output files.
		outputs := &model_command_pb.OutputsBuilder{}
		outputsPatcher := model_core.NewReferencePatcher[dag.ObjectContentsWalker]()

		var logSizesBytes []uint64
		if serverLogs, err := buildDirectory.LookupChild(serverLogsDirectoryComponent); err != nil {
			setError(util.StatusWrap(err, "Failed to look up server logs directory"))
		} else if serverLogsDirectory, _ := serverLogs.GetPair(); serverLogsDirectory == nil {
			setError(status.Error(codes.InvalidArgument, "Server logs directory is not a directory"))
		} else if _, serverLogsFiles, err := serverLogsDirectory.LookupAllChildren(); err != nil {
			setError(util.StatusWrap(err, "Failed to look up files in server logs directory"))
		} else {
			// Capture all regular files in the server logs
			// directory as logs. LookupAllChildren() returns
			// files in alphabetical order, which is the order
			// in which logs need to be stored.
			var logs []protorecord.Built[model_command_pb.LogView]
			for _, file := range serverLogsFiles {
				name := file.Name.String()
				contents, isRegularFile, err := captureLog(ctx, file.Child, writableFileUploadDelayChan, fileCreationParameters)
				if err != nil {
					setError(util.StatusWrapf(err, "Failed to capture log %#v", name))
					continue
				}
				if !isRegularFile {
					continue
				}
				log := (&model_command_pb.LogBuilder{}).SetName(name)
				var sizeBytes uint64
				if contents.Message.IsSet() {
					topLevelContents, _ := model_core.SortAndSetReferences(contents)
					sizeBytes = model_filesystem.GetFileContentsStats(topLevelContents.Message).GetTotalSizeBytes()
					log.SetContents(contents.Merge(outputsPatcher))
				} else {
					contents.Discard()
				}
				logSizesBytes = append(logSizesBytes, sizeBytes)
				logs = append(logs, log.Build())
			}
			outputs.SetLogs(protorecord.BuildRepeatedMessage(logs...))
		}

		if pattern, err := spill.Get(ctx, commandReader, command, model_command_pb.CommandView.GetOutputPathPattern); err != nil {
			setError(util.StatusWrap(err, "Failed to read output path pattern"))
		} else if pattern.Message.IsSet() {
			if inputRoot, err := buildDirectory.LookupChild(inputRootDirectoryComponent); err != nil {
				setError(util.StatusWrap(err, "Failed to look up input root directory"))
			} else if inputRootDirectory, _ := inputRoot.GetPair(); inputRootDirectory == nil {
				setError(util.StatusWrap(err, "Input root is not a directory"))
			} else {
				group, groupCtx := errgroup.WithContext(ctx)
				var outputRoot model_filesystem.CreatedDirectory[dag.ObjectContentsWalker]
				group.Go(func() error {
					return model_filesystem.CreateDirectoryMerkleTree(
						groupCtx,
						// TODO: Should this be a separate semaphore?
						e.objectContentsWalkerSemaphore,
						group,
						directoryCreationParameters,
						&prepopulatedCapturableDirectory{
							options: &prepopulatedCapturableDirectoryOptions{
								context: groupCtx,
								pathPatternReader: model_parser.LookupParsedObjectReader[object.LocalReference](
									parsedObjectPoolIngester,
									model_parser.NewChainedObjectParser(
										model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
										model_parser.NewProtoObjectParser[object.LocalReference, model_command_pb.PathPatternView](),
									),
								),
								pathPatternChildListReader: model_parser.LookupParsedObjectReader[object.LocalReference](
									parsedObjectPoolIngester,
									model_parser.NewChainedObjectParser(
										model_parser.NewEncodedObjectParser[object.LocalReference](actionEncoder),
										model_parser.NewProtoObjectParser[object.LocalReference, list_pb.ListView[model_command_pb.PathPattern_ChildNodeView]](),
									),
								),
								writableFileUploadDelay: writableFileUploadDelayChan,
								fileCreationParameters:  fileCreationParameters,
							},
							directory: inputRootDirectory,
							pattern:   pattern,
						},
						model_filesystem.NewSimpleDirectoryMerkleTreeCapturer(model_core.WalkableCreatedObjectCapturer),
						&outputRoot,
					)
				})
				if err := group.Wait(); err == nil {
					model_filesystem.SetCreatedDirectoryEntries(&outputRoot, outputsPatcher, outputs.SetOutputRoot)
				} else {
					setError(util.StatusWrap(err, "Failed to capture output root"))
				}
			}
		}

		if builtOutputs := outputs.Build(); builtOutputs.SizeBytes() > 0 {
			// Action has one or more outputs. Upload them and
			// attach a reference to the result message.
			if createdObject, err := model_core.MarshalAndEncodeDeterministic(
				model_core.NewPatchedMessage[protorecord.PayloadBuilder](builtOutputs, outputsPatcher),
				referenceFormat,
				directoryEncoder,
			); err != nil {
				// TODO: Does this properly release all resources?
				setError(util.StatusWrap(err, "Failed to marshal outputs"))
			} else if createdObjectReference, err := createdObject.Value.Capture(ctx, model_core.WalkableCreatedObjectCapturer); err != nil {
				setError(util.StatusWrap(err, "Failed to capture outputs"))
			} else {
				result.SetOutputsReference(resultPatcher.AddDecodableReference(model_core.CopyDecodable(createdObject, createdObjectReference)).Build())

				// The runner does not report when data
				// was written to the logs. Emit a single
				// segment containing all data written to
				// the logs.
				//
				// TODO: Capture timing information if
				// supported by the runner.
				if slices.ContainsFunc(logSizesBytes, func(sizeBytes uint64) bool { return sizeBytes > 0 }) {
					result.SetLogTimings(protorecord.BuildRepeatedMessage(
						(&model_command_pb.LogTimingBuilder{}).
							SetTotalDelay((&wellknown.DurationBuilder{}).Build()).
							SetLogSizesBytes(protorecord.BuildRepeatedInt[uint64](logSizesBytes...)).Build(),
					))
				}
			}
		}
		return result
	})

	// Store the result in an object. As objects cannot be empty,
	// don't return a result reference if the result message is
	// empty.
	var resultReference *model_core.Decodable[object.LocalReference]
	if builtResult := model_core.BuildPatched(result); builtResult.Message.SizeBytes() > 0 {
		createdResult, err := model_core.MarshalAndEncodeDeterministic(
			builtResult,
			referenceFormat,
			actionEncoder,
		)
		if err != nil {
			return nil, 0, 0, util.StatusWrap(err, "Failed to create marshal and encode result")
		}
		localResultReference := createdResult.Value.GetLocalReference()
		if err := e.dagUploader.UploadDAG(
			ctx,
			action.Namespace.WithLocalReference(localResultReference),
			dag.NewSimpleObjectContentsWalker(
				createdResult.Value.Contents,
				createdResult.Value.Metadata,
			),
		); err != nil {
			return nil, 0, 0, util.StatusWrap(err, "Failed to upload result")
		}
		decodableResultReference := model_core.CopyDecodable(createdResult, localResultReference)
		resultReference = &decodableResultReference
	}

	resultCode := remoteworker_pb.CurrentState_Completed_SUCCEEDED
	if resultStatusCode != codes.OK {
		if resultStatusCode == codes.DeadlineExceeded {
			resultCode = remoteworker_pb.CurrentState_Completed_TIMED_OUT
		} else {
			resultCode = remoteworker_pb.CurrentState_Completed_FAILED
		}
	} else if result.Message.GetExitCode() != 0 {
		resultCode = remoteworker_pb.CurrentState_Completed_FAILED
	}
	return resultReference, virtualExecutionDuration, resultCode, nil
}

type prepopulatedCapturableDirectoryOptions struct {
	context                    context.Context
	pathPatternReader          model_parser.MessageObjectReader[object.LocalReference, model_command_pb.PathPatternView]
	pathPatternChildListReader model_parser.MessageObjectReader[object.LocalReference, list_pb.ListView[model_command_pb.PathPattern_ChildNodeView]]

	writableFileUploadDelay <-chan struct{}
	fileCreationParameters  *model_filesystem.FileCreationParameters
}

type prepopulatedCapturableDirectory struct {
	options         *prepopulatedCapturableDirectoryOptions
	directory       virtual.PrepopulatedDirectory
	pattern         model_core.Message[model_command_pb.PathPatternView, object.LocalReference]
	patternChildren atomic.Pointer[[]model_core.Message[model_command_pb.PathPattern_ChildView, object.LocalReference]]
}

// getPatternChildren returns the children of the path pattern that
// applies to the current directory, sorted by name. If all children
// of the directory should be captured, nil is returned.
func (d *prepopulatedCapturableDirectory) getPatternChildren() ([]model_core.Message[model_command_pb.PathPattern_ChildView, object.LocalReference], error) {
	if patternChildren := d.patternChildren.Load(); patternChildren != nil {
		return *patternChildren, nil
	}

	patternChildren, err := PathPatternGetChildren(d.options.context, d.options.pathPatternReader, d.options.pathPatternChildListReader, d.pattern)
	if err != nil {
		return nil, err
	}

	d.patternChildren.Store(&patternChildren)
	return patternChildren, nil
}

func (*prepopulatedCapturableDirectory) Close() error {
	return nil
}

func (d *prepopulatedCapturableDirectory) ReadDir() ([]filesystem.FileInfo, error) {
	entries, err := d.directory.ReadDir()
	if err != nil {
		return nil, err
	}

	patternChildren, err := d.getPatternChildren()
	if err != nil {
		return nil, err
	}
	if patternChildren == nil {
		// We should capture the entire directory.
		return entries, nil
	}

	// We should only capture certain children. Filter the results
	// of ReadDir() by name.
	var filteredEntries []filesystem.FileInfo
	permittedEntryIndex := 0
	for len(entries) > 0 && permittedEntryIndex < len(patternChildren) {
		if cmp := strings.Compare(entries[0].Name().String(), patternChildren[permittedEntryIndex].Message.GetName()); cmp < 0 {
			entries = entries[1:]
		} else if cmp > 0 {
			permittedEntryIndex++
		} else {
			filteredEntries = append(filteredEntries, entries[0])
			entries = entries[1:]
			permittedEntryIndex++
		}
	}
	return filteredEntries, nil
}

func (d *prepopulatedCapturableDirectory) Readlink(name path.Component) (path.Parser, error) {
	child, err := d.directory.LookupChild(name)
	if err != nil {
		return nil, err
	}

	_, leaf := child.GetPair()
	if leaf == nil {
		return nil, syscall.EISDIR
	}

	var attributes virtual.Attributes
	leaf.VirtualGetAttributes(context.TODO(), virtual.AttributesMaskSymlinkTarget, &attributes)
	symlinkTarget, ok := attributes.GetSymlinkTarget()
	if !ok {
		return nil, syscall.EINVAL
	}
	return symlinkTarget, nil
}

func (d *prepopulatedCapturableDirectory) EnterCapturableDirectory(name path.Component) (*model_filesystem.CreatedDirectory[dag.ObjectContentsWalker], model_filesystem.CapturableDirectory[dag.ObjectContentsWalker, dag.ObjectContentsWalker], error) {
	patternChildren, err := d.getPatternChildren()
	if err != nil {
		return nil, nil, err
	}

	var childPattern model_core.Message[model_command_pb.PathPatternView, object.LocalReference]
	if patternChildren != nil {
		// Determine if the requested directory is part of the
		// path pattern. If not, hide it.
		nameStr := name.String()
		index, ok := sort.Find(
			len(patternChildren),
			func(i int) int { return strings.Compare(nameStr, patternChildren[i].Message.GetName()) },
		)
		if !ok {
			return nil, nil, syscall.ENOENT
		}

		// Extract the pattern to apply to the child.
		patternChild := patternChildren[index]
		childPatternMessage := patternChild.Message.GetPattern()
		if !childPatternMessage.IsSet() {
			return nil, nil, status.Error(codes.InvalidArgument, "Missing path pattern")
		}
		childPattern = model_core.Nested(patternChild, childPatternMessage)
	} else {
		// The current directory should be captured without any
		// filtering. Also don't apply any filtering in the
		// child directory.
		childPattern = model_core.NewSimpleMessage[object.LocalReference](model_command_pb.PathPatternView{})
	}

	child, err := d.directory.LookupChild(name)
	if err != nil {
		return nil, nil, err
	}
	childDirectory, _ := child.GetPair()
	if childDirectory == nil {
		return nil, nil, syscall.ENOTDIR
	}

	var getRawDirectory model_filesystem_virtual.ApplyGetRawDirectory
	if childDirectory.VirtualApply(&getRawDirectory) {
		// The current directory is still backed by an
		// InitialContentsFetcher, meaning it hasn't been
		// accessed yet.
		//
		// Instead of traversing into it and computing a Merkle
		// tree, use the original directory entries that back
		// the InitialContentsFetcher.
		if err := getRawDirectory.Err; err != nil {
			return nil, nil, err
		}
		createdDirectory, err := model_filesystem.NewCreatedDirectoryFromView(
			getRawDirectory.RawDirectory,
			model_core.ExistingObjectCapturerFunc[object.LocalReference, dag.ObjectContentsWalker](
				func(object.LocalReference) dag.ObjectContentsWalker {
					return dag.ExistingObjectContentsWalker
				},
			),
		)
		return createdDirectory, nil, err
	}

	return nil,
		&prepopulatedCapturableDirectory{
			options:   d.options,
			directory: childDirectory,
			pattern:   childPattern,
		},
		nil
}

func (d *prepopulatedCapturableDirectory) OpenForFileMerkleTreeCreation(name path.Component) (model_filesystem.CapturableFile[dag.ObjectContentsWalker], error) {
	child, err := d.directory.LookupChild(name)
	if err != nil {
		return nil, err
	}
	return &prepopulatedCapturableFile{
		options: d.options,
		node:    child.GetNode(),
	}, nil
}

type prepopulatedCapturableFile struct {
	options *prepopulatedCapturableDirectoryOptions
	node    virtual.Node
}

func (f *prepopulatedCapturableFile) CreateFileMerkleTree(ctx context.Context) (model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker], error) {
	// Read-only object store backed files.
	var getFileContents model_filesystem_virtual.ApplyGetFileContents
	if f.node.VirtualApply(&getFileContents) {
		return model_filesystem.FileContentsEntryToBuilder(&getFileContents.FileContents), nil
	}

	// Mutable files created during execution.
	openReadFrozen := virtual.ApplyOpenReadFrozen{
		WritableFileDelay: f.options.writableFileUploadDelay,
	}
	if f.node.VirtualApply(&openReadFrozen) {
		if openReadFrozen.Err != nil {
			return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, util.StatusWrap(openReadFrozen.Err, "Failed to open file")
		}
		fileContents, err := model_filesystem.CreateChunkDiscardingFileMerkleTree(ctx, f.options.fileCreationParameters, openReadFrozen.Reader)
		if err != nil {
			return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, util.StatusWrap(err, "Failed to create file Merkle tree")
		}
		return fileContents, nil
	}

	return model_core.PatchedMessage[protorecord.Built[model_filesystem_pb.FileContentsView], dag.ObjectContentsWalker]{}, status.Error(codes.InvalidArgument, "File is of an incorrect type")
}

func (prepopulatedCapturableFile) Discard() {}

// newRunnerStringTemplate converts a StringTemplate contained in a
// Command to one that can be sent to the runner. The runner only
// provides the absolute path of the build directory, so the absolute
// path of the input root directory is expressed relative to it.
func newRunnerStringTemplate(template model_command_pb.StringTemplateView, inputRootDirectory string) (*runner_pb.StringTemplate, error) {
	runnerTemplate := &runner_pb.StringTemplate{Prefix: template.GetPrefix()}
	for index, part := range template.GetParts().All() {
		switch part.WhichDirective() {
		case model_command_pb.StringTemplate_Part_InputRootAbsolutePath_case:
			runnerTemplate.Parts = append(runnerTemplate.Parts, &runner_pb.StringTemplate_Part{
				Directive: &runner_pb.StringTemplate_Part_BuildDirectoryAbsolutePath{
					BuildDirectoryAbsolutePath: &emptypb.Empty{},
				},
				Suffix: "/" + inputRootDirectory + part.GetSuffix(),
			})
		default:
			return nil, status.Errorf(codes.InvalidArgument, "Part at index %d does not contain a known directive", index)
		}
	}
	return runnerTemplate, nil
}
