package parser

import (
	"unique"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/encoding/protorecord/wellknown"
	model_core "bonanza.build/pkg/model/core"

	"github.com/buildbarn/bb-storage/pkg/util"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type bytesValueObjectParser[TReference any] struct{}

// NewBytesValueObjectParser creates an ObjectParser for objects that
// are leaves containing a google.protobuf.BytesValue, such as chunks
// of files. It returns the value of the BytesValue.
func NewBytesValueObjectParser[TReference any]() ObjectParser[TReference, []byte] {
	return &bytesValueObjectParser[TReference]{}
}

func (bytesValueObjectParser[TReference]) ParseObject(in model_core.Message[[]byte, TReference], decodingParameters []byte) ([]byte, error) {
	if len(decodingParameters) > 0 {
		return nil, status.Error(codes.InvalidArgument, "Unexpected decoding parameters")
	}

	if degree := in.OutgoingReferences.GetDegree(); degree > 0 {
		return nil, status.Errorf(codes.InvalidArgument, "Object has a degree of %d, while zero was expected", degree)
	}
	bytesValue, err := protorecord.Parse[wellknown.BytesValueView](in.Message, 0)
	if err != nil {
		return nil, util.StatusWrapWithCode(err, codes.InvalidArgument, "Failed to parse message")
	}
	return bytesValue.GetValue(), nil
}

type bytesValueObjectParserKey struct{}

var bytesValueObjectParserKeyHandle = unique.Make[any](bytesValueObjectParserKey{})

func (bytesValueObjectParser[TReference]) AppendUniqueKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	return append(keys, bytesValueObjectParserKeyHandle)
}

func (bytesValueObjectParser[TReference]) GetDecodingParametersSizeBytes() int {
	return 0
}
