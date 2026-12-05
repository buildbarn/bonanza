package analysis

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"
	model_command_pb "bonanza.build/pkg/proto/model/command"

	"github.com/stretchr/testify/require"
)

func TestGetRepoEnvironmentVariables(t *testing.T) {
	repoPlatform := protorecord.ToView((&model_analysis_pb.RegisteredRepoPlatform_ValueBuilder{}).
		SetRepositoryOsEnviron(protorecord.BuildRepeatedMessage(
			(&model_analysis_pb.RegisteredRepoPlatform_Value_EnvironmentVariableBuilder{}).SetName("HOME").SetValue("/home/builder").Build(),
			(&model_analysis_pb.RegisteredRepoPlatform_Value_EnvironmentVariableBuilder{}).SetName("PATH").SetValue("/bin:/usr/bin").Build(),
		)).
		Build())

	t.Run("NoRepoEnv", func(t *testing.T) {
		require.Equal(t, map[string]string{
			"HOME": "/home/builder",
			"PATH": "/bin:/usr/bin",
		}, getRepoEnvironmentVariables(
			repoPlatform,
			protorecord.ToView((&model_analysis_pb.RepoEnvironment_ValueBuilder{}).Build()),
		))
	})

	t.Run("RepoEnvAppliedOnTop", func(t *testing.T) {
		require.Equal(t, map[string]string{
			"HOME":          "/home/builder",
			"PATH":          "/opt/bin:/bin:/usr/bin",
			"PYENV_VERSION": "3.13",
		}, getRepoEnvironmentVariables(
			repoPlatform,
			protorecord.ToView((&model_analysis_pb.RepoEnvironment_ValueBuilder{}).
				SetEnvironmentVariables(protorecord.BuildRepeatedMessage(
					(&model_command_pb.EnvironmentVariableBuilder{}).SetName("PATH").SetValue("/opt/bin:/bin:/usr/bin").Build(),
					(&model_command_pb.EnvironmentVariableBuilder{}).SetName("PYENV_VERSION").SetValue("3.13").Build(),
				)).
				Build()),
		))
	})
}
