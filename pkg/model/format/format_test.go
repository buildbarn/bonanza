package format_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_format "bonanza.build/pkg/model/format"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	messagetype_pb "bonanza.build/pkg/proto/encoding/protorecord/messagetype"
	"bonanza.build/pkg/proto/encoding/protorecord/testmessages"
	"bonanza.build/pkg/proto/encoding/protorecord/testtemplates"
	model_format_pb "bonanza.build/pkg/proto/model/format"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestProto(t *testing.T) {
	f := model_format.NewProto[wellknown.StringValueView]()

	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.NewProtoFormat(wellknown.StringValueView{}.Type()), f.Format())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		data := util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](model_format.Builder[*wellknown.StringValueBuilder]{}.NewMarshaler((&wellknown.StringValueBuilder{}).SetValue("a")))))
		// Field 1 is stored in bit 2 of the presence mask.
		require.Equal(t, []byte{0x04, 0x61}, data)

		view, err := f.Unmarshal(data, 0)
		require.NoError(t, err)
		require.Equal(t, "a", view.GetValue())
	})

	t.Run("InvalidData", func(t *testing.T) {
		_, err := f.Unmarshal([]byte{0x04, 0xff}, 0)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

func TestDynamic(t *testing.T) {
	registry, err := reflection.NewRegistry(wellknown.WrappersFileDescriptor)
	require.NoError(t, err)
	f, err := model_format.NewDynamicFromName(registry, "google.protobuf.StringValue")
	require.NoError(t, err)

	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.NewProtoFormat(wellknown.StringValueView{}.Type()), f.Format())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		original := util.Must(protorecord.Marshal((&wellknown.StringValueBuilder{}).SetValue("a").Build()))
		m, err := f.Unmarshal(original, 0)
		require.NoError(t, err)
		field, ok := m.Descriptor().FieldByJSONName("value")
		require.True(t, ok)
		require.Equal(t, "a", m.Get(field).String())

		data := util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](f.NewMarshaler(m))))
		require.Equal(t, original, data)
	})

	t.Run("UnknownType", func(t *testing.T) {
		_, err := model_format.NewDynamicFromName(registry, "google.protobuf.NonExistent")
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Unknown message type \"google.protobuf.NonExistent\""), err)
	})

	t.Run("InvalidMessage", func(t *testing.T) {
		_, err := f.Unmarshal([]byte{0xff}, 0)
		require.Error(t, err)
	})
}

func TestProtoList(t *testing.T) {
	// Lists of messages are stored as instances of
	// bonanza.encoding.protorecord.list.List<T>.
	f := model_format.NewProto[list_pb.ListView[wellknown.StringValueView]]()

	buildList := func(values ...string) []byte {
		elements := make([]protorecord.Built[wellknown.StringValueView], 0, len(values))
		for _, value := range values {
			elements = append(elements, (&wellknown.StringValueBuilder{}).SetValue(value).Build())
		}
		return util.Must(protorecord.Marshal((&list_pb.ListBuilder[wellknown.StringValueView]{}).
			SetElements(protorecord.BuildRepeatedMessage(elements...)).
			Build()))
	}

	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.NewProtoFormat(list_pb.ListView[wellknown.StringValueView]{}.Type()), f.Format())
	})

	t.Run("Empty", func(t *testing.T) {
		data := buildList()
		require.Empty(t, data)

		list, err := f.Unmarshal(data, 0)
		require.NoError(t, err)
		require.True(t, list.GetElements().IsEmpty())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		list, err := f.Unmarshal(buildList("a", "bc", ""), 0)
		require.NoError(t, err)
		views := list.GetElements()
		require.Equal(t, 3, views.Len())
		require.Equal(t, "a", views.At(0).GetValue())
		require.Equal(t, "bc", views.At(1).GetValue())
		require.Equal(t, "", views.At(2).GetValue())
	})

	t.Run("InvalidMessage", func(t *testing.T) {
		_, err := f.Unmarshal([]byte{0xff}, 0)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

func TestRaw(t *testing.T) {
	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.RawFormat, model_format.Raw{}.Format())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		data := util.Must(protorecord.Marshal(protorecord.BuildPayload[protorecord.Message](model_format.Raw{}.NewMarshaler([]byte("Hello")))))
		require.Equal(t, []byte("Hello"), data)

		value, err := model_format.Raw{}.Unmarshal(data, 0)
		require.NoError(t, err)
		require.Equal(t, []byte("Hello"), value)
	})
}

func TestType(t *testing.T) {
	for _, tc := range []struct {
		name    string
		t       model_format.Format
		builder *model_format_pb.FormatBuilder
	}{
		{"Raw", model_format.Raw{}.Format(), (&model_format_pb.FormatBuilder{}).SetRaw((&wellknown.EmptyBuilder{}).Build())},
		{"Proto", model_format.NewProto[wellknown.StringValueView]().Format(), (&model_format_pb.FormatBuilder{}).SetProto(model_format.NewType("google.protobuf", "StringValue"))},
		{
			"ProtoInstanceList",
			model_format.NewProto[list_pb.ListView[wellknown.StringValueView]]().Format(),
			(&model_format_pb.FormatBuilder{}).SetProto(
				messagetype_pb.NewType(
					"bonanza.encoding.protorecord.list",
					messagetype_pb.NewMessage("List", model_format.NewType("google.protobuf", "StringValue")),
				),
			),
		},
		{
			"ProtoInstance",
			model_format.NewProto[testtemplates.PairView[wellknown.StringValueView, wellknown.EmptyView]]().Format(),
			(&model_format_pb.FormatBuilder{}).SetProto(
				messagetype_pb.NewType(
					"bonanza.encoding.protorecord.testtemplates",
					messagetype_pb.NewMessage(
						"Pair",
						model_format.NewType("google.protobuf", "StringValue"),
						model_format.NewType("google.protobuf", "Empty"),
					),
				),
			),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NotEqual(t, model_format.Format{}, tc.t)
			segment, ok := model_format.ToPathSegment(tc.t)
			require.True(t, ok)
			require.Equal(t, tc.t, util.Must(model_format.NewFormatFromPathSegment(segment)))

			// Conversions to and from messages should
			// preserve the type.
			protorecordtest.RequireEqual(t, tc.builder, tc.t.Built())
			require.Equal(t, tc.t, model_format.NewFormatFromView(util.Must(protorecord.Parse[model_format_pb.FormatView](util.Must(protorecord.Marshal(tc.t.Built())), protorecord.UnknownLinkTableSize))))
		})
	}

	t.Run("Unknown", func(t *testing.T) {
		unknown := model_format.NewFormatFromView(model_format_pb.FormatView{})
		require.Equal(t, model_format.Format{}, unknown)
		_, ok := model_format.ToPathSegment(unknown)
		require.False(t, ok)
	})

	t.Run("DynamicInstance", func(t *testing.T) {
		// Formats of instances of templates obtained through
		// reflection should be identical to the ones obtained
		// through generated views.
		registry := util.Must(reflection.NewRegistry(testtemplates.TesttemplatesFileDescriptor))
		typeName := model_format.TypeName(testtemplates.ScalarsTree_ParentView{}.Type())
		dynamic := util.Must(model_format.NewDynamicFromName(registry, typeName))
		require.Equal(t, model_format.NewProto[testtemplates.ScalarsTree_ParentView]().Format(), dynamic.Format())
	})

	t.Run("TypeName", func(t *testing.T) {
		require.Equal(t, "google.protobuf.StringValue", model_format.TypeName(wellknown.StringValueView{}.Type()))
		require.Equal(
			t,
			"bonanza.encoding.protorecord.testtemplates.Pair<google.protobuf.StringValue,google.protobuf.Empty>",
			model_format.TypeName(testtemplates.PairView[wellknown.StringValueView, wellknown.EmptyView]{}.Type()),
		)
	})

	t.Run("UnknownFields", func(t *testing.T) {
		// Formats containing fields that are unknown to the
		// schema cannot be compared reliably, and are therefore
		// rejected. Field 4 of Scalars is unknown to Type.
		unknownType := util.Must(protorecord.Parse[messagetype_pb.TypeView](
			util.Must(protorecord.Marshal((&testmessages.ScalarsBuilder{}).SetInt64(5).Build())),
			0,
		))
		formatWithUnknownFields := util.Must(protorecord.Parse[model_format_pb.FormatView](
			util.Must(protorecord.Marshal((&model_format_pb.FormatBuilder{}).SetProto(protorecordtest.EmbedWithSameLinks(unknownType)).Build())),
			0,
		))
		require.Equal(t, model_format.Format{}, model_format.NewFormatFromView(formatWithUnknownFields))
	})

	t.Run("InvalidPathSegment", func(t *testing.T) {
		_, err := model_format.NewFormatFromPathSegment("!")
		require.ErrorContains(t, err, "failed to decode format")

		_, err = model_format.NewFormatFromPathSegment("")
		require.EqualError(t, err, "unknown format")
	})
}

func TestEraseUnmarshaler(t *testing.T) {
	u := model_format.EraseUnmarshaler(model_format.NewProto[wellknown.StringValueView]())

	t.Run("Success", func(t *testing.T) {
		value, err := u.Unmarshal([]byte{0x04, 0x61}, 0)
		require.NoError(t, err)
		require.Equal(t, "a", value.(wellknown.StringValueView).GetValue())
	})

	t.Run("Failure", func(t *testing.T) {
		// Errors should not yield a typed nil pointer wrapped in
		// a non-nil interface value.
		value, err := u.Unmarshal([]byte{0x04, 0xff}, 0)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
		require.Nil(t, value)
	})

	t.Run("Comparable", func(t *testing.T) {
		// Erased unmarshalers should remain usable as keys.
		require.True(t, u == model_format.EraseUnmarshaler(model_format.NewProto[wellknown.StringValueView]()))
	})
}
