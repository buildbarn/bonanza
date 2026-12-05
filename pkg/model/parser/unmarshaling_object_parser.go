package parser

import (
	"unique"

	model_core "bonanza.build/pkg/model/core"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type unmarshalingObjectParser[TReference, TValue any] struct {
	unmarshaler model_core.Unmarshaler[TValue]
}

// NewUnmarshalingObjectParser creates an ObjectParser that unmarshals the
// payload of objects using a model_core.Unmarshaler.
//
// The unmarshaler is used to uniquely identify the parser. It must
// therefore be comparable, and unmarshalers that compare equal must
// yield the same results.
func NewUnmarshalingObjectParser[TReference, TValue any](unmarshaler model_core.Unmarshaler[TValue]) MessageObjectParser[TReference, TValue] {
	return &unmarshalingObjectParser[TReference, TValue]{
		unmarshaler: unmarshaler,
	}
}

func (p *unmarshalingObjectParser[TReference, TValue]) ParseObject(in model_core.Message[[]byte, TReference], decodingParameters []byte) (model_core.Message[TValue, TReference], error) {
	if len(decodingParameters) > 0 {
		return model_core.Message[TValue, TReference]{}, status.Error(codes.InvalidArgument, "Unexpected decoding parameters")
	}

	value, err := p.unmarshaler.Unmarshal(in.Message, in.OutgoingReferences.GetDegree())
	if err != nil {
		return model_core.Message[TValue, TReference]{}, err
	}
	return model_core.NewMessage(value, in.OutgoingReferences), nil
}

func (p *unmarshalingObjectParser[TReference, TValue]) AppendUniqueKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	return append(keys, unique.Make[any](p.unmarshaler))
}

func (unmarshalingObjectParser[TReference, TValue]) GetDecodingParametersSizeBytes() int {
	return 0
}
