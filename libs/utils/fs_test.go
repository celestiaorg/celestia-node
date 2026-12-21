package utils

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExpandHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "absolute", in: "/var/lib/celestia", want: "/var/lib/celestia"},
		{name: "relative", in: "data/store", want: "data/store"},
		{name: "tilde not at start", in: "/srv/~/store", want: "/srv/~/store"},
		{name: "home only", in: "~", want: home},
		{name: "home with slash", in: "~/", want: home},
		{name: "home subdir", in: "~/.celestia-light", want: filepath.Join(home, ".celestia-light")},
		{name: "home nested", in: "~/a/b/../c", want: filepath.Join(home, "a", "c")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExpandHome(tc.in)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}

	t.Run("other user's home is rejected", func(t *testing.T) {
		_, err := ExpandHome("~alice/store")
		require.Error(t, err)
	})

	t.Run("unknown home dir is an error", func(t *testing.T) {
		t.Setenv("HOME", "")
		if runtime.GOOS == "windows" {
			t.Setenv("USERPROFILE", "")
		}
		_, err := ExpandHome("~/store")
		require.Error(t, err)

		// Paths that do not start with "~" never need the home dir.
		got, err := ExpandHome("/abs")
		require.NoError(t, err)
		require.Equal(t, "/abs", got)
	})
}
