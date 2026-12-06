package analysis

import (
	"testing"

	model_core "bonanza.build/pkg/model/core"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/buildbarn/bb-storage/pkg/filesystem/path"
	"github.com/buildbarn/bb-storage/pkg/util"
	"github.com/stretchr/testify/require"
)

func TestGetSymlinkHostPath(t *testing.T) {
	const rootPath = "/usr/lib/jvm/java-21-openjdk-amd64"
	lib := (*path.Trace)(nil).Append(path.MustNewComponent("lib"))

	for _, tc := range []struct {
		name     string
		dPath    *path.Trace
		target   string
		expected string
	}{
		{"AbsoluteTarget", lib, "/etc/java-21-openjdk/security/java.security", "/etc/java-21-openjdk/security/java.security"},
		{"AbsoluteTargetWithDotDot", lib, "/etc/../usr/share/java", "/usr/share/java"},
		{"EscapesFromRoot", nil, "../../../share/doc/openjdk-21-jre-headless", "/usr/share/doc/openjdk-21-jre-headless"},
		{"EscapesFromSubdirectory", lib, "../../openjdk-21/src.zip", "/usr/lib/jvm/openjdk-21/src.zip"},
		{"ReentersRoot", lib, "../../java-21-openjdk-amd64/release", "/usr/lib/jvm/java-21-openjdk-amd64/release"},
		{"AscendsAboveFileSystemRoot", nil, "../../../../../../etc/passwd", "/etc/passwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hostPath, err := getSymlinkHostPath(rootPath, tc.dPath, path.UNIXFormat.NewParser(tc.target))
			require.NoError(t, err)
			hostPathBuilder, scopeWalker := path.EmptyBuilder.Join(path.VoidScopeWalker)
			require.NoError(t, path.Resolve(hostPath, scopeWalker))
			require.Equal(t, tc.expected, hostPathBuilder.GetUNIXString())
		})
	}
}

// fakeRepoPlatformHostPathValueGetter returns captured host paths,
// keyed by their absolute path.
type fakeRepoPlatformHostPathValueGetter map[string]model_core.Message[model_analysis_pb.RepoPlatformHostPath_ValueView, model_core.CreatedObjectTree]

func (g fakeRepoPlatformHostPathValueGetter) GetRepoPlatformHostPathValue(key *model_analysis_pb.RepoPlatformHostPath_KeyBuilder) model_core.Message[model_analysis_pb.RepoPlatformHostPath_ValueView, model_core.CreatedObjectTree] {
	return g[key.GetAbsolutePath()]
}

func TestChangeTrackingDirectorySymlinksRelativizer(t *testing.T) {
	const rootPath = "/usr/lib/jvm/java-21-openjdk-amd64"
	capturedFile := newTestMessage(func(patcher *model_core.ReferencePatcher[model_core.CreatedObjectTree]) *model_analysis_pb.RepoPlatformHostPath_ValueBuilder {
		return (&model_analysis_pb.RepoPlatformHostPath_ValueBuilder{}).
			SetFile(newTestFileProperties(patcher, "Hello", false).Build())
	})

	root := &testChangeTrackingDirectory{}
	root.setSymlinkSimple(newTestComponent("docs"), path.UNIXFormat.NewParser("../../../share/doc/openjdk-21-jre-headless"))
	root.setSymlinkSimple(newTestComponent("release"), path.UNIXFormat.NewParser("RELEASE"))
	lib := &testChangeTrackingDirectory{}
	lib.setSymlinkSimple(newTestComponent("security"), path.UNIXFormat.NewParser("/etc/java-21-openjdk/security"))
	lib.setSymlinkSimple(newTestComponent("release"), path.UNIXFormat.NewParser("/usr/lib/jvm/java-21-openjdk-amd64/release"))
	lib.setSymlinkSimple(newTestComponent("libatk-wrapper.so"), path.UNIXFormat.NewParser("../../../x86_64-linux-gnu/jni/libatk-wrapper.so"))
	root.setDirectorySimple(newTestComponent("lib"), lib)

	sr := changeTrackingDirectorySymlinksRelativizer[model_core.CreatedObjectTree, model_core.CreatedObjectTree]{
		context: t.Context(),
		environment: fakeRepoPlatformHostPathValueGetter{
			"/usr/share/doc/openjdk-21-jre-headless": model_core.NewMessage(model_core.MustBuildView[model_analysis_pb.RepoPlatformHostPath_ValueView](capturedFile.Message), capturedFile.OutgoingReferences),
			"/etc/java-21-openjdk/security":          model_core.NewMessage(model_core.MustBuildView[model_analysis_pb.RepoPlatformHostPath_ValueView](capturedFile.Message), capturedFile.OutgoingReferences),
			"/usr/lib/x86_64-linux-gnu/jni/libatk-wrapper.so": model_core.NewSimpleMessage[model_core.CreatedObjectTree](
				model_core.MustBuildView[model_analysis_pb.RepoPlatformHostPath_ValueView](&model_analysis_pb.RepoPlatformHostPath_ValueBuilder{}),
			),
		},
		directoryLoadOptions:          &changeTrackingDirectoryLoadOptions[model_core.CreatedObjectTree]{},
		virtualRootScopeWalkerFactory: util.Must(path.NewVirtualRootScopeWalkerFactory(path.UNIXFormat.NewParser(rootPath), nil)),
		rootPath:                      rootPath,
	}
	require.NoError(t, sr.relativizeSymlinksRecursively(util.NewNonEmptyStack(root), nil, 0))

	// Symlinks pointing outside the root directory are replaced
	// by the captured host path.
	require.Contains(t, root.files, newTestComponent("docs"))
	require.NotContains(t, root.symlinks, newTestComponent("docs"))
	require.Contains(t, lib.files, newTestComponent("security"))
	require.NotContains(t, lib.symlinks, newTestComponent("security"))

	// Symlinks pointing to host paths that do not exist are
	// removed.
	require.NotContains(t, lib.symlinks, newTestComponent("libatk-wrapper.so"))
	require.NotContains(t, lib.files, newTestComponent("libatk-wrapper.so"))

	// Symlinks pointing into the root directory are made relative.
	require.Equal(t, "RELEASE", getTestSymlinkTarget(t, root, "release"))
	require.Equal(t, "../release", getTestSymlinkTarget(t, lib, "release"))
}

func getTestSymlinkTarget(t *testing.T, d *testChangeTrackingDirectory, name string) string {
	target, ok := d.symlinks[newTestComponent(name)]
	require.True(t, ok)
	targetBuilder, scopeWalker := path.EmptyBuilder.Join(path.VoidScopeWalker)
	require.NoError(t, path.Resolve(target, scopeWalker))
	return targetBuilder.GetUNIXString()
}
