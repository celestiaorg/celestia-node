package nodebuilder

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSaveConfigAtomicReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	original := "original config\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	replacement := "complete replacement\n"
	err := saveConfig(path, func(w io.Writer) error {
		if _, err := io.WriteString(w, replacement); err != nil {
			return err
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(contents) != original {
			t.Fatalf("destination changed before replacement: %q", contents)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != replacement {
		t.Fatalf("saved %q, want %q", contents, replacement)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.toml" {
		t.Fatalf("unexpected files after save: %v", entries)
	}
}

func TestSaveConfigPreservesExistingFile(t *testing.T) {
	for _, failure := range []string{"encode", "sync"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			original := "original config\n"
			if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
				t.Fatal(err)
			}
			wantErr := errors.New("encoding failed after a partial write")
			if failure == "sync" {
				wantErr = os.ErrClosed
			}
			err := saveConfig(path, func(w io.Writer) error {
				if _, err := io.WriteString(w, "partial replacement"); err != nil {
					return err
				}
				if failure == "sync" {
					// Closing the real file forces the subsequent Sync to fail.
					return w.(*os.File).Close()
				}
				return wantErr
			})
			if !errors.Is(err, wantErr) {
				t.Fatalf("save error = %v, want %v", err, wantErr)
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(contents) != original {
				t.Fatalf("destination changed after failed save: %q", contents)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "config.toml" {
				t.Fatalf("unexpected files after failed save: %v", entries)
			}
		})
	}
}

func TestSaveConfigCleansTempFile(t *testing.T) {
	for _, failure := range []string{"encode", "sync", "rename"} {
		t.Run(failure, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			err := saveConfig(path, func(w io.Writer) error {
				if _, err := io.WriteString(w, "partial replacement"); err != nil {
					return err
				}
				switch failure {
				case "encode":
					return errors.New("encoding failed")
				case "sync":
					return w.(*os.File).Close()
				case "rename":
					// A directory at the destination prevents the final rename.
					return os.Mkdir(path, 0o700)
				}
				return nil
			})
			if err == nil {
				t.Fatal("save unexpectedly succeeded")
			}
			if failure == "rename" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("files remain after failed save: %v", entries)
			}
		})
	}
}

func TestSaveConfigFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits are not supported on Windows")
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	encode := func(w io.Writer) error {
		_, err := io.WriteString(w, "config\n")
		return err
	}
	if err := saveConfig(path, encode); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("new config mode = %v, want 0600", info.Mode().Perm())
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(path, encode); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("existing config mode = %v, want 0640", info.Mode().Perm())
	}
}

func TestSaveConfigFileSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Creating symlinks may require extra privileges on Windows")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "target.toml")
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.toml", path); err != nil {
		t.Fatal(err)
	}
	err := saveConfig(path, func(w io.Writer) error {
		_, err := io.WriteString(w, "replacement")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := os.Readlink(path)
	if err != nil {
		t.Fatal(err)
	}
	if link != "target.toml" {
		t.Fatalf("symlink changed to %q", link)
	}
	contents, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "replacement" {
		t.Fatalf("target contents = %q, want replacement", contents)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(path, func(io.Writer) error { return nil }); err == nil {
		t.Fatal("saving through a dangling symlink unexpectedly succeeded")
	}
	if _, err := os.Readlink(path); err != nil {
		t.Fatalf("failed save removed the dangling symlink: %v", err)
	}
}
