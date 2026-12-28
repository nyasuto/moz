package kvstore

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var noCompaction = CompactionConfig{Enabled: false}

func openTestStore(t *testing.T, path string, syncWrites bool) *KVStore {
	t.Helper()
	store, err := Open(path, noCompaction, StorageConfig{SyncWrites: syncWrites})
	if err != nil {
		t.Fatalf("Open(%s) failed: %v", path, err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// reopen closes the store and opens its file again, as after a restart.
func reopen(t *testing.T, store *KVStore) *KVStore {
	t.Helper()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return openTestStore(t, store.logFile, store.storageConfig.SyncWrites)
}

func writeFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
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
	path := filepath.Join(t.TempDir(), "store.bin")

	store := openTestStore(t, path, true)
	if err := store.Put("key-1", "apple"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, path); got != "key-1\tapple\n" {
		t.Errorf("file = %q", got)
	}

	got, err := reopen(t, store).Get("key-1")
	if err != nil || got != "apple" {
		t.Errorf("after reopening, Get = %q, %v; want apple", got, err)
	}
}

func TestOpenRejectsUnusablePath(t *testing.T) {
	dir := t.TempDir()
	dangling := filepath.Join(dir, "dangling.log")
	if err := os.Symlink(filepath.Join(dir, "missing.log"), dangling); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"missing directory":   filepath.Join(dir, "missing", "store.log"),
		"path is a directory": dir,
		"dangling link":       dangling,
		"device":              os.DevNull,
	} {
		if _, err := Open(path, noCompaction, StorageConfig{}); err == nil {
			t.Errorf("%s: Open succeeded, want an error", name)
		}
	}
}

func binaryLog(t *testing.T, key, value string) string {
	t.Helper()
	var log strings.Builder
	if _, err := NewBinaryEntry(BinaryOpPut, []byte(key), []byte(value)).WriteTo(&log); err != nil {
		t.Fatal(err)
	}
	return log.String()
}

// A mistyped path must not cost the operator the file that it points to.
func TestOpenLeavesOtherFilesAlone(t *testing.T) {
	tests := []struct{ name, contents string }{
		{"binary format", binaryLog(t, "key", "with\ttab\n")},
		{"one line without a newline", `{"name": "package"}`},
		{"old entry without a key", "a\t1\nPUT  x y\n"},
		{"indented JSON", "{\n\t\"name\": \"package\"\n}\n"},
		{"text after valid entries", "a\t1\nnot an entry\nb\t2\ntorn"},
		{"line too long to read", "a\t1\nk\t" + strings.Repeat("x", 1<<20) + "\n"},
		{"unfinished line too long to be an entry", "a\t1\nk\t" + strings.Repeat("x", 1<<20)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "file")
			writeFile(t, path, tt.contents)
			if _, err := Open(path, noCompaction, StorageConfig{}); err == nil {
				t.Error("Open succeeded, want an error")
			}
			if got := readFile(t, path); got != tt.contents {
				t.Errorf("file was changed from %d to %d bytes", len(tt.contents), len(got))
			}
		})
	}
}

func TestOpenSetsIncompleteEntryAside(t *testing.T) {
	complete := "a\t1\nPUT b 2\n\n"
	tests := []struct{ name, contents, want, aside string }{
		{"empty", "", "", ""},
		{"complete", complete, complete, ""},
		{"torn last entry", complete + "c\t{\"field\":", complete, "c\t{\"field\":\n"},
		{"torn key", complete + "c", complete, "c\n"},
		{"torn first entry", "a\t1", "", "a\t1\n"},
		{"key that starts like a binary file", "MOZB-12345678\t1\nc", "MOZB-12345678\t1\n", "c\n"},
		{"entries without a value from old versions", "a\t\nb\t \n", "a\t\nb\t \n", ""},
		{"torn long entry", complete + strings.Repeat("x", 10000), complete, strings.Repeat("x", 10000) + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "store.log")
			writeFile(t, path, tt.contents)
			store := openTestStore(t, path, true)
			if got := readFile(t, path); got != tt.want {
				t.Fatalf("file = %q, want %q", got, tt.want)
			}
			aside, err := os.ReadFile(path + ".incomplete")
			if string(aside) != tt.aside || (tt.aside == "") != os.IsNotExist(err) {
				t.Errorf("set aside %q, %v; want %q", aside, err, tt.aside)
			}

			if err := store.Put("next", "value"); err != nil {
				t.Fatal(err)
			}
			if got, err := reopen(t, store).Get("next"); err != nil || got != "value" {
				t.Errorf("entry written after repair: Get = %q, %v", got, err)
			}
		})
	}
}

func TestOpenKeepsEarlierIncompleteEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
	for _, contents := range []string{"a\t1\nb\tfirst", "a\t1\nb\tsecond"} {
		writeFile(t, path, contents)
		if err := openTestStore(t, path, true).Close(); err != nil {
			t.Fatal(err)
		}
	}
	if got := readFile(t, path+".incomplete"); got != "b\tfirst\nb\tsecond\n" {
		t.Errorf("set aside %q", got)
	}
}

// The entry must be safe in its new place before it is removed from the old one.
func TestOpenSyncsRepairInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
	writeFile(t, path, "a\t1\nb\t2")
	var steps []string
	hookSync(t,
		func(f *os.File) error {
			steps = append(steps, filepath.Base(f.Name())+" with "+readFile(t, path))
			return nil
		},
		func(string) error { steps = append(steps, "dir with "+readFile(t, path)); return nil })

	openTestStore(t, path, true)
	want := []string{"store.log.incomplete with a\t1\nb\t2", "dir with a\t1\nb\t2", "store.log with a\t1\n"}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Errorf("syncs = %q, want %q", steps, want)
	}
}

func TestFilesNextToDataDoNotFollowLinks(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other")
	writeFile(t, other, "other")
	path := filepath.Join(dir, "store.log")
	for _, suffix := range []string{".tmp", ".incomplete"} {
		if err := os.Symlink(other, path+suffix); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(t, path, "a\t1\n")
	store := openTestStore(t, path, true)
	if err := store.Compact(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, "a\t1\ntorn")
	if _, err := Open(path, noCompaction, StorageConfig{}); err == nil {
		t.Error("Open succeeded although the incomplete entry cannot be set aside")
	}

	if got := readFile(t, path); got != "a\t1\ntorn" {
		t.Errorf("data file = %q", got)
	}
	if got := readFile(t, other); got != "other" {
		t.Errorf("linked file = %q", got)
	}
}

func TestOpenRefusesFileInUse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.log")
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, path, true)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := store.Compact(); err != nil { // Replaces the file, but not the lock
		t.Fatal(err)
	}
	inProgress := "a\t1\nb\t2 and mor"
	writeFile(t, path, inProgress)

	for _, name := range []string{path, link} {
		if _, err := Open(name, noCompaction, StorageConfig{}); !errors.Is(err, ErrInUse) {
			t.Errorf("Open(%s) error = %v, want ErrInUse", name, err)
		}
	}
	if got := readFile(t, path); got != inProgress {
		t.Errorf("file in use was changed to %q", got)
	}
	reopen(t, store)
}

func TestSyncWritesFlushesBeforeReturning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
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

	store := openTestStore(t, filepath.Join(t.TempDir(), "store.log"), false)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if syncs != 0 {
		t.Errorf("got %d syncs, want none", syncs)
	}
}

func TestFailedSyncIsReportedAndUndone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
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
	path := filepath.Join(t.TempDir(), "store.log")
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
}

func TestCompactKeepsLinkAndMode(t *testing.T) {
	target := filepath.Join(t.TempDir(), "store.log")
	writeFile(t, target, "a\t1\na\t2\n")
	if err := os.Chmod(target, 0666); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}

	if err := openTestStore(t, link, true).Compact(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, target); got != "a\t2\n" {
		t.Errorf("linked file = %q, want it compacted", got)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0666 {
		t.Errorf("mode after compaction = %o, want 666", perm)
	}
}

// Until the directory is synced, a power cut can bring the old file back, and
// with it lose every entry written to the new one.
func TestDirectorySyncIsRetriedAfterCompaction(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "store.log"), true)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}

	diskError := errors.New("disk error")
	dirError := diskError
	dirSyncs := 0
	hookSync(t, syncFile, func(string) error { dirSyncs++; return dirError })
	if err := store.Compact(); !errors.Is(err, diskError) {
		t.Fatalf("Compact error = %v, want %v", err, diskError)
	}
	if err := store.Put("b", "2"); !errors.Is(err, diskError) {
		t.Errorf("Put error = %v, want %v while the directory cannot be synced", err, diskError)
	}
	dirError = nil
	if err := store.Put("c", "3"); err != nil {
		t.Fatal(err)
	}
	dirSyncs = 0
	if err := store.Put("d", "4"); err != nil || dirSyncs != 0 {
		t.Errorf("Put = %v with %d directory syncs, want none once it is synced", err, dirSyncs)
	}
}

func TestFailedCompactionKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.log")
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

// The first to open a new file creates it while the others look for it.
func TestOpenNewFileAtTheSameTime(t *testing.T) {
	dir := t.TempDir()
	for round := range 200 {
		path := filepath.Join(dir, strconv.Itoa(round))
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				store, err := Open(path, DefaultCompactionConfig(), StorageConfig{Format: "text"})
				if err == nil {
					err = store.Close()
				}
				if err != nil && !errors.Is(err, ErrInUse) {
					t.Error(err)
				}
			})
		}
		wg.Wait()
	}
}
