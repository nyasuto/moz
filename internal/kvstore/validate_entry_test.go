package kvstore

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutAcceptsOnlyWhatCanBeReadBack(t *testing.T) {
	const key = "key"
	longest := strings.Repeat("x", MaxEntrySize-len(key)-len("\t\n"))
	longestKey := strings.Repeat("k", MaxEntrySize-len("\t__DELETED__\n"))

	tests := []struct {
		name, key, value string
		valid            bool
	}{
		{"plain", key, "apple", true},
		{"tab in value", key, "apple\tpear", true},
		{"escaped newline", key, `{"note":"a\nb"}`, true},
		{"longest value", key, longest, true},
		{"one byte too long", key, longest + "x", false},
		{"newline in value", key, "apple\npear", false},
		{"trailing newline", key, "apple\n", false},
		{"newline in key", "a\nb", "apple", false},
		{"tab in key", "a\tb", "apple", false},
		{"longest key that can be deleted", longestKey, "apple", true},
		{"key too long to delete", longestKey + "k", "apple", false},
		{"spaces inside", "a b ", " \tapple  pear", true},
		{"other line breaks inside", "a\rb", "apple\r\u2028pear", true},
		{"empty value", key, "", false},
		{"blank value", key, " \t ", false},
		{"trailing space", key, "apple ", false},
		{"trailing carriage return", key, "apple\r", false},
		{"trailing full-width space", key, "apple\u3000", false},
		{"deletion marker", key, "__DELETED__", false},
		{"deletion marker and space", key, "__DELETED__ ", false},
		{"key that starts like a binary file", "MOZB12345678\x01", "apple", true},
		{"text containing the marker", key, "not __DELETED__", true},
		{"empty key", "", "apple", false},
		{"leading space in key", " key", "apple", false},
		{"key that looks like an old put", "PUT key apple", "", false},
		{"key that looks like an old delete", "DEL key", " ", false},
		{"key starting with an old command", "DEL key", "apple", true},
	}
	puts := map[string]func(*KVStore, string, string) error{
		"Put": (*KVStore).Put,
		"PutIfAbsent": func(kv *KVStore, key, value string) error {
			_, _, err := kv.PutIfAbsent(key, value)
			return err
		},
	}
	for putName, put := range puts {
		for _, tt := range tests {
			t.Run(putName+"/"+tt.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "store.log")
				store := openTestStore(t, path, false)
				err := put(store, tt.key, tt.value)
				if !tt.valid {
					if !errors.Is(err, ErrInvalidEntry) {
						t.Errorf("error = %v, want ErrInvalidEntry", err)
					}
					if got := readFile(t, path); got != "" {
						t.Errorf("rejected entry was written: %q", got)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				store = reopen(t, store)
				if got, err := store.Get(tt.key); err != nil || got != tt.value {
					t.Errorf("after reopening: %d bytes, %v; want %d bytes", len(got), err, len(tt.value))
				}
				if err := store.Delete(tt.key); err != nil {
					t.Fatal(err)
				}
				if _, err := reopen(t, store).Get(tt.key); !errors.Is(err, ErrKeyNotFound) {
					t.Errorf("after deleting and reopening: error = %v, want ErrKeyNotFound", err)
				}
			})
		}
	}
}

func TestAsyncPutRejectsInvalidEntryBeforeAcknowledging(t *testing.T) {
	t.Setenv("MOZ_DATA_DIR", t.TempDir())
	config := DefaultAsyncConfig()
	config.WALConfig.DataDir = t.TempDir()
	store, err := NewAsyncKVStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	result := store.AsyncPut("key", "apple\npear")
	if err := result.Wait(); !errors.Is(err, ErrInvalidEntry) {
		t.Errorf("error = %v, want ErrInvalidEntry", err)
	}
}

func TestAsyncPutIfAbsentIsRefused(t *testing.T) {
	t.Setenv("MOZ_DATA_DIR", t.TempDir())
	config := DefaultAsyncConfig()
	config.WALConfig.DataDir = t.TempDir()
	store, err := NewAsyncKVStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.AsyncPut("key", "first").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, created, err := store.PutIfAbsent("key", "second"); err == nil || created {
		t.Errorf("created = %v, error = %v; want an error, as pending writes are not checked", created, err)
	}
}
