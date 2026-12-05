package analysis_test

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_analysis "bonanza.build/pkg/model/analysis"
	"bonanza.build/pkg/model/chunking"
	model_core "bonanza.build/pkg/model/core"
	model_encoding "bonanza.build/pkg/model/encoding"
	model_filesystem "bonanza.build/pkg/model/filesystem"
	model_format "bonanza.build/pkg/model/format"
	model_parser "bonanza.build/pkg/model/parser"
	model_starlark "bonanza.build/pkg/model/starlark"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_filesystem_pb "bonanza.build/pkg/proto/model/filesystem"
	model_starlark_pb "bonanza.build/pkg/proto/model/starlark"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"golang.org/x/sync/semaphore"

	"go.uber.org/mock/gomock"
)

// baseComputerTester can be used to simulate invocations of build
// analysis functions.
type baseComputerTester struct {
	computer                 model_analysis.Computer[model_core.CreatedObjectTree, model_core.CreatedObjectTree]
	parsedObjectPoolIngester *model_parser.ParsedObjectPoolIngester[model_core.CreatedObjectTree]
	filePool                 *MockFilePool
}

// newBaseComputerTester creates a new instance of BaseComputer that has
// all of its dependencies mocked.
//
// As references to object inputs and metadata of object outputs are of
// type model_core.CreatedObjectTree, the resulting BaseComputer does
// not depend on any storage access.
func newBaseComputerTester(ctrl *gomock.Controller) *baseComputerTester {
	buildSpecificationEncoder := NewMockDeterministicBinaryEncoder(ctrl)
	buildSpecificationEncoder.EXPECT().GetDecodingParametersSizeBytes().Return(16).AnyTimes()
	executionClient := NewMockExecutionClientForTesting(ctrl)
	filePool := NewMockFilePool(ctrl)
	parsedObjectPoolIngester := model_parser.NewParsedObjectPoolIngester(
		/* pool = */ nil,
		createdObjectReader{},
	)

	bzlFileBuiltins, buildFileBuiltins := model_starlark.GetBuiltins[model_core.CreatedObjectTree, model_core.CreatedObjectTree]()

	return &baseComputerTester{
		computer: model_analysis.NewBaseComputer[model_core.CreatedObjectTree, model_core.CreatedObjectTree](
			parsedObjectPoolIngester,
			object.SHA256V1ReferenceFormat,
			util.Must(chunking.NewParameters(32*1024, 8*32*1024, object.SHA256V1ReferenceFormat)),
			filePool,
			executionClient,
			bzlFileBuiltins,
			buildFileBuiltins,
			semaphore.NewWeighted(1),
			model_encoding.NewBinaryEncoderFactory(true),
		),
		parsedObjectPoolIngester: parsedObjectPoolIngester,
		filePool:                 filePool,
	}
}

// expectCaptureCreatedObject can be called by tests to indicate that
// the analysis function may create new objects.
func (baseComputerTester) expectCaptureCreatedObject(e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().CaptureCreatedObject(gomock.Any(), gomock.Any()).
		DoAndReturn(func(ctx context.Context, createdObject model_core.CreatedObject[model_core.CreatedObjectTree]) (model_core.CreatedObjectTree, error) {
			return model_core.CreatedObjectTree(createdObject), nil
		})
}

// expectCaptureExistingObject can be called by tests to indicate that
// the analysis function may forward objects to other functions.
func (baseComputerTester) expectCaptureExistingObject(e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().CaptureExistingObject(gomock.Any()).
		DoAndReturn(func(reference model_core.CreatedObjectTree) model_core.CreatedObjectTree {
			return reference
		})
}

// expectGetDirectoryCreationParametersObject can be called by
// tests to indicate that the analysis function needs access to
// attributes necessary for creating new directories.
func (bct *baseComputerTester) expectGetDirectoryCreationParametersObject(t *testing.T, e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().GetDirectoryCreationParametersObject(
		eqKey(&model_analysis_pb.DirectoryCreationParameters_KeyBuilder{}),
	).Return(bct.newDirectoryCreationParameters(), true)
}

// newDirectoryCreationParameters returns the attributes necessary for
// creating new directories that analysis functions obtain from
// DirectoryCreationParameters.
func (baseComputerTester) newDirectoryCreationParameters() *model_filesystem.DirectoryCreationParameters {
	return util.Must(model_filesystem.NewDirectoryCreationParameters(
		protorecord.ToView(
			(&model_filesystem_pb.DirectoryCreationParametersBuilder{}).
				SetAccess((&model_filesystem_pb.DirectoryAccessParametersBuilder{}).Build()).
				SetDirectoriesParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1<<15).
					SetHorizonSizeBytes(1<<18).Build()).
				Build(),
		),
		util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
		model_encoding.NewBinaryEncoderFactory(true),
	))
}

// expectGetFileCreationParametersObject can be called by tests to
// indicate that the analysis function needs access to attributes
// necessary for creating new files.
func (bct *baseComputerTester) expectGetFileCreationParametersObject(t *testing.T, e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().GetFileCreationParametersObject(
		eqKey(&model_analysis_pb.FileCreationParameters_KeyBuilder{}),
	).Return(bct.newFileCreationParameters(), true)
}

// newFileCreationParameters returns the attributes necessary for
// creating new files that analysis functions obtain from
// FileCreationParameters.
func (baseComputerTester) newFileCreationParameters() *model_filesystem.FileCreationParameters {
	return util.Must(model_filesystem.NewFileCreationParameters(
		protorecord.ToView(
			(&model_filesystem_pb.FileCreationParametersBuilder{}).
				SetAccess((&model_filesystem_pb.FileAccessParametersBuilder{}).Build()).
				SetChunkParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1<<16).
					SetHorizonSizeBytes(1<<19).Build()).
				SetFileContentsListParameters((&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(1<<16).
					SetHorizonSizeBytes(8<<16).Build()).
				Build(),
		),
		util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
		model_encoding.NewBinaryEncoderFactory(true),
	))
}

// expectGetFileAccessParametersObject can be called by tests to
// indicate that the analysis function needs access to attributes
// necessary for reading existing files.
func (bct *baseComputerTester) expectGetFileAccessParametersObject(t *testing.T, e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().GetFileAccessParametersObject(
		eqKey(&model_analysis_pb.FileAccessParameters_KeyBuilder{}),
	).Return(bct.newFileReader(), true)
}

// newFileReader returns the reader of existing files that analysis
// functions obtain from FileAccessParameters.
func (bct *baseComputerTester) newFileReader() *model_filesystem.FileReader[model_core.CreatedObjectTree] {
	return model_filesystem.NewFileReader(
		model_parser.LookupParsedObjectReader(
			bct.parsedObjectPoolIngester,
			model_filesystem.NewFileContentsListObjectParser[model_core.CreatedObjectTree](),
		),
		model_parser.LookupParsedObjectReader(
			bct.parsedObjectPoolIngester,
			model_parser.NewBytesValueObjectParser[model_core.CreatedObjectTree](),
		),
		semaphore.NewWeighted(1),
	)
}

// newAnalysisEncoders creates the object that analysis functions
// obtain from AnalysisEncoders, which tests can return when the
// analysis function requests it.
func (bct *baseComputerTester) newAnalysisEncoders() *model_analysis.Encoders[model_core.CreatedObjectTree] {
	return util.Must(bct.computer.ComputeAnalysisEncodersObject(
		model_core.NewSimpleMessage[model_core.CreatedObjectTree](
			testBuilderView[model_analysis_pb.AnalysisEncoders_ValueView](&model_analysis_pb.AnalysisEncoders_ValueBuilder{}),
		),
	))
}

// newStarlarkValueEncoders creates the object that analysis functions
// obtain from StarlarkValueEncoders, which tests can return when the
// analysis function requests it.
func (bct *baseComputerTester) newStarlarkValueEncoders() *model_analysis.StarlarkValueEncoders[model_core.CreatedObjectTree] {
	return util.Must(bct.computer.ComputeStarlarkValueEncodersObject(
		model_core.NewSimpleMessage[model_core.CreatedObjectTree](
			testBuilderView[model_analysis_pb.StarlarkValueEncoders_ValueView](
				(&model_analysis_pb.StarlarkValueEncoders_ValueBuilder{}).SetFileAccessParameters((&model_filesystem_pb.FileAccessParametersBuilder{}).Build()),
			),
		),
	))
}

// expectGetDirectoryAccessParametersObject can be called by tests to indicate
// that the analysis function needs read access to directories.
func (bct *baseComputerTester) expectGetDirectoryAccessParametersObject(t *testing.T, e *MockFileRootEnvironmentForTesting) *gomock.Call {
	return e.EXPECT().GetDirectoryAccessParametersObject(
		eqKey(&model_analysis_pb.DirectoryAccessParameters_KeyBuilder{}),
	).Return(&model_analysis.DirectoryReaders[model_core.CreatedObjectTree]{
		DirectoryEntries: model_parser.LookupParsedObjectReader(
			bct.parsedObjectPoolIngester,
			model_parser.NewProtoObjectParser[model_core.CreatedObjectTree, list_pb.ListView[model_filesystem_pb.DirectoryEntryView]](),
		),
	}, true)
}

// newMessage creates a new message as part of tests.
func newMessage[TMessage any](
	builder func(*model_core.ReferencePatcher[model_core.CreatedObjectTree]) TMessage,
) model_core.Message[TMessage, model_core.CreatedObjectTree] {
	// Builders are retained, so that tests can embed them in
	// other messages.
	m := model_core.MustBuildPatchedMessage(builder)
	_, metadata := m.Patcher.SortAndSetReferences()
	return model_core.NewMessage(
		m.Message,
		object.OutgoingReferencesList[model_core.CreatedObjectTree](metadata),
	)
}

func newBuilderView[TView model_format.ViewParser[TView], TBuilder protorecord.PayloadBuilder](
	builder func(*model_core.ReferencePatcher[model_core.CreatedObjectTree]) TBuilder,
) model_core.Message[TView, model_core.CreatedObjectTree] {
	return testMessageBuilderView[TView](newMessage(builder))
}

// newMessage creates a new storage object as part of tests.
func newObject(
	builder func(childPatcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) protorecord.PayloadBuilder,
) model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]] {
	return util.Must(
		model_core.MarshalAndEncodeDeterministic(
			model_core.MustBuildPatchedMessage(builder),
			util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1)),
			model_encoding.NewChainedDeterministicBinaryEncoder(nil),
		),
	)
}

// attachObject can be called within the builder callback provided to
// newMessage() to attach objects to a message.
func attachObject(
	parentPatcher *model_core.ReferencePatcher[model_core.CreatedObjectTree],
	createdObject model_core.Decodable[model_core.CreatedObject[model_core.CreatedObjectTree]],
) *model_core_pb.DecodableReferenceBuilder {
	return (&model_core_pb.DecodableReferenceBuilder{}).
		SetReference(parentPatcher.AddReference(model_core.MetadataEntry[model_core.CreatedObjectTree]{
			LocalReference: createdObject.Value.GetLocalReference(),
			Metadata:       model_core.CreatedObjectTree(createdObject.Value),
		})).
		SetDecodingParameters(createdObject.GetDecodingParameters())
}

// createdObjectReader is used by baseComputerTester to configure
// BaseComputer so that it can read the contents of objects directly out
// of references, as opposed to reading them from storage.
type createdObjectReader struct{}

func (createdObjectReader) ReadObject(ctx context.Context, reference model_core.CreatedObjectTree) (model_core.Message[[]byte, model_core.CreatedObjectTree], error) {
	return model_core.NewMessage(reference.GetPayload(), object.OutgoingReferencesList[model_core.CreatedObjectTree](reference.Metadata)), nil
}

// keyMatcher matches the type and serialized contents of a key builder.
type keyMatcher struct {
	want protorecord.PayloadBuilder
}

func eqKey(want protorecord.PayloadBuilder) gomock.Matcher {
	return keyMatcher{want: want}
}

func (m keyMatcher) Matches(got any) bool {
	gotBuilder, ok := got.(protorecord.PayloadBuilder)
	return ok && reflect.TypeOf(gotBuilder) == reflect.TypeOf(m.want) &&
		bytes.Equal(util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](gotBuilder))), util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](m.want))))
}

func (m keyMatcher) String() string {
	return fmt.Sprintf("%T with serialized contents %x", m.want, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](m.want))))
}

// newTestTargetVariant creates a TargetVariant message that only
// contains aspects. If no aspects are provided, nil is returned, as is
// required for keys of analysis functions.
func newTestTargetVariant(aspects []*model_starlark_pb.AppliedAspectBuilder) *model_starlark_pb.TargetVariantBuilder {
	if len(aspects) == 0 {
		return nil
	}
	variant := &model_starlark_pb.TargetVariantBuilder{}
	variant.SetAspects(protorecord.BuildAll(aspects))
	return variant
}

func testMessageBuilderView[TView model_format.ViewParser[TView], TBuilder protorecord.PayloadBuilder, TReference any](m model_core.Message[TBuilder, TReference]) model_core.Message[TView, TReference] {
	if !m.IsSet() {
		return model_core.Message[TView, TReference]{}
	}
	return model_core.Nested(m, testBuilderView[TView](m.Message))
}

func testBuilderView[TView model_format.ViewParser[TView]](builder protorecord.PayloadBuilder) TView {
	return util.Must(protorecord.Parse[TView](util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](builder))), protorecord.UnknownLinkTableSize))
}

// setTestIntList sets a repeated integer field of a builder to the
// provided values. It can be used in combination with method
// expressions of setters.
func setTestIntList[TBuilder any, T protorecord.Integer](builder TBuilder, values []T, set func(TBuilder, protorecord.Built[protorecord.RepeatedInt[T]]) TBuilder) TBuilder {
	return set(builder, protorecord.BuildRepeatedInt(values...))
}

// setTestStrings sets a repeated string field of a builder to the
// provided values. It can be used in combination with method
// expressions of setters.
func setTestStrings[TBuilder any](builder TBuilder, values []string, set func(TBuilder, protorecord.Built[protorecord.RepeatedString]) TBuilder) TBuilder {
	return set(builder, protorecord.BuildRepeatedString(values...))
}

func setTestMessages[TBuilder, TMessage any, TView protorecord.RepeatedMessageElement[TView]](builder TBuilder, messages []TMessage, set func(TBuilder, protorecord.Built[protorecord.RepeatedMessage[TView]]) TBuilder) TBuilder {
	built := make([]protorecord.Built[TView], 0, len(messages))
	for _, message := range messages {
		// Builders are built before being added.
		if b, ok := any(message).(interface {
			Build() protorecord.Built[TView]
		}); ok {
			built = append(built, b.Build())
		} else {
			built = append(built, any(message).(protorecord.Built[TView]))
		}
	}
	return set(builder, protorecord.BuildRepeatedMessage(built...))
}

type patchedBuilderMatcher struct {
	want model_core.PatchedMessage[protorecord.PayloadBuilder, model_core.CreatedObjectTree]
}

func eqPatchedBuilder[TBuilder protorecord.PayloadBuilder](builder func(*model_core.ReferencePatcher[model_core.CreatedObjectTree]) TBuilder) gomock.Matcher {
	want := model_core.MustBuildPatchedMessage(builder)
	return patchedBuilderMatcher{want: model_core.NewPatchedMessage[protorecord.PayloadBuilder](want.Message, want.Patcher)}
}

func (m patchedBuilderMatcher) Matches(got any) bool {
	value := reflect.ValueOf(got)
	if value.Kind() != reflect.Struct {
		return false
	}
	builder, ok := value.FieldByName("Message").Interface().(protorecord.PayloadBuilder)
	if !ok {
		return false
	}
	patcher, ok := value.FieldByName("Patcher").Interface().(*model_core.ReferencePatcher[model_core.CreatedObjectTree])
	if !ok {
		return false
	}
	wantReferences, _ := m.want.Patcher.SortAndSetReferences()
	gotReferences, _ := patcher.SortAndSetReferences()
	return slices.Equal(wantReferences, gotReferences) &&
		bytes.Equal(util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](m.want.Message))), util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](builder))))
}

func (m patchedBuilderMatcher) String() string {
	return fmt.Sprintf("%T with serialized contents %x", m.want.Message, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](m.want.Message))))
}

func requireEqualPatchedBuilders[TWant, TGot protorecord.PayloadBuilder](
	t *testing.T,
	wantBuilder func(*model_core.ReferencePatcher[model_core.CreatedObjectTree]) TWant,
	got model_core.PatchedMessage[TGot, model_core.CreatedObjectTree],
) {
	t.Helper()
	want := model_core.MustBuildPatchedMessage(wantBuilder)
	wantReferences, _ := want.Patcher.SortAndSetReferences()
	gotReferences, _ := got.Patcher.SortAndSetReferences()
	require.True(t, slices.Equal(wantReferences, gotReferences), "wanted outgoing references %v, got %v", wantReferences, gotReferences)
	requireEqualBuilders(t, want.Message, got.Message)
}

func requireEqualBuilders(t *testing.T, want, got protorecord.PayloadBuilder) {
	t.Helper()
	require.Equal(t, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](want))), util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](got))))
}

func requireEqualBuilderView(t *testing.T, want protorecord.PayloadBuilder, got interface{ Raw() []byte }) {
	t.Helper()
	require.Equal(t, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](want))), got.Raw())
}
