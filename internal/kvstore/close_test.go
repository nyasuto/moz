package kvstore

import (
	"testing"
	"time"
)

// Close must wait for the compactions that the final flush started. They would
// otherwise go on writing after the caller has moved on to the files.
func TestCloseWaitsForCompaction(t *testing.T) {
	t.Setenv("MOZ_DATA_DIR", t.TempDir())
	single := New()

	partitioned, err := NewPartitionedKVStore(PartitionConfig{
		NumPartitions: 2, DataDir: t.TempDir(), BatchSize: 1000, FlushInterval: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}

	config := DefaultAsyncConfig()
	config.WALConfig.DataDir = t.TempDir()
	async, err := NewAsyncKVStore(config)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		compacting *KVStore
		close      func() error
	}{
		{"KVStore", single, single.Close},
		{"PartitionedKVStore", partitioned.partitions[1].store, partitioned.Close},
		{"AsyncKVStore", async.KVStore, async.Close},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			compacted := make(chan struct{})
			tt.compacting.background.Go(func() {
				time.Sleep(200 * time.Millisecond)
				close(compacted)
			})
			if err := tt.close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-compacted:
			default:
				t.Error("Close returned during a compaction")
			}
		})
	}
}
