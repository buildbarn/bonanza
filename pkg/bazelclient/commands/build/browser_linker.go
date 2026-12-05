package build

import (
	"encoding/base64"
	"net/url"

	"bonanza.build/pkg/encoding/protorecord"
	browser_pb "bonanza.build/pkg/proto/browser"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"

	"github.com/buildbarn/bb-storage/pkg/util"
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
func newBrowserLinker(baseURL string, linkedEncoders *browser_pb.LinkedEncodersBuilder) *browserLinker {
	if baseURL == "" {
		return nil
	}
	return &browserLinker{
		baseURL:  baseURL,
		fragment: "#encoders=" + base64.RawURLEncoding.EncodeToString(util.Must(protorecord.Marshal(linkedEncoders.Build()))),
	}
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
func noLinks(int) *int {
	panic("message constructed without links contains links")
}

// newLinkedEncoder creates an entry of browser_pb.LinkedEncoders,
// containing the encoders used to create objects stored in a given
// field of a message.
func newLinkedEncoder(messageType, fieldName string, configuration protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView]) protorecord.Built[browser_pb.RecentlyObservedEncoderView] {
	return (&browser_pb.RecentlyObservedEncoderBuilder{}).
		SetConfiguration(protorecord.NewEmbedded(configuration, noLinks)).
		SetLastObservation(
			(&browser_pb.RecentlyObservedEncoder_LastObservationBuilder{}).
				SetMessageType(messageType).
				SetFieldName(fieldName).
				Build(),
		).
		Build()
}
