package evaluation_test

import (
	"testing"

	"bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/buildbarn/bb-storage/pkg/testutil"
	"github.com/stretchr/testify/require"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetValueMessageDescriptor(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		descriptor, err := evaluation.GetValueMessageDescriptor(analysisRegistry, (model_analysis_pb.RawActionResult_KeyView{}).MessageName())
		require.NoError(t, err)
		require.Equal(t, (model_analysis_pb.RawActionResult_ValueView{}).MessageName(), descriptor.FullName())
	})

	t.Run("NotAKey", func(t *testing.T) {
		_, err := evaluation.GetValueMessageDescriptor(analysisRegistry, (model_analysis_pb.RawActionResult_ValueView{}).MessageName())
		require.EqualError(t, err, "key message type \"bonanza.model.analysis.RawActionResult.Value\" is not named \"Key\"")
	})
}

func TestGetProgressMessageDescriptor(t *testing.T) {
	t.Run("Success", func(t *testing.T) {
		descriptor, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, (model_analysis_pb.RawActionResult_KeyView{}).MessageName())
		require.NoError(t, err)
		require.Equal(t, (model_analysis_pb.RawActionResult_ProgressView{}).MessageName(), descriptor.FullName())
	})

	t.Run("NoProgress", func(t *testing.T) {
		// Not all keys report progress.
		_, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, (model_analysis_pb.ActionEncoders_KeyView{}).MessageName())
		testutil.RequireEqualStatus(t, status.Error(codes.NotFound, "Message type \"bonanza.model.analysis.ActionEncoders.Progress\" not found"), err)
	})

	t.Run("NotAKey", func(t *testing.T) {
		_, err := evaluation.GetProgressMessageDescriptor(analysisRegistry, "google.protobuf.Empty")
		require.EqualError(t, err, "key message type \"google.protobuf.Empty\" is not named \"Key\"")
	})
}
