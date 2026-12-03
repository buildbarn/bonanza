package build

import (
	"testing"

	"bonanza.build/pkg/encoding/protorecord"
	model_analysis_pb "bonanza.build/pkg/proto/model/analysis"

	"github.com/stretchr/testify/require"
)

func first[T, U any](t T, _ U) T {
	return t
}

func requireOutputSelection(t *testing.T, defaultInfoFiles bool, outputGroups []string, selection *model_analysis_pb.OutputSelectionBuilder) {
	t.Helper()
	view := protorecord.ToView(selection.Build())
	require.Equal(t, defaultInfoFiles, view.GetDefaultInfoFiles())
	require.Equal(t, outputGroups, append([]string{}, view.GetOutputGroups().ToSlice()...))
}

func TestGetOutputSelection(t *testing.T) {
	t.Run("Default", func(t *testing.T) {
		// By default, only the files contained in
		// DefaultInfo.files are built.
		requireOutputSelection(t, true, []string{}, first(getOutputSelection(nil, nil)))
	})

	t.Run("AddAndRemove", func(t *testing.T) {
		// Groups prefixed by "+" and "-" modify the default set.
		requireOutputSelection(t, true, []string{"line_counts"}, first(getOutputSelection([]string{"+line_counts"}, nil)))
		requireOutputSelection(t, false, []string{"line_counts"}, first(getOutputSelection([]string{"+line_counts", "-default"}, nil)))
	})

	t.Run("Replace", func(t *testing.T) {
		// If at least one group is not prefixed, the default
		// set is omitted. Values may be comma separated.
		requireOutputSelection(t, false, []string{"a", "b"}, first(getOutputSelection([]string{"b,a"}, nil)))
		requireOutputSelection(t, false, []string{"a", "c"}, first(getOutputSelection([]string{"a", "+c,-b"}, nil)))
		requireOutputSelection(t, true, []string{}, first(getOutputSelection([]string{"default"}, nil)))
		requireOutputSelection(t, false, []string{}, first(getOutputSelection([]string{"a,-a"}, nil)))
	})
	t.Run("ExplicitOutputGroups", func(t *testing.T) {
		// Output groups that are requested explicitly are
		// returned, excluding "default" and removed groups.
		_, explicit := getOutputSelection([]string{"+a,b,default", "-b"}, nil)
		require.Equal(t, []string{"a"}, explicit)

		_, explicit = getOutputSelection(nil, nil)
		require.Empty(t, explicit)
	})
	t.Run("ExtraDefaultOutputGroups", func(t *testing.T) {
		// Extra default output groups are part of the default
		// set. They are omitted if an unprefixed group is
		// provided, and can be removed using "-".
		selection, explicit := getOutputSelection(nil, []string{"x,y"})
		requireOutputSelection(t, true, []string{"x", "y"}, selection)
		require.Empty(t, explicit)

		selection, explicit = getOutputSelection([]string{"+z,-x"}, []string{"x,y"})
		requireOutputSelection(t, true, []string{"y", "z"}, selection)
		require.Equal(t, []string{"z"}, explicit)

		selection, _ = getOutputSelection([]string{"z"}, []string{"x,y"})
		requireOutputSelection(t, false, []string{"z"}, selection)
	})
}
