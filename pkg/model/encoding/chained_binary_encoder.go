package encoding

import (
	"unique"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type chainedBinaryEncoder[TBinaryEncoder BinaryEncoder] struct {
	encoders []TBinaryEncoder
}

// GetEncodingCapacityBytes returns the capacity needed by the first
// encoding step, as it is the only one that operates on the buffer
// provided by the caller.
//
// This is only sufficient to perform all encoding steps in place if
// the steps that follow the first one store their output in a newly
// allocated buffer. This is the case for chains that consist of zero
// or more compression steps, followed by an optional encryption step.
// Other chains are still encoded correctly, but cause buffers to be
// reallocated.
func (be *chainedBinaryEncoder[TBinaryEncoder]) GetEncodingCapacityBytes(sizeBytes int) int {
	if len(be.encoders) == 0 {
		return sizeBytes
	}
	return be.encoders[0].GetEncodingCapacityBytes(sizeBytes)
}

func (be *chainedBinaryEncoder[TBinaryEncoder]) DecodeBinary(in, parameters []byte) ([]byte, error) {
	// Invoke decoders the other way around.
	for i := len(be.encoders); i > 0; i-- {
		var err error
		in, err = be.encoders[i-1].DecodeBinary(in, parameters)
		if err != nil {
			return nil, err
		}
		parameters = nil
	}
	if len(parameters) > 0 {
		return nil, status.Error(codes.InvalidArgument, "Unexpected decoding parameters")
	}
	return in, nil
}

func (be *chainedBinaryEncoder[TBinaryEncoder]) AppendUniqueDecodingKeys(keys []unique.Handle[any]) []unique.Handle[any] {
	for i := len(be.encoders); i > 0; i-- {
		keys = be.encoders[i-1].AppendUniqueDecodingKeys(keys)
	}
	return keys
}

func (be *chainedBinaryEncoder[TBinaryEncoder]) IsAutoDetecting() bool {
	// Decoding fails if any of the decoding steps fails.
	for _, encoder := range be.encoders {
		if encoder.IsAutoDetecting() {
			return true
		}
	}
	return false
}

func (be *chainedBinaryEncoder[TBinaryEncoder]) GetDecodingParametersSizeBytes() int {
	// Only the last encoding step may yield decoding parameters.
	// This is also the step to which they are provided when
	// decoding.
	if len(be.encoders) == 0 {
		return 0
	}
	return be.encoders[len(be.encoders)-1].GetDecodingParametersSizeBytes()
}

type chainedDeterministicBinaryEncoder struct {
	chainedBinaryEncoder[DeterministicBinaryEncoder]
}

// NewChainedDeterministicBinaryEncoder creates a
// DeterministicBinaryEncoder that is capable of applying multiple
// encoding/decoding steps. It can be used to, for example, apply both
// compression and encryption.
func NewChainedDeterministicBinaryEncoder(encoders []DeterministicBinaryEncoder) DeterministicBinaryEncoder {
	if len(encoders) == 1 {
		return encoders[0]
	}
	return &chainedDeterministicBinaryEncoder{
		chainedBinaryEncoder: chainedBinaryEncoder[DeterministicBinaryEncoder]{
			encoders: encoders,
		},
	}
}

func (be *chainedDeterministicBinaryEncoder) EncodeBinary(buf []byte, offset int) ([]byte, []byte, error) {
	// Invoke encoders in forward order.
	var parameters []byte
	for _, encoder := range be.encoders {
		if len(parameters) > 0 {
			return nil, nil, status.Error(codes.InvalidArgument, "Binary encoders that yield decoding parameters must be the last in the chain")
		}
		var err error
		buf, parameters, err = encoder.EncodeBinary(buf, offset)
		if err != nil {
			return nil, nil, err
		}
	}
	return buf, parameters, nil
}

type chainedKeyedBinaryEncoder struct {
	chainedBinaryEncoder[KeyedBinaryEncoder]
}

// NewChainedKeyedBinaryEncoder creates a KeyedBinaryEncoder that is
// capable of applying multiple encoding/decoding steps. It can be used
// to, for example, apply both compression and encryption.
func NewChainedKeyedBinaryEncoder(encoders []KeyedBinaryEncoder) KeyedBinaryEncoder {
	if len(encoders) == 1 {
		return encoders[0]
	}
	return &chainedKeyedBinaryEncoder{
		chainedBinaryEncoder: chainedBinaryEncoder[KeyedBinaryEncoder]{
			encoders: encoders,
		},
	}
}

func (be *chainedKeyedBinaryEncoder) EncodeBinary(buf []byte, offset int, parameters []byte) ([]byte, error) {
	// Invoke encoders in forward order, providing the decoding
	// parameters to the last encoding step.
	for i, encoder := range be.encoders {
		var stepParameters []byte
		if i == len(be.encoders)-1 {
			stepParameters = parameters
		}
		var err error
		buf, err = encoder.EncodeBinary(buf, offset, stepParameters)
		if err != nil {
			return nil, err
		}
	}
	return buf, nil
}
