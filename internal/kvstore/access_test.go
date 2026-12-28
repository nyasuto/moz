//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package kvstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Another user who may write to the data file must stay able to, whoever creates
// the lock file or compacts.
func TestLockAndCompactionKeepAccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
	if err := os.WriteFile(path, []byte("a\t1\na\t2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
	}
	owner := os.Getuid()
	if owner == 0 { // Only root can make files for others
		owner = 12345
		if err := os.Chown(path, owner, owner); err != nil {
			t.Fatal(err)
		}
	}

	store := openTestStore(t, path, false)
	if err := store.Compact(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + ".lock"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0660 {
			t.Errorf("%s has mode %o, want 660", name, perm)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != owner {
			t.Errorf("%s has owner %v, want %d", name, stat.Uid, owner)
		}
	}
}

func TestReadOnlyStore(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MOZ_DATA_DIR", dir)
	const content = "a\t1\na\t2\n"
	if err := os.WriteFile(filepath.Join(dir, "moz.log"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	store := NewWithConfig(DefaultCompactionConfig(), StorageConfig{TextFile: "moz.log", ReadOnly: true})

	if got, err := store.Get("a"); err != nil || got != "2" {
		t.Errorf("Get(a) = %q, %v", got, err)
	}
	for name, err := range map[string]error{
		"Put": store.Put("b", "1"), "Delete": store.Delete("a"), "Compact": store.Compact(),
	} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s = %v, want ErrReadOnly", name, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "moz.log")); err != nil || string(got) != content {
		t.Errorf("file = %q, %v; want it unchanged", got, err)
	}
}
