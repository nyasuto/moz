package kvstore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var noCompaction = CompactionConfig{Enabled: false}

func openTestStore(t *testing.T, path string, syncWrites bool) *KVStore {
	t.Helper()
	store, err := Open(path, noCompaction, StorageConfig{SyncWrites: syncWrites})
	if err != nil {
		t.Fatalf("Open(%s) failed: %v", path, err)
	}
	return store
}

// hookSync replaces the sync calls for one test.
func hookSync(t *testing.T, file func(*os.File) error, dir func(string) error) {
	t.Helper()
	origFile, origDir := syncFile, syncDir
	t.Cleanup(func() { syncFile, syncDir = origFile, origDir })
	syncFile, syncDir = file, dir
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestOpenKeepsDataAtGivenPath(t *testing.T) {
	t.Setenv("MOZ_DATA_DIR", t.TempDir()) // Must not redirect an explicit path
	path := filepath.Join(t.TempDir(), "shop.bin")

	if err := openTestStore(t, path, true).Put("order-1", "apple"); err != nil {
		t.Fatal(err)
	}

	got, err := openTestStore(t, path, true).Get("order-1")
	if err != nil || got != "apple" {
		t.Errorf("after reopening, Get = %q, %v; want apple", got, err)
	}
}

func TestOpenRejectsUnusablePath(t *testing.T) {
	dir := t.TempDir()
	binaryFile := filepath.Join(dir, "converted.bin")
	if err := os.WriteFile(binaryFile, append(BinaryMagicNumber[:], 1, 2, 3), 0600); err != nil {
		t.Fatal(err)
	}
	tooLong := filepath.Join(dir, "toolong.log")
	if err := os.WriteFile(tooLong, []byte("k\t"+strings.Repeat("x", 1<<20)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	tests := []struct{ name, path string }{
		{"missing directory", filepath.Join(dir, "missing", "shop.log")},
		{"path is a directory", dir},
		{"binary format file", binaryFile},
		{"unreadable contents", tooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := Open(tt.path, noCompaction, StorageConfig{}); err == nil {
				t.Error("Open succeeded, want an error")
			}
		})
	}
	if got := readFile(t, binaryFile); got != "MOZB\x01\x02\x03" {
		t.Errorf("rejected file was modified: %q", got)
	}
}

func TestOpenRemovesIncompleteEntry(t *testing.T) {
	tests := []struct{ name, contents, want string }{
		{"empty", "", ""},
		{"complete", "a\t1\nb\t2\n", "a\t1\nb\t2\n"},
		{"torn last entry", "a\t1\nb\t{\"item\":", "a\t1\n"},
		{"only a torn entry", "a\t1", ""},
		{"torn entry longer than one read", "a\t1\nb\t" + strings.Repeat("x", 10000), "a\t1\n"},
		{"newline on a read boundary", "a\t1\n" + strings.Repeat("x", 4096), "a\t1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "shop.log")
			if err := os.WriteFile(path, []byte(tt.contents), 0600); err != nil {
				t.Fatal(err)
			}
			store := openTestStore(t, path, true)
			if got := readFile(t, path); got != tt.want {
				t.Fatalf("file = %q, want %q", got, tt.want)
			}
			if err := store.Put("next", "order"); err != nil {
				t.Fatal(err)
			}
			if got, err := openTestStore(t, path, true).Get("next"); err != nil || got != "order" {
				t.Errorf("entry written after repair: Get = %q, %v", got, err)
			}
		})
	}
}

func TestSyncWritesFlushesBeforeReturning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.log")
	var synced []string // File contents at each sync
	var dirs []string
	hookSync(t,
		func(f *os.File) error { synced = append(synced, readFile(t, f.Name())); return nil },
		func(dir string) error { dirs = append(dirs, dir); return nil })

	store := openTestStore(t, path, true)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Put("b", "2"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete("a"); err != nil {
		t.Fatal(err)
	}

	want := []string{"a\t1\n", "a\t1\nb\t2\n", "a\t1\nb\t2\na\t__DELETED__\n"}
	if strings.Join(synced, "|") != strings.Join(want, "|") {
		t.Errorf("contents at each sync = %q, want %q", synced, want)
	}
	if len(dirs) != 1 || dirs[0] != filepath.Dir(path) {
		t.Errorf("directory syncs = %q, want one for the new file", dirs)
	}
}

func TestWithoutSyncWritesNothingIsFlushed(t *testing.T) {
	syncs := 0
	hookSync(t,
		func(*os.File) error { syncs++; return nil },
		func(string) error { syncs++; return nil })

	store := openTestStore(t, filepath.Join(t.TempDir(), "shop.log"), false)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if syncs != 0 {
		t.Errorf("got %d syncs, want none", syncs)
	}
}

func TestFailedSyncIsReportedAndUndone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.log")
	store := openTestStore(t, path, true)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}

	diskError := errors.New("disk error")
	hookSync(t, func(*os.File) error { return diskError }, syncDir)
	if err := store.Put("b", "2"); !errors.Is(err, diskError) {
		t.Errorf("Put error = %v, want %v", err, diskError)
	}
	if err := store.Delete("a"); !errors.Is(err, diskError) || errors.Is(err, ErrKeyNotFound) {
		t.Errorf("Delete error = %v, want %v", err, diskError)
	}

	if _, err := store.Get("b"); !errors.Is(err, ErrKeyNotFound) {
		t.Errorf("Get(b) error = %v, want the failed write to be invisible", err)
	}
	if got, err := store.Get("a"); err != nil || got != "1" {
		t.Errorf("Get(a) = %q, %v; want the failed delete to have no effect", got, err)
	}
	if got := readFile(t, path); got != "a\t1\n" {
		t.Errorf("file = %q, want the failed writes undone", got)
	}
}

func TestCompactSyncsBeforeAndAfterRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.log")
	store := openTestStore(t, path, false) // Compaction must sync in every mode
	for _, value := range []string{"1", "2", "3"} {
		if err := store.Put("a", value); err != nil {
			t.Fatal(err)
		}
	}

	var steps []string
	hookSync(t,
		func(f *os.File) error {
			steps = append(steps, "file "+readFile(t, f.Name())+"old "+readFile(t, path))
			return nil
		},
		func(string) error { steps = append(steps, "dir "+readFile(t, path)); return nil })
	if err := store.Compact(); err != nil {
		t.Fatal(err)
	}

	want := []string{"file a\t3\nold a\t1\na\t2\na\t3\n", "dir a\t3\n"}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Errorf("steps = %q, want %q", steps, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Errorf("mode after compaction = %o, want 600", perm)
	}
}

func TestFailedCompactionKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.log")
	store := openTestStore(t, path, true)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}

	hookSync(t, func(*os.File) error { return errors.New("disk error") }, syncDir)
	if err := store.Compact(); err == nil {
		t.Error("Compact succeeded, want an error")
	}
	if got, err := store.Get("a"); err != nil || got != "1" {
		t.Errorf("Get(a) = %q, %v; want the data to survive", got, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temp file left behind: %v", err)
	}
}
