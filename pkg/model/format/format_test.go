package format_test

import (
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/protorecordtest"
	"bonanza.build/pkg/encoding/protorecord/reflection"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_format "bonanza.build/pkg/model/format"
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
		data, err := model_format.Builder[*wellknown.StringValueBuilder]{}.NewMarshaler((&wellknown.StringValueBuilder{}).SetValue("a")).MarshalBinary()
		require.NoError(t, err)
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
		original := protorecord.Marshal((&wellknown.StringValueBuilder{}).SetValue("a"))
		m, err := f.Unmarshal(original, 0)
		require.NoError(t, err)
		field, ok := m.Descriptor().FieldByJSONName("value")
		require.True(t, ok)
		require.Equal(t, "a", m.Get(field).String())

		data, err := f.NewMarshaler(m).MarshalBinary()
		require.NoError(t, err)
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
	f := model_format.NewProtoList[wellknown.StringValueView]()
	m := model_format.MessageListMarshaler[protorecord.MessageBuilder]{}

	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.NewProtoListFormat(wellknown.StringValueView{}.Type()), f.Format())
	})

	t.Run("Empty", func(t *testing.T) {
		data, err := m.NewMarshaler(nil).MarshalBinary()
		require.NoError(t, err)
		require.Empty(t, data)

		elements, err := f.Unmarshal(nil, 0)
		require.NoError(t, err)
		require.True(t, elements.IsEmpty())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		// Lists are stored in the list layout: k = n - 1, the
		// offsets at which the second and third element start,
		// followed by the payloads.
		data, err := m.NewMarshaler([]protorecord.MessageBuilder{
			(&wellknown.StringValueBuilder{}).SetValue("a"),
			(&wellknown.StringValueBuilder{}).SetValue("bc"),
			&wellknown.StringValueBuilder{},
		}).MarshalBinary()
		require.NoError(t, err)
		require.Equal(t, []byte{
			0x04, 0x04, 0x0a,
			0x04, 0x61,
			0x04, 0x62, 0x63,
		}, data)

		views, err := f.Unmarshal(data, 0)
		require.NoError(t, err)
		require.Equal(t, 3, views.Len())
		require.Equal(t, "a", views.At(0).GetValue())
		require.Equal(t, "bc", views.At(1).GetValue())
		require.Equal(t, "", views.At(2).GetValue())
	})

	t.Run("SingleAllocation", func(t *testing.T) {
		// Marshaling should allocate a single buffer of the
		// right size, as opposed to growing it for every
		// message. Make the list large enough that the integers
		// in its header span multiple bytes.
		elements := make([]*wellknown.StringValueBuilder, 0, 100)
		for i := range 100 {
			elements = append(elements, (&wellknown.StringValueBuilder{}).SetValue(strings.Repeat("x", 2*i)))
		}
		marshaler := model_format.MessageListMarshaler[*wellknown.StringValueBuilder]{}.NewMarshaler(elements)
		data, err := marshaler.MarshalBinary()
		require.NoError(t, err)
		require.Equal(t, len(data), cap(data))

		views, err := f.Unmarshal(data, 0)
		require.NoError(t, err)
		require.Equal(t, 100, views.Len())
		for i, view := range views.All() {
			require.Equal(t, elements[i].GetValue(), view.GetValue())
		}
	})

	t.Run("TooManySizes", func(t *testing.T) {
		// The header announces more sizes than fit in the list.
		_, err := f.Unmarshal([]byte{0x06, 0x00, 0x00}, 0)
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "list header contains 3 sizes, which exceeds the size of the list"), err)
	})

	t.Run("ElementOutOfBounds", func(t *testing.T) {
		_, err := f.Unmarshal([]byte{
			0x02, 0x0a,
			0x04, 0x61, 0x61,
		}, 0)
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "element 1 starts at offset 5, which exceeds the size of the payloads of 3 bytes"), err)
	})

	t.Run("InvalidElement", func(t *testing.T) {
		_, err := f.Unmarshal([]byte{0x00, 0x04, 0xff}, 0)
		require.Equal(t, codes.InvalidArgument, status.Code(err))
	})
}

func TestRaw(t *testing.T) {
	t.Run("ToProto", func(t *testing.T) {
		require.Equal(t, model_format.RawFormat, model_format.Raw{}.Format())
	})

	t.Run("RoundTrip", func(t *testing.T) {
		data, err := model_format.Raw{}.NewMarshaler([]byte("Hello")).MarshalBinary()
		require.NoError(t, err)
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
		{"ProtoList", model_format.NewProtoList[wellknown.StringValueView]().Format(), (&model_format_pb.FormatBuilder{}).SetProtoList(model_format.NewType("google.protobuf", "StringValue"))},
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
			require.Equal(t, tc.t, model_format.NewFormatFromView(util.Must(protorecord.Parse[model_format_pb.FormatView](protorecord.Marshal(tc.t.Built()), protorecord.UnknownLinkTableSize))))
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
			protorecord.Marshal((&testmessages.ScalarsBuilder{}).SetInt64(5).Build()),
			0,
		))
		formatWithUnknownFields := util.Must(protorecord.Parse[model_format_pb.FormatView](
			protorecord.Marshal((&model_format_pb.FormatBuilder{}).SetProto(protorecord.EmbedVerbatim(unknownType)).Build()),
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

func BenchmarkMessageListMarshalBinary(b *testing.B) {
	elements := make([]*wellknown.StringValueBuilder, 0, 1000)
	for i := range 1000 {
		elements = append(elements, (&wellknown.StringValueBuilder{}).SetValue(strings.Repeat("x", i%200)))
	}
	marshaler := model_format.MessageListMarshaler[*wellknown.StringValueBuilder]{}.NewMarshaler(elements)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := marshaler.MarshalBinary(); err != nil {
			b.Fatal(err)
		}
	}
}
