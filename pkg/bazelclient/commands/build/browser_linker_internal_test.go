package build

import (
	"encoding/base64"
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	browser_pb "bonanza.build/pkg/proto/browser"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/stretchr/testify/require"
)

func TestBrowserLinker(t *testing.T) {
	t.Run("NoBaseURL", func(t *testing.T) {
		// If no URL of the Bonanza Browser is provided, no
		// links should be created.
		browser := newBrowserLinker("", &browser_pb.LinkedEncodersBuilder{})
		_, ok := browser.getURL("object", "foo")
		require.False(t, ok)
	})

	t.Run("Success", func(t *testing.T) {
		browser := newBrowserLinker(
			"https://browser.example.com/",
			(&browser_pb.LinkedEncodersBuilder{}).
				SetEncoders(protorecord.BuildRepeatedMessage(
					newLinkedEncoder("DirectoryAccessParameters", "encoders", protorecord.ToView((&list_pb.ListBuilder[model_encoding_pb.BinaryEncoderView]{}).SetElements(protorecord.BuildRepeatedMessage(
						(&model_encoding_pb.BinaryEncoderBuilder{}).
							SetEncrypting(
								(&model_encoding_pb.EncryptingBinaryEncoderBuilder{}).
									SetEncryptionKey([]byte("0123456789abcdef")).
									Build(),
							).
							Build(),
					)).Build()).GetElements()),
				)),
		)

		// Encoders should be stored in the fragment, so that
		// they are not sent to the server.
		pageURL, ok := browser.getURL("evaluation", "my instance", "SHA256_V1")
		require.True(t, ok)
		page, fragment, ok := strings.Cut(pageURL, "#encoders=")
		require.True(t, ok)
		require.Equal(t, "https://browser.example.com/evaluation/my%20instance/SHA256_V1", page)

		marshaled, err := base64.RawURLEncoding.DecodeString(fragment)
		require.NoError(t, err)
		linkedEncoders, err := protorecord.Parse[browser_pb.LinkedEncodersView](marshaled, 0)
		require.NoError(t, err)
		testutil.RequireEqualProto(t, browser_pb.LinkedEncoders_builder{
			Encoders: []*browser_pb.RecentlyObservedEncoder{
				browser_pb.RecentlyObservedEncoder_builder{
					Configuration: []*model_encoding_pb.BinaryEncoder{
						model_encoding_pb.BinaryEncoder_builder{
							Encrypting: model_encoding_pb.EncryptingBinaryEncoder_builder{
								EncryptionKey: []byte("0123456789abcdef"),
							}.Build(),
						}.Build(),
					},
					LastObservation: browser_pb.RecentlyObservedEncoder_LastObservation_builder{
						MessageType: "DirectoryAccessParameters",
						FieldName:   "encoders",
					}.Build(),
				}.Build(),
			},
		}.Build(), linkedEncoders.ToProto())
	})
}
