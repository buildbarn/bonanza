package reflection_test

import (
	"slices"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	testmessages_pb "bonanza.build/pkg/proto/encoding/protorecord/testmessages"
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

	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func newTestRegistry(t *testing.T) *reflection.Registry {
	registry, err := reflection.NewRegistry(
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
		testmessages_pb.TestmessagesFileDescriptor,
		wellknown.WrappersFileDescriptor,
	)
	require.NoError(t, err)
	return registry
}

var kindsFromProtoreflect = map[protoreflect.Kind]reflection.Kind{
	protoreflect.BoolKind:     reflection.BoolKind,
	protoreflect.Int32Kind:    reflection.Int32Kind,
	protoreflect.Sint32Kind:   reflection.Sint32Kind,
	protoreflect.Int64Kind:    reflection.Int64Kind,
	protoreflect.Sint64Kind:   reflection.Sint64Kind,
	protoreflect.Uint32Kind:   reflection.Uint32Kind,
	protoreflect.Uint64Kind:   reflection.Uint64Kind,
	protoreflect.Fixed32Kind:  reflection.Fixed32Kind,
	protoreflect.Sfixed32Kind: reflection.Sfixed32Kind,
	protoreflect.Fixed64Kind:  reflection.Fixed64Kind,
	protoreflect.Sfixed64Kind: reflection.Sfixed64Kind,
	protoreflect.FloatKind:    reflection.FloatKind,
	protoreflect.DoubleKind:   reflection.DoubleKind,
	protoreflect.StringKind:   reflection.StringKind,
	protoreflect.BytesKind:    reflection.BytesKind,
	protoreflect.EnumKind:     reflection.EnumKind,
	protoreflect.MessageKind:  reflection.MessageKind,
}

func requireEqualEnumDescriptors(t *testing.T, expected protoreflect.EnumDescriptor, actual reflection.EnumDescriptor) {
	values := expected.Values()
	actualValues := slices.Collect(actual.Values())
	require.Len(t, actualValues, values.Len(), expected.FullName())
	for i := range values.Len() {
		require.Equal(t, string(values.Get(i).Name()), actualValues[i].Name())
		require.Equal(t, int32(values.Get(i).Number()), actualValues[i].Number())
		require.Equal(t, actual, actualValues[i].Enum())
		byName, ok := actual.ValueByName(string(values.Get(i).Name()))
		require.True(t, ok)
		require.Equal(t, actualValues[i], byName)
	}
}

func requireEqualMessageDescriptors(t *testing.T, expected protoreflect.MessageDescriptor, actual reflection.MessageDescriptor) {
	fullName := expected.FullName()
	require.Equal(t, expected.IsMapEntry(), actual.IsMapEntry(), fullName)
	if expected.IsMapEntry() {
		// Names of map entries are not stored.
		require.Equal(t, "", actual.FullName())
	} else {
		require.Equal(t, string(fullName), actual.FullName())
		require.Equal(t, string(expected.Name()), actual.Name())
	}

	fields := expected.Fields()
	actualFields := slices.Collect(actual.Fields())
	require.Len(t, actualFields, fields.Len(), fullName)
	for i := range fields.Len() {
		expectedField := fields.Get(i)
		actualField := actualFields[i]
		require.Equal(t, expectedField.JSONName(), actualField.JSONName())
		require.Equal(t, protorecord.Number(expectedField.Number()), actualField.Number())
		require.Equal(t, kindsFromProtoreflect[expectedField.Kind()], actualField.Kind(), expectedField.FullName())
		require.Equal(t, expectedField.Cardinality() == protoreflect.Repeated, actualField.IsList(), expectedField.FullName())
		require.Equal(t, expectedField.IsMap(), actualField.IsMap(), expectedField.FullName())
		require.Equal(t, actual, actualField.ContainingMessage())
		byName, ok := actual.FieldByJSONName(expectedField.JSONName())
		require.True(t, ok)
		require.Equal(t, actualField, byName)
		byNumber, ok := actual.FieldByNumber(protorecord.Number(expectedField.Number()))
		require.True(t, ok)
		require.Equal(t, actualField, byNumber)
		if message := expectedField.Message(); message != nil {
			if message.IsMapEntry() {
				requireEqualMessageDescriptors(t, message, actualField.Message())
			} else {
				require.Equal(t, string(message.FullName()), actualField.Message().FullName())
			}
		} else {
			require.False(t, actualField.Message().IsValid())
		}
		if enum := expectedField.Enum(); enum != nil {
			requireEqualEnumDescriptors(t, enum, actualField.Enum())
		} else {
			require.False(t, actualField.Enum().IsValid())
		}
		require.Equal(t, expectedField.Options().(*descriptorpb.FieldOptions).GetDebugRedact(), actualField.DebugRedact())

		// Custom options should be stored in the record layout.
		if expectedAnnotation := proto.GetExtension(expectedField.Options(), testmessages_pb.E_Annotation).(*testmessages_pb.Annotation); expectedAnnotation != nil {
			actualAnnotation, ok := testmessages_pb.AnnotationOption.GetFromField(actualField)
			require.True(t, ok, expectedField.FullName())
			require.Equal(t, protorecordtest.MarshalRegular(t, expectedAnnotation), actualAnnotation.Raw())
		} else {
			_, ok := testmessages_pb.AnnotationOption.GetFromField(actualField)
			require.False(t, ok, expectedField.FullName())
		}
	}
}

func TestDescriptors(t *testing.T) {
	// Descriptors emitted by protoc-gen-go-view should be
	// equivalent to the ones of protobuf-go.
	registry := newTestRegistry(t)
	messagesCount, comparedCount := 0, 0
	for m := range registry.Messages() {
		messagesCount++
		found, ok := registry.FindMessageByName(m.FullName())
		require.True(t, ok)
		require.Equal(t, m, found)

		expected, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(m.FullName()))
		if err != nil {
			// Messages for which no code is generated by
			// protoc-gen-go can't be compared.
			continue
		}
		requireEqualMessageDescriptors(t, expected.Descriptor(), m)
		comparedCount++
	}
	// Messages for which protoc-gen-go generates code include the
	// well-known types and the messages in testmessages.proto.
	require.Greater(t, comparedCount, 10)
	// Messages declared in dependencies of the files provided, such
	// as google.protobuf.Duration, should be added as well.
	require.Greater(t, messagesCount, 500)
	_, ok := registry.FindMessageByName("google.protobuf.Duration")
	require.True(t, ok)
	_, ok = registry.FindMessageByName("bonanza.model.core.NonExistent")
	require.False(t, ok)

	// Descriptors of views can be obtained by name.
	parent, ok := registry.FindMessageByName(protorecord.ToView((model_starlark_pb.List_Element_ParentView{}).Type()).GetName())
	require.True(t, ok)
	require.Equal(t, "Parent", parent.Name())
	require.Same(t, model_starlark_pb.StarlarkFileDescriptor, parent.File())
}

func TestDescriptorsValid(t *testing.T) {
	// The descriptors emitted by protoc-gen-go-view must adhere to
	// the schema declared in descriptor.proto, which is used to read
	// them. This ensures that MarshalFileDescriptor() is consistent
	// with the schema.
	files := map[*reflection.FileDescriptor]struct{}{}
	var addFile func(file *reflection.FileDescriptor)
	addFile = func(file *reflection.FileDescriptor) {
		if _, ok := files[file]; ok {
			return
		}
		files[file] = struct{}{}
		for _, dependency := range file.Dependencies() {
			addFile(dependency)
		}
	}
	for message := range newTestRegistry(t).Messages() {
		addFile(message.File())
	}
	require.Greater(t, len(files), 10)
	for file := range files {
		require.NoError(t, file.Validate())
	}
}

func TestRegistryConflicts(t *testing.T) {
	// Files declaring the same messages should be rejected.
	duplicateData, _, err := codegen.MarshalFileDescriptor(&codegen.FileDescriptorData{
		Messages: []codegen.MessageDescriptorData{{FullName: "bonanza.model.format.Format"}},
	})
	require.NoError(t, err)
	duplicate := reflection.NewFileDescriptor(string(duplicateData))
	_, err = reflection.NewRegistry(model_format_pb.FormatFileDescriptor, duplicate)
	require.ErrorContains(t, err, "bonanza.model.format.Format is declared multiple times")

	// Adding the same file multiple times is permitted.
	_, err = reflection.NewRegistry(model_format_pb.FormatFileDescriptor, model_core_pb.CoreFileDescriptor, model_format_pb.FormatFileDescriptor)
	require.NoError(t, err)
}

func TestZeroDescriptors(t *testing.T) {
	// Zero descriptors should behave like empty ones, so that
	// callers don't need to check whether the type of a field is a
	// message or enum before inspecting it.
	var message reflection.MessageDescriptor
	require.False(t, message.IsValid())
	require.Equal(t, "", message.FullName())
	require.Equal(t, 0, message.NumFields())
	require.False(t, message.IsMapEntry())
	_, ok := message.FieldByJSONName("foo")
	require.False(t, ok)

	var field reflection.FieldDescriptor
	require.False(t, field.IsValid())
	require.Equal(t, "", field.JSONName())
	require.False(t, field.Message().IsValid())
	require.False(t, field.IsMap())

	var enum reflection.EnumDescriptor
	require.Equal(t, 0, enum.NumValues())
	_, ok = enum.ValueByNumber(0)
	require.False(t, ok)
}
