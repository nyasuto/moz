//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package kvstore

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// Others who may write to the data file must stay able to, whoever compacts or
// creates the lock file.
func TestLockAndCompactionKeepAccess(t *testing.T) {
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 { // Only root can make files for others
		uid, gid = 12345, 12346
	} else if groups, err := os.Getgroups(); err == nil {
		for _, group := range groups { // A shared group, if this user has one
			if group != gid {
				gid = group
				break
			}
		}
	}

	path := filepath.Join(t.TempDir(), "store.log")
	for name, content := range map[string]string{path: "a\t1\na\t2\n", path + ".lock": ""} {
		if err := os.WriteFile(name, []byte(content), 0600); err != nil { // The lock is from an earlier version
			t.Fatal(err)
		}
	}
	if err := os.Chown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0660); err != nil {
		t.Fatal(err)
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
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatal("no owner information")
		}
		if perm := info.Mode().Perm(); perm != 0660 || int(stat.Uid) != uid || int(stat.Gid) != gid {
			t.Errorf("%s is %d:%d %o, want %d:%d 660", name, stat.Uid, stat.Gid, perm, uid, gid)
		}
	}
}

// Otherwise writes would keep failing after the data file is writable again.
func TestLockStaysUsableForReadOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
	if err := os.WriteFile(path, []byte("a\t1\n"), 0400); err != nil {
		t.Fatal(err)
	}
	if store, err := Open(path, DefaultCompactionConfig(), StorageConfig{Format: "text"}); err == nil { // As root
		_ = store.Close()
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("lock file has mode %o, want 600", perm)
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
