package kvstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func openPartitioned(t *testing.T, config PartitionConfig) *PartitionedKVStore {
	t.Helper()
	store, err := NewPartitionedKVStore(config)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// wantValues reads through a new store, so that only what is on disk counts.
func wantValues(t *testing.T, config PartitionConfig, want map[string]string) {
	t.Helper()
	store := openPartitioned(t, config)
	defer func() { _ = store.Close() }()
	for key, value := range want {
		if got, err := store.Get(key); err != nil || got != value {
			t.Errorf("Get(%s) = %q, %v; want %q", key, got, err, value)
		}
	}
}

func TestPartitionedStore_DeletingMissingKeyKeepsLaterWrites(t *testing.T) {
	config := PartitionConfig{NumPartitions: 1, DataDir: t.TempDir(), BatchSize: 100, FlushInterval: time.Hour}
	store := openPartitioned(t, config)
	if err := errors.Join(store.Delete("missing"), store.Put("a", "1"), store.Close()); err != nil {
		t.Fatal(err)
	}
	wantValues(t, config, map[string]string{"a": "1"})
}

func TestPartitionedStore_FailedFlushKeepsEntries(t *testing.T) {
	config := PartitionConfig{NumPartitions: 2, DataDir: t.TempDir(), BatchSize: 100, FlushInterval: time.Hour}
	store := openPartitioned(t, config)
	want := make(map[string]string)
	for i := range 20 { // Some in each partition
		key := "key-" + strconv.Itoa(i)
		want[key] = "value"
		if err := store.Put(key, "value"); err != nil {
			t.Fatal(err)
		}
	}

	broken := filepath.Join(config.DataDir, "partition_0")
	if err := os.Rename(broken, broken+".away"); err != nil {
		t.Fatal(err)
	}
	if err := store.FlushAll(); err == nil {
		t.Error("FlushAll succeeded without a directory to write to")
	}
	for key := range want {
		if _, err := store.Get(key); err != nil {
			t.Errorf("after the failure: %v", err)
		}
	}
	if len(store.partitions[1].batchBuffer) != 0 {
		t.Error("the other partition was not flushed")
	}

	if err := os.Rename(broken+".away", broken); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	wantValues(t, config, want)
}

func TestPartitionedStore_CloseReportsFailure(t *testing.T) {
	config := PartitionConfig{NumPartitions: 1, DataDir: t.TempDir(), BatchSize: 100, FlushInterval: time.Hour}
	store := openPartitioned(t, config)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(config.DataDir, "partition_0")); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err == nil {
		t.Error("Close succeeded although the entry could not be stored")
	}
}

// Small batches and a short interval make flushes of the same keys overlap.
func TestPartitionedStore_ConcurrentFlushesKeepOrder(t *testing.T) {
	config := PartitionConfig{NumPartitions: 1, DataDir: t.TempDir(), BatchSize: 3, FlushInterval: time.Millisecond}
	store := openPartitioned(t, config)
	const writers, writes = 8, 200
	want := make(map[string]string)
	var wg sync.WaitGroup
	for writer := range writers {
		key := fmt.Sprintf("key-%d", writer)
		want[key] = strconv.Itoa(writes - 1)
		wg.Go(func() {
			for i := range writes {
				if err := store.Put(key, strconv.Itoa(i)); err != nil {
					t.Error(err)
					return
				}
				if got, err := store.Get(key); err != nil || got != strconv.Itoa(i) {
					t.Errorf("Get(%s) = %q, %v right after Put(%d)", key, got, err, i)
					return
				}
			}
		})
	}
	wg.Wait()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	wantValues(t, config, want)
}

// Whoever reads during a flush must not find an entry in neither place.
func TestPartitionedStore_EntriesStayInBufferDuringFlush(t *testing.T) {
	config := PartitionConfig{NumPartitions: 1, DataDir: t.TempDir(), BatchSize: 100, FlushInterval: time.Hour}
	store := openPartitioned(t, config)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}
	partition := store.partitions[0]
	opened := partition.lastFlush

	partition.store.mu.Lock() // Stops the flush at its first write
	flushed := make(chan error, 1)
	go func() { flushed <- store.FlushAll() }()
	started, buffered := false, 0
	for deadline := time.Now().Add(10 * time.Second); !started && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		partition.bufferMutex.Lock()
		started, buffered = partition.lastFlush != opened, len(partition.batchBuffer)
		partition.bufferMutex.Unlock()
	}
	partition.store.mu.Unlock()

	if !started || buffered != 1 {
		t.Errorf("flush started = %v with %d entries in the buffer, want 1", started, buffered)
	}
	if err := errors.Join(<-flushed, store.Close()); err != nil {
		t.Fatal(err)
	}
	wantValues(t, config, map[string]string{"a": "1"})
}

func TestPartitionedStore_ReadOnly(t *testing.T) {
	config := PartitionConfig{NumPartitions: 1, DataDir: t.TempDir(), BatchSize: 100, FlushInterval: time.Hour, ReadOnly: true}
	store := openPartitioned(t, config)
	for name, err := range map[string]error{"Put": store.Put("a", "1"), "Delete": store.Delete("a")} {
		if !errors.Is(err, ErrReadOnly) {
			t.Errorf("%s = %v, want ErrReadOnly", name, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Error(err)
	}
}

func TestPartitionedStore_LocksItsFiles(t *testing.T) {
	config := PartitionConfig{NumPartitions: 2, DataDir: t.TempDir(), BatchSize: 1, FlushInterval: time.Hour}
	store := openPartitioned(t, config)
	if err := store.Put("a", "1"); err != nil {
		t.Fatal(err)
	}

	if _, err := NewPartitionedKVStore(config); !errors.Is(err, ErrInUse) {
		t.Errorf("second store: %v, want ErrInUse", err)
	}
	reading := config
	reading.ReadOnly = true
	wantValues(t, reading, map[string]string{"a": "1"})

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// A store that cannot open its last partition must let go of the others
	last, err := Open(filepath.Join(config.DataDir, "partition_1", "moz_p1.log"), DefaultCompactionConfig(), StorageConfig{Format: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPartitionedKVStore(config); !errors.Is(err, ErrInUse) {
		t.Errorf("store with a partition in use: %v, want ErrInUse", err)
	}
	if err := last.Close(); err != nil {
		t.Fatal(err)
	}
	wantValues(t, config, map[string]string{"a": "1"})
}
