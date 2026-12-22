package utils

import (
	"errors"
	"os"
	"path/filepath"
)

// Exists checks whether file or directory exists under the given 'path' on the system.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return !os.IsNotExist(err)
}

// ExpandHome replaces a leading "~" in path with the current user's home directory, as returned
// by os.UserHomeDir. Paths that do not start with "~" are returned unchanged. The "~user" form
// is not supported and returns an error.
func ExpandHome(path string) (string, error) {
	if path == "" || path[0] != '~' {
		return path, nil
	}
	if len(path) > 1 && path[1] != '/' && path[1] != '\\' {
		return "", errors.New("cannot expand user-specific home dir")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, path[1:]), nil
}
