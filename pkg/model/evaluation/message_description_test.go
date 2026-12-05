package evaluation_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/codegen"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_core_pb "bonanza.build/pkg/proto/model/core"
	model_evaluation_pb "bonanza.build/pkg/proto/model/evaluation"
	model_evaluation_description_pb "bonanza.build/pkg/proto/model/evaluation/description"
	model_fetch_pb "bonanza.build/pkg/proto/model/fetch"

	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/protobuf/reflect/protoreflect"
)

var analysisRegistry = func() *reflection.Registry {
	registry, err := reflection.NewRegistry(model_analysis_pb.AnalysisFileDescriptor, wellknown.WrappersFileDescriptor)
	if err != nil {
		panic(err)
	}
	return registry
}()

// analysisTestMessage creates a DynamicMessage containing the contents
// of a builder, whose type is declared in the analysis schema.
func analysisTestMessage(t *testing.T, fullName string, builder protorecord.PayloadBuilder) reflection.DynamicMessage {
	t.Helper()
	descriptor, ok := analysisRegistry.FindMessageByName(fullName)
	require.True(t, ok, fullName)
	message, err := reflection.ParseDynamicMessage(descriptor, util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](builder))), protorecord.UnknownLinkTableSize)
	require.NoError(t, err)
	return message
}

// messageIndex returns the index of a message declared in a file, so
// that fields of synthetic descriptors may refer to it.
func messageIndex(t *testing.T, file *reflection.FileDescriptor, fullName string) uint32 {
	t.Helper()
	index := uint32(0)
	for message := range file.Messages() {
		if message.FullName() == fullName {
			return index
		}
		index++
	}
	t.Fatalf("message %s not found", fullName)
	return 0
}

// newSyntheticMessage creates a descriptor of a message that is
// declared in a file of its own, having a given option set.
func newSyntheticMessage(t *testing.T, option reflection.Option[model_evaluation_description_pb.MessageDescriptionView], template string, data codegen.FileDescriptorData, dependencies ...*reflection.FileDescriptor) reflection.MessageDescriptor {
	t.Helper()
	// The last message in the file is the one carrying the option.
	message := &data.Messages[len(data.Messages)-1]
	message.Options = []codegen.OptionData{{
		Name:  option.Name(),
		Value: util.Must(protorecord.Marshal((&model_evaluation_description_pb.MessageDescriptionBuilder{}).SetTemplate(template).Build())),
	}}
	raw, _, err := codegen.MarshalFileDescriptor(&data)
	require.NoError(t, err)
	file := reflection.NewFileDescriptor(string(raw), dependencies...)
	return file.Message(len(data.Messages) - 1)
}

// newKeyMessageDescriptor creates a message descriptor for a key having
// a given key description template. The message contains a string
// field, a repeated string field, an enumeration field, a nested
// message containing a string field, and a bytes field.
func newKeyMessageDescriptor(t *testing.T, template string) reflection.MessageDescriptor {
	return newSyntheticMessage(t, model_evaluation_description_pb.KeyDescriptionOption, template, codegen.FileDescriptorData{
		Messages: []codegen.MessageDescriptorData{
			{
				FullName: "key_description_test.Nested",
				Fields:   []codegen.FieldDescriptorData{{JSONName: "value", Number: 1, Kind: protoreflect.StringKind}},
			},
			{
				FullName: "key_description_test.Key",
				Fields: []codegen.FieldDescriptorData{
					{JSONName: "label", Number: 1, Kind: protoreflect.StringKind},
					{JSONName: "names", Number: 2, Kind: protoreflect.StringKind, IsList: true},
					{JSONName: "color", Number: 3, Kind: protoreflect.EnumKind, TypeIndex: 0},
					{JSONName: "nested", Number: 4, Kind: protoreflect.MessageKind, TypeIndex: 0},
					{JSONName: "data", Number: 5, Kind: protoreflect.BytesKind},
				},
			},
		},
		Enums: []codegen.EnumDescriptorData{{
			Values: []codegen.EnumValueDescriptorData{
				{Name: "RED", Number: 0},
				{Name: "GREEN", Number: 1},
			},
		}},
	})
}

// recordField is a field of a record that is constructed by tests.
type recordField struct {
	number  protorecord.FieldNumber
	payload []byte
	layout  protorecord.FieldLayout
}

// newRecord constructs a record. Fields must be provided in increasing
// field number order.
func newRecord(fields ...recordField) []byte {
	var mask uint64
	sizes := make([]int, 0, len(fields))
	layouts := make([]protorecord.FieldLayout, 0, len(fields))
	for _, field := range fields {
		mask |= protorecord.RecordFieldBit(field.number)
		sizes = append(sizes, len(field.payload))
		layouts = append(layouts, field.layout)
	}
	return protorecord.AppendRecord(nil, mask, sizes, layouts, func(dst []byte, i int) []byte {
		return append(dst, fields[i].payload...)
	})
}

func newStringList(values ...string) []byte {
	sizes := make([]int, 0, len(values))
	for _, value := range values {
		sizes = append(sizes, len(value))
	}
	return protorecord.AppendList(nil, sizes, protorecord.NoLinks, func(dst []byte, i int) []byte {
		return append(dst, values[i]...)
	})
}

func TestDescribeKey(t *testing.T) {
	t.Run("NoDescription", func(t *testing.T) {
		// Messages without a key description cannot be
		// described.
		key := analysisTestMessage(t, messagetype_pb.Name((wellknown.StringValueView{}).Type()), (&wellknown.StringValueBuilder{}).SetValue("hello"))
		_, ok, err := model_evaluation.DescribeKey(key)
		require.NoError(t, err)
		require.False(t, ok)

		ok, err = model_evaluation.ValidateKeyDescription(key.Descriptor())
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("ConfiguredTarget", func(t *testing.T) {
		description, ok, err := model_evaluation.DescribeKey(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.ConfiguredTarget_KeyView{}).Type()),
			(&model_analysis_pb.ConfiguredTarget_KeyBuilder{}).SetLabel("@@foo+//bar:baz")))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []model_evaluation.MessageDescriptionSegment{
			{Text: "Analyzing "},
			{Text: "@@foo+//bar:baz", IsField: true},
		}, description.Segments)
		require.False(t, description.Counter.IsSet())
		require.Equal(t, "Analyzing @@foo+//bar:baz", description.String())
	})

	t.Run("NestedRepeatedField", func(t *testing.T) {
		description, ok, err := model_evaluation.DescribeKey(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.HttpFileContents_KeyView{}).Type()),
			(&model_analysis_pb.HttpFileContents_KeyBuilder{}).SetFetchOptions(
				(&model_analysis_pb.HttpFetchOptionsBuilder{}).SetTarget(
					(&model_fetch_pb.TargetBuilder{}).SetUrls(protorecord.BuildRepeatedString("https://example.com/a", "https://example.org/a")).Build(),
				).Build(),
			)))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "Downloading https://example.com/a, https://example.org/a", description.String())
	})

	t.Run("UnsetNestedMessage", func(t *testing.T) {
		// Placeholders referring to fields of unset messages
		// should yield default values.
		description, ok, err := model_evaluation.DescribeKey(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.TargetActionResult_KeyView{}).Type()), &model_analysis_pb.TargetActionResult_KeyBuilder{}))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "Running an action of ", description.String())
	})

	t.Run("MultipleFields", func(t *testing.T) {
		description, ok, err := model_evaluation.DescribeKey(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.FileProperties_KeyView{}).Type()),
			(&model_analysis_pb.FileProperties_KeyBuilder{}).SetCanonicalRepo("foo+").SetPath("bar/BUILD.bazel")))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "Obtaining properties of bar/BUILD.bazel in @@foo+", description.String())
	})

	t.Run("AllFieldKinds", func(t *testing.T) {
		messageDescriptor := newKeyMessageDescriptor(t, "{{{label}}} [{names}] {color} {nested.value}")
		key, err := reflection.ParseDynamicMessage(messageDescriptor, newRecord(
			recordField{number: 1, payload: []byte("a")},
			recordField{number: 2, payload: newStringList("b", "c"), layout: protorecord.FieldLayoutListOfFlaggedElements},
			recordField{number: 3, payload: protorecord.AppendInt(nil, 1)},
			recordField{number: 4, payload: newRecord(recordField{number: 1, payload: []byte("d")})},
		), protorecord.UnknownLinkTableSize)
		require.NoError(t, err)

		description, ok, err := model_evaluation.DescribeKey(key)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, []model_evaluation.MessageDescriptionSegment{
			{Text: "{"},
			{Text: "a", IsField: true},
			{Text: "} ["},
			{Text: "b, c", IsField: true},
			{Text: "] "},
			{Text: "GREEN", IsField: true},
			{Text: " "},
			{Text: "d", IsField: true},
		}, description.Segments)
	})

	t.Run("InvalidTemplates", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			template string
			err      string
		}{
			{"UnknownField", "{nonexistent}", "does not exist"},
			{"UnknownNestedField", "{nested.nonexistent}", "does not exist"},
			{"MessageField", "{nested}", "not of a scalar type"},
			{"BytesField", "{data}", "not of a scalar type"},
			{"FieldOfScalar", "{label.length}", "not a singular message"},
			{"Unterminated", "Hello {label", "unterminated placeholder"},
			{"UnmatchedClosingBrace", "Hello }", "unmatched"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				messageDescriptor := newKeyMessageDescriptor(t, tc.template)
				ok, err := model_evaluation.ValidateKeyDescription(messageDescriptor)
				require.False(t, ok)
				require.ErrorContains(t, err, tc.err)

				key, err := reflection.ParseDynamicMessage(messageDescriptor, nil, protorecord.UnknownLinkTableSize)
				require.NoError(t, err)
				_, ok, err = model_evaluation.DescribeKey(key)
				require.False(t, ok)
				require.ErrorContains(t, err, tc.err)
			})
		}
	})
}

// newProgressMessageDescriptor creates a message descriptor for a
// progress message having the given fields and progress description
// template. Fields may refer to messages declared in
// bonanza.model.evaluation (type file 1) and bonanza.model.core (type
// file 2).
func newProgressMessageDescriptor(t *testing.T, template string, fields []codegen.FieldDescriptorData) reflection.MessageDescriptor {
	return newSyntheticMessage(t, model_evaluation_description_pb.ProgressDescriptionOption, template, codegen.FileDescriptorData{
		Messages: []codegen.MessageDescriptorData{{
			FullName: "progress_description_test.Progress",
			Fields:   fields,
		}},
	}, model_evaluation_pb.EvaluationFileDescriptor, model_core_pb.CoreFileDescriptor)
}

func progressCounterField(t *testing.T, name string, number protorecord.FieldNumber, repeated bool) codegen.FieldDescriptorData {
	return codegen.FieldDescriptorData{
		JSONName:  name,
		Number:    number,
		Kind:      protoreflect.MessageKind,
		IsList:    repeated,
		TypeFile:  1,
		TypeIndex: messageIndex(t, model_evaluation_pb.EvaluationFileDescriptor, messagetype_pb.Name((model_evaluation_pb.ProgressCounterView{}).Type())),
	}
}

func TestDescribeProgress(t *testing.T) {
	t.Run("NoDescription", func(t *testing.T) {
		// Key descriptions should not be used to describe
		// progress messages, and vice versa.
		_, ok, err := model_evaluation.DescribeProgress(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.ConfiguredTarget_KeyView{}).Type()), &model_analysis_pb.ConfiguredTarget_KeyBuilder{}))
		require.NoError(t, err)
		require.False(t, ok)

		_, ok, err = model_evaluation.DescribeKey(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.RawActionResult_ProgressView{}).Type()), &model_analysis_pb.RawActionResult_ProgressBuilder{}))
		require.NoError(t, err)
		require.False(t, ok)
	})

	t.Run("Enum", func(t *testing.T) {
		description, ok, err := model_evaluation.DescribeProgress(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.RawActionResult_ProgressView{}).Type()),
			(&model_analysis_pb.RawActionResult_ProgressBuilder{}).SetStage(model_analysis_pb.RawActionResult_Progress_EXECUTING)))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "EXECUTING", description.String())
		require.False(t, description.Counter.IsSet())
	})

	t.Run("CounterBytes", func(t *testing.T) {
		for _, tc := range []struct {
			current, total uint64
			text           string
		}{
			{0, 0, "0 B"},
			{1023, 0, "1023 B"},
			{1024, 4096, "1.0 KiB of 4.0 KiB"},
			{12897485, 42047652, "12.3 MiB of 40.1 MiB"},
			{3 << 40, 0, "3.0 TiB"},
		} {
			counter := (&model_evaluation_pb.ProgressCounterBuilder{}).
				SetCurrent(tc.current).
				SetTotal(tc.total).
				SetUnit(model_evaluation_pb.ProgressCounter_BYTES)
			description, ok, err := model_evaluation.DescribeProgress(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.HttpFileContents_ProgressView{}).Type()),
				(&model_analysis_pb.HttpFileContents_ProgressBuilder{}).SetDownloaded(counter.Build())))
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, []model_evaluation.MessageDescriptionSegment{
				{Text: tc.text, IsField: true},
			}, description.Segments)
			protorecordtest.RequireEqual(t, counter, description.Counter)
		}
	})

	t.Run("UnsetCounter", func(t *testing.T) {
		description, ok, err := model_evaluation.DescribeProgress(analysisTestMessage(t, messagetype_pb.Name((model_analysis_pb.HttpFileContents_ProgressView{}).Type()), &model_analysis_pb.HttpFileContents_ProgressBuilder{}))
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "0", description.String())
		require.False(t, description.Counter.IsSet())
	})

	t.Run("CounterItemsInSyntheticMessage", func(t *testing.T) {
		messageDescriptor := newProgressMessageDescriptor(t, "Extracted {extracted} files", []codegen.FieldDescriptorData{
			progressCounterField(t, "extracted", 1, false),
		})
		counter := (&model_evaluation_pb.ProgressCounterBuilder{}).SetCurrent(3).SetTotal(10)
		progress, err := reflection.ParseDynamicMessage(messageDescriptor, newRecord(
			recordField{number: 1, payload: util.Must(protorecord.Marshal(counter.Build()))},
		), protorecord.UnknownLinkTableSize)
		require.NoError(t, err)

		description, ok, err := model_evaluation.DescribeProgress(progress)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, "Extracted 3 of 10 files", description.String())
		protorecordtest.RequireEqual(t, counter, description.Counter)
	})

	t.Run("InvalidProgressMessages", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			fields []codegen.FieldDescriptorData
			err    string
		}{
			{
				"MultipleCounters",
				[]codegen.FieldDescriptorData{
					progressCounterField(t, "a", 1, false),
					progressCounterField(t, "b", 2, false),
				},
				"are both of type",
			},
			{
				"RepeatedCounter",
				[]codegen.FieldDescriptorData{
					progressCounterField(t, "a", 1, true),
				},
				"is a repeated field",
			},
			{
				"Reference",
				[]codegen.FieldDescriptorData{{
					JSONName:  "a",
					Number:    1,
					Kind:      protoreflect.MessageKind,
					TypeFile:  2,
					TypeIndex: messageIndex(t, model_core_pb.CoreFileDescriptor, messagetype_pb.Name((model_core_pb.DecodableReferenceView{}).Type())),
				}},
				"which refers to objects",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				messageDescriptor := newProgressMessageDescriptor(t, "Hello", tc.fields)
				ok, err := model_evaluation.ValidateProgressDescription(messageDescriptor)
				require.False(t, ok)
				require.ErrorContains(t, err, tc.err)
			})
		}
	})
}
