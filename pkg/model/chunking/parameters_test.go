package chunking_test

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	"bonanza.build/pkg/model/chunking"
	"bonanza.build/pkg/model/core/inlinedtree"
	model_chunking_pb "bonanza.build/pkg/proto/model/chunking"
	object_pb "bonanza.build/pkg/proto/storage/object"
	"bonanza.build/pkg/storage/object"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestNewParameters(t *testing.T) {
	referenceFormat := util.Must(object.NewReferenceFormat(object_pb.ReferenceFormat_SHA256_V1))
	maximumObjectSizeBytes := uint32(referenceFormat.GetMaximumObjectSizeBytes())

	t.Run("MissingView", func(t *testing.T) {
		_, err := chunking.NewParametersFromView(model_chunking_pb.ParametersView{}, referenceFormat)
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "No chunking parameters provided"), err)
	})

	t.Run("MinimumSizeTooSmall", func(t *testing.T) {
		_, err := chunking.NewParameters(1023, 8*1023, referenceFormat)
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Minimum size is below 1024 bytes"), err)
	})

	t.Run("MaximumSizeTooLarge", func(t *testing.T) {
		_, err := chunking.NewParameters(maximumObjectSizeBytes/2+1, 0, referenceFormat)
		testutil.RequireEqualStatus(t, status.Errorf(codes.InvalidArgument, "Maximum size (twice the minimum size) is above maximum object size of %d bytes", maximumObjectSizeBytes), err)
	})

	t.Run("HorizonSizeTooLarge", func(t *testing.T) {
		_, err := chunking.NewParameters(4096, 32*4096+1, referenceFormat)
		testutil.RequireEqualStatus(t, status.Error(codes.InvalidArgument, "Horizon size is more than 32 times as large as the minimum size"), err)
	})

	t.Run("Success", func(t *testing.T) {
		for _, m := range []struct {
			MinimumSizeBytes uint32
			HorizonSizeBytes uint32
		}{
			{MinimumSizeBytes: 1024, HorizonSizeBytes: 0},
			{MinimumSizeBytes: 4096, HorizonSizeBytes: 32 * 4096},
			{MinimumSizeBytes: maximumObjectSizeBytes / 2, HorizonSizeBytes: maximumObjectSizeBytes * 4},
		} {
			parameters, err := chunking.NewParameters(m.MinimumSizeBytes, m.HorizonSizeBytes, referenceFormat)
			require.NoError(t, err)
			view := protorecord.ToView(
				(&model_chunking_pb.ParametersBuilder{}).
					SetMinimumSizeBytes(m.MinimumSizeBytes).
					SetHorizonSizeBytes(m.HorizonSizeBytes).
					Build(),
			)
			fromView, err := chunking.NewParametersFromView(view, referenceFormat)
			require.NoError(t, err)
			require.Equal(t, parameters, fromView)
			require.Equal(t, int(m.MinimumSizeBytes), parameters.GetMinimumSizeBytes())
			require.Equal(t, inlinedtree.Options{
				ReferenceFormat:  referenceFormat,
				MaximumSizeBytes: int(m.MinimumSizeBytes)*2 - 1,
			}, parameters.GetInlinedTreeOptions())
			require.Equal(t, int(m.HorizonSizeBytes), parameters.GetHorizonSizeBytes())
		}
	})
}
