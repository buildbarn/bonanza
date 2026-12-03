package build

import (
	"encoding/base64"
	"net/url"

	"bonanza.build/pkg/encoding/protorecord"
	browser_pb "bonanza.build/pkg/proto/browser"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"

	"google.golang.org/protobuf/proto"
)

// browserLinker creates links to pages of the Bonanza Browser. Each
// link contains the encoders that were used by the build in its
// fragment, so that the browser is able to display the page without
// requiring the user to provide encoder configurations manually.
type browserLinker struct {
	baseURL  string
	fragment string
}

// newBrowserLinker creates a browserLinker that creates links relative
// to a given base URL. If the base URL is empty, nil is returned,
// meaning that no links are created.
func newBrowserLinker(baseURL string, linkedEncoders *browser_pb.LinkedEncoders) (*browserLinker, error) {
	if baseURL == "" {
		return nil, nil
	}
	marshaledLinkedEncoders, err := proto.Marshal(linkedEncoders)
	if err != nil {
		return nil, err
	}
	return &browserLinker{
		baseURL:  baseURL,
		fragment: "#encoders=" + base64.RawURLEncoding.EncodeToString(marshaledLinkedEncoders),
	}, nil
}

// getURL returns the URL of a page of the Bonanza Browser.
func (bl *browserLinker) getURL(pathComponents ...string) (string, bool) {
	if bl == nil {
		return "", false
	}
	pageURL, err := url.JoinPath(bl.baseURL, pathComponents...)
	if err != nil {
		return "", false
	}
	return pageURL + bl.fragment, true
}

// noLinks can be provided to protorecord.NewEmbedded() to embed
// messages that are constructed locally without any links.
func noLinks(uint32) *uint32 {
	panic("message constructed without links contains links")
}

// newLinkedEncoder creates an entry of browser_pb.LinkedEncoders,
// containing the encoders used to create objects stored in a given
// field of a message.
func newLinkedEncoder(messageType, fieldName string, configuration protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView]) *browser_pb.RecentlyObservedEncoder {
	encoders := make([]*model_encoding_pb.BinaryEncoder, 0, configuration.Len())
	for encoder := range configuration.Values() {
		encoders = append(encoders, encoder.ToProto())
	}
	return browser_pb.RecentlyObservedEncoder_builder{
		Configuration: encoders,
		LastObservation: browser_pb.RecentlyObservedEncoder_LastObservation_builder{
			MessageType: messageType,
			FieldName:   fieldName,
		}.Build(),
	}.Build()
}
