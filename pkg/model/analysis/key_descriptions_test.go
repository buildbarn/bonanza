package analysis_test

import (
	"strings"
	"testing"

	"bonanza.build/pkg/encoding/protorecord/reflection"
	model_evaluation "bonanza.build/pkg/model/evaluation"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/stretchr/testify/require"
)

// TestKeyDescriptions ensures that all keys used by the analysis
// computer have a valid human readable description, so that tools such
// as bonanza_bazel and bonanza_browser can display them. The same holds
// for messages that are used to report progress.
func TestKeyDescriptions(t *testing.T) {
	registry, err := reflection.NewRegistry(model_analysis_pb.AnalysisFileDescriptor)
	require.NoError(t, err)
	keysCount, progressCount := 0, 0
	for key := range registry.Messages() {
		parent, ok := strings.CutSuffix(key.FullName(), ".Key")
		if !ok || !strings.HasPrefix(parent, "bonanza.model.analysis.") {
			continue
		}
		keysCount++
		progress, hasProgress := registry.FindMessageByName(parent + ".Progress")
		if hasProgress {
			progressCount++
		}
		t.Run(strings.TrimPrefix(parent, "bonanza.model.analysis."), func(t *testing.T) {
			ok, err := model_evaluation.ValidateKeyDescription(key)
			require.NoError(t, err)
			require.True(t, ok, "Key has no bonanza.model.evaluation.key_description option")

			if hasProgress {
				ok, err := model_evaluation.ValidateProgressDescription(progress)
				require.NoError(t, err)
				require.True(t, ok, "Progress has no bonanza.model.evaluation.progress_description option")
			}
		})
	}
	require.NotZero(t, keysCount)
	require.NotZero(t, progressCount)
}
