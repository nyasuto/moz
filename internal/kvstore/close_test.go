package kvstore

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

// Close must wait for the compactions that the final flush starts. They would
// otherwise go on writing after the caller has moved on to the files.
func TestCloseWaitsForCompaction(t *testing.T) {
	// Every write asks for a compaction, so one runs when Close is called
	always := CompactionConfig{Enabled: true, MaxOperations: 1, MaxFileSize: DefaultMaxFileSize, CompactionRatio: 1}
	const entries = 200

	tests := []struct {
		name string
		// open returns a function that writes without flushing, Close, and the
		// stores that compact
		open func(t *testing.T) (put func(key, value string) error, closeStore func() error, stores []*KVStore)
	}{
		{"KVStore", func(t *testing.T) (func(string, string) error, func() error, []*KVStore) {
			t.Setenv("MOZ_DATA_DIR", t.TempDir())
			store := New()
			store.SetCompactionConfig(always)
			return store.Put, store.Close, []*KVStore{store}
		}},
		{"PartitionedKVStore", func(t *testing.T) (func(string, string) error, func() error, []*KVStore) {
			store, err := NewPartitionedKVStore(PartitionConfig{
				NumPartitions: 2, DataDir: t.TempDir(), BatchSize: 2 * entries, FlushInterval: time.Hour,
			})
			if err != nil {
				t.Fatal(err)
			}
			var stores []*KVStore
			for _, partition := range store.partitions {
				partition.store.SetCompactionConfig(always)
				stores = append(stores, partition.store)
			}
			return store.Put, store.Close, stores
		}},
		{"AsyncKVStore", func(t *testing.T) (func(string, string) error, func() error, []*KVStore) {
			t.Setenv("MOZ_DATA_DIR", t.TempDir())
			config := DefaultAsyncConfig()
			config.WALConfig.DataDir = t.TempDir()
			config.FlushInterval = time.Hour
			store, err := NewAsyncKVStore(config)
			if err != nil {
				t.Fatal(err)
			}
			store.SetCompactionConfig(always) // Off by default
			put := func(key, value string) error { return store.AsyncPut(key, value).Wait() }
			return put, store.Close, []*KVStore{store.KVStore}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			put, closeStore, stores := tt.open(t)
			for i := range entries {
				if err := put(fmt.Sprintf("key-%d", i), "value"); err != nil {
					t.Fatal(err)
				}
			}
			err := closeStore()

			for i, store := range stores {
				store.compactionMu.Lock()
				if store.isCompacting {
					err = errors.Join(err, fmt.Errorf("store %d is still compacting after Close", i))
				}
				store.compactionMu.Unlock()
				if store.operationCount == 0 && store.lastCompaction == 0 {
					err = errors.Join(err, fmt.Errorf("store %d never compacted", i))
				}
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
}
