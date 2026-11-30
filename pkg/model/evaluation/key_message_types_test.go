package evaluation_test

import (
	"testing"

	"bonanza.build/pkg/model/evaluation"
	model_format "bonanza.build/pkg/model/format"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetValueMessageDescriptor(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		descriptor, err := evaluation.GetValueMessageDescriptor(analysisRegistry, model_format.TypeName((model_analysis_pb.RawActionResult_KeyView{}).Type()))
		require.NoError(t, err)
		require.Equal(t, model_format.TypeName((model_analysis_pb.RawActionResult_ValueView{}).Type()), descriptor.FullName())
	})

	t.Run("NotAKey", func(t *testing.T) {
		_, err := evaluation.GetValueMessageDescriptor(analysisRegistry, model_format.TypeName((model_analysis_pb.RawActionResult_ValueView{}).Type()))
		require.EqualError(t, err, "key message type \"bonanza.model.analysis.RawActionResult.Value\" is not named \"Key\"")
	})
}

func TestGetProgressMessageDescriptor(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		descriptor, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, model_format.TypeName((model_analysis_pb.RawActionResult_KeyView{}).Type()))
		require.NoError(t, err)
		require.Equal(t, model_format.TypeName((model_analysis_pb.RawActionResult_ProgressView{}).Type()), descriptor.FullName())
	})

	t.Run("NoProgress", func(t *testing.T) {
		// Not all keys report progress.
		_, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, model_format.TypeName((model_analysis_pb.ActionEncoders_KeyView{}).Type()))
		testutil.RequireEqualStatus(t, status.Error(codes.NotFound, "Message type \"bonanza.model.analysis.ActionEncoders.Progress\" not found"), err)
	})

	t.Run("NotAKey", func(t *testing.T) {
		_, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, "google.protobuf.Empty")
		require.EqualError(t, err, "key message type \"google.protobuf.Empty\" is not named \"Key\"")
	})
}
