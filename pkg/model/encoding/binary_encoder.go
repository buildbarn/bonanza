package encoding

import (
	"crypto/sha256"
	"unique"

	"bonanza.build/pkg/encoding/protorecord"
	list_pb "bonanza.build/pkg/proto/encoding/protorecord/list"
	model_encoding_pb "bonanza.build/pkg/proto/model/encoding"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// BinaryDecoder can be used to decode binary data by undoing previously
// applied encoding steps. Examples of encoding steps include
// compression and encryption.
//
// For every BinaryDecoder, it is possible to get a list of unique keys
// that describe the decoding steps that are performed. This is used by
// model_parser.ParsedObjectPool, as it needs to uniquely identify
// model_parser.ObjectParsers, so that parsed objects are cached
// correctly.
type BinaryDecoder interface {
	DecodeBinary(in, parameters []byte) ([]byte, error)
	AppendUniqueDecodingKeys(keys []unique.Handle[any]) []unique.Handle[any]
	GetDecodingParametersSizeBytes() int

	// IsAutoDetecting returns true if DecodeBinary() reliably
	// fails when provided data that was not encoded using the same
	// configuration (e.g., because the data is authenticated). If
	// so, it is safe to attempt to decode data using multiple
	// decoders, and use the first one that succeeds.
	IsAutoDetecting() bool
}

// BinaryEncoderFactory creates binary encoders according to
// configurations provided in the form of Protobuf messages.
//
// Configurations are often provided by clients, as part of the actions
// they submit. Servers that are expected to only store encrypted data
// can use BinaryEncoderFactory to reject configurations that don't
// perform encryption. The zero value of BinaryEncoderFactory does
// exactly that. Use NewBinaryEncoderFactory() to create an instance
// that also permits unencrypted configurations.
type BinaryEncoderFactory struct {
	permitUnencryptedBinaryEncoders bool
}

// NewBinaryEncoderFactory creates a BinaryEncoderFactory. If
// permitUnencryptedBinaryEncoders is false, only configurations that
// contain at least one encrypting step are accepted.
func NewBinaryEncoderFactory(permitUnencryptedBinaryEncoders bool) BinaryEncoderFactory {
	return BinaryEncoderFactory{
		permitUnencryptedBinaryEncoders: permitUnencryptedBinaryEncoders,
	}
}

// newBinaryEncoderViews converts a list of binary encoder
// configurations that are stored as regular messages (e.g., because
// they are part of a configuration file) to views.
func newBinaryEncoderViews(configurations []*model_encoding_pb.BinaryEncoder) (protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView], error) {
	elements := make([]protorecord.Built[model_encoding_pb.BinaryEncoderView], 0, len(configurations))
	for _, configuration := range configurations {
		elements = append(elements, model_encoding_pb.NewBinaryEncoderBuilderFromProto(configuration).Build())
	}
	views := protorecord.ToView((&list_pb.ListBuilder[model_encoding_pb.BinaryEncoderView]{}).SetElements(protorecord.BuildRepeatedMessage(elements...)).Build()).GetElements()
	for i, view := range views.All() {
		// Configurations don't have any outgoing references.
		if _, err := protorecord.Parse[model_encoding_pb.BinaryEncoderView](view.Raw(), 0); err != nil {
			return protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView]{}, util.StatusWrapfWithCode(err, codes.InvalidArgument, "Invalid binary encoder at index %d", i)
		}
	}
	return views, nil
}

func newBinaryEncoder[T any](
	f BinaryEncoderFactory,
	configurations protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView],
	maximumDecodedSizeBytes uint32,
	encodingMode model_encoding_pb.EncodingMode,
	newZstdCompressingBinaryEncoder func(maximumDecodedSizeBytes uint32) T,
	newEncryptingBinaryEncoder func(key, additionalData []byte) (T, error),
	newChainedBinaryEncoder func([]T) T,
) (T, error) {
	encoders := make([]T, 0, configurations.Len())
	isEncrypting := false
	for i, configuration := range configurations.All() {
		// Configurations are embedded into other messages (e.g.,
		// when computing additional data for encryption). As
		// they don't have any outgoing references, links cannot
		// be carried over.
		if configuration.ContainsLinks() {
			var badBinaryEncoder T
			return badBinaryEncoder, status.Errorf(codes.InvalidArgument, "Binary encoder at index %d contains links", i)
		}
		switch configuration.WhichEncoder() {
		case model_encoding_pb.BinaryEncoder_ZstdCompressing_case:
			encoders = append(
				encoders,
				newZstdCompressingBinaryEncoder(maximumDecodedSizeBytes),
			)
		case model_encoding_pb.BinaryEncoder_Encrypting_case:
			// Compute a hash of the configuration of the
			// encoders that are used in addition to
			// encryption. This has the advantage that
			// objects only pass verification if the full
			// configuration matches. This allows
			// bonanza_browser to automatically display
			// objects using the correct encoder.
			additionalEncoders := make([]protorecord.Built[model_encoding_pb.BinaryEncoderView], 0, i)
			for j := range i {
				additionalEncoders = append(additionalEncoders, protorecord.NewEmbedded(configurations.At(j), func(int) *int { panic("binary encoder configurations cannot contain links") }))
			}
			additionalData := sha256.Sum256(util.Must(protorecord.Marshal((&model_encoding_pb.EncryptingBinaryEncoderAdditionalDataInputBuilder{}).
				SetEncodingMode(encodingMode).
				SetAdditionalEncoders(protorecord.BuildRepeatedMessage(additionalEncoders...)).Build())))

			encoder, err := newEncryptingBinaryEncoder(configuration.GetEncrypting().GetEncryptionKey(), additionalData[:])
			if err != nil {
				var badBinaryEncoder T
				return badBinaryEncoder, err
			}
			encoders = append(encoders, encoder)
			isEncrypting = true
		default:
			var badBinaryEncoder T
			return badBinaryEncoder, status.Error(codes.InvalidArgument, "Unknown binary encoder type")
		}
	}
	// Any steps applied after encryption only process ciphertext.
	// This means it is sufficient for any of the steps to perform
	// encryption.
	if !isEncrypting && !f.permitUnencryptedBinaryEncoders {
		var badBinaryEncoder T
		return badBinaryEncoder, status.Error(codes.InvalidArgument, "Binary encoders do not perform encryption, which is required by this server")
	}
	return newChainedBinaryEncoder(encoders), nil
}

// BinaryEncoder contains the operations that are provided by both
// DeterministicBinaryEncoder and KeyedBinaryEncoder.
type BinaryEncoder interface {
	BinaryDecoder

	// GetEncodingCapacityBytes returns the capacity that a buffer
	// provided to EncodeBinary() needs to have after the offset to
	// encode data of a given size without allocating another
	// buffer.
	GetEncodingCapacityBytes(sizeBytes int) int
}

// DeterministicBinaryEncoder can be used to encode binary data.
// Examples of encoding steps include compression and encryption. These
// encoding steps must be reversible. Furthermore, they must be
// deterministic, meaning that they only depend on input data.
//
// Many applications give a special meaning to empty data (e.g., the
// default value of bytes fields in a Protobuf message being). Because
// of that, implementations of DeterministicBinaryEncoder should ensure
// that empty data should remain empty when encoded.
type DeterministicBinaryEncoder interface {
	BinaryEncoder

	// EncodeBinary encodes the data stored in buf[offset:],
	// returning the encoded data and the parameters needed to
	// decode it. The first offset bytes of buf are preserved, and
	// are also present at the start of the returned buffer. This
	// permits callers to reserve space in front of the encoded
	// data.
	//
	// Ownership of buf is transferred to the encoder. It may modify
	// buf, and use its spare capacity to encode data in place.
	EncodeBinary(buf []byte, offset int) ([]byte, []byte, error)
}

// NewDeterministicBinaryEncoderFromProto creates a
// DeterministicBinaryEncoder that behaves according to the
// specification provided in the form of a Protobuf message.
func (f BinaryEncoderFactory) NewDeterministicBinaryEncoderFromProto(configurations []*model_encoding_pb.BinaryEncoder, maximumDecodedSizeBytes uint32) (DeterministicBinaryEncoder, error) {
	views, err := newBinaryEncoderViews(configurations)
	if err != nil {
		return nil, err
	}
	return f.NewDeterministicBinaryEncoder(views, maximumDecodedSizeBytes)
}

// NewDeterministicBinaryEncoder creates a DeterministicBinaryEncoder
// that behaves according to the specification provided in the form of
// a list of BinaryEncoder messages.
func (f BinaryEncoderFactory) NewDeterministicBinaryEncoder(configurations protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView], maximumDecodedSizeBytes uint32) (DeterministicBinaryEncoder, error) {
	return newBinaryEncoder(
		f,
		configurations,
		maximumDecodedSizeBytes,
		model_encoding_pb.EncodingMode_DETERMINISTIC,
		NewZstdCompressingDeterministicBinaryEncoder,
		NewEncryptingDeterministicBinaryEncoder,
		NewChainedDeterministicBinaryEncoder,
	)
}

// KeyedBinaryEncoder can be used to encode binary data. It differs from
// DeterministicBinaryEncoder in that the caller of EncodeBinary() is
// free to choose the decoding parameters, as opposed to letting them be
// chosen by the implementation.
//
// KeyedBinaryEncoder can be used to encode objects that are referenced
// from tags contained in Tag Store. For these objects it is not
// possible to use DeterministicBinaryEncoder, because Tag Store
// provides no facilities for storing decoding parameters.
//
// Storing decoding parameters in Tag Store would also be undesirable,
// as that would allow objects referenced by tags to be trivially
// decrypted if an encryption key is leaked. It is better to let the
// decoding parameters be based on a part of a tag's key that is never
// written to storage.
type KeyedBinaryEncoder interface {
	BinaryEncoder

	// EncodeBinary encodes the data stored in buf[offset:] using
	// the provided decoding parameters. The first offset bytes of
	// buf are preserved, and are also present at the start of the
	// returned buffer. This permits callers to reserve space in
	// front of the encoded data.
	//
	// Ownership of buf is transferred to the encoder. It may modify
	// buf, and use its spare capacity to encode data in place.
	EncodeBinary(buf []byte, offset int, parameters []byte) ([]byte, error)
}

// NewKeyedBinaryEncoderFromProto creates a KeyedBinaryEncoder that
// behaves according to the specification provided in the form of a
// Protobuf message.
func (f BinaryEncoderFactory) NewKeyedBinaryEncoderFromProto(configurations []*model_encoding_pb.BinaryEncoder, maximumDecodedSizeBytes uint32) (KeyedBinaryEncoder, error) {
	views, err := newBinaryEncoderViews(configurations)
	if err != nil {
		return nil, err
	}
	return f.NewKeyedBinaryEncoder(views, maximumDecodedSizeBytes)
}

// NewKeyedBinaryEncoder creates a KeyedBinaryEncoder that behaves
// according to the specification provided in the form of a list of
// BinaryEncoder messages.
func (f BinaryEncoderFactory) NewKeyedBinaryEncoder(configurations protorecord.RepeatedMessage[model_encoding_pb.BinaryEncoderView], maximumDecodedSizeBytes uint32) (KeyedBinaryEncoder, error) {
	return newBinaryEncoder(
		f,
		configurations,
		maximumDecodedSizeBytes,
		model_encoding_pb.EncodingMode_KEYED,
		NewZstdCompressingKeyedBinaryEncoder,
		NewEncryptingKeyedBinaryEncoder,
		NewChainedKeyedBinaryEncoder,
	)
}
