package kvstore

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
)

// Indirections over the sync system calls so that tests can observe them and
// inject failures.
var (
	syncFile = func(f *os.File) error { return f.Sync() }
	syncDir  = fsyncDir
)

// fsyncDir flushes a directory, making file creations and renames in it durable.
func fsyncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // Directories cannot be synced on Windows
	}

	d, err := os.Open(dir) // #nosec G304 - directory of the configured data file
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

// Open opens the text format store kept in the file at path, creating the file
// if needed. Unlike NewWithConfig it ignores MOZ_DATA_DIR and the file names in
// storageConfig, and it reports an unusable path or unreadable data right away
// instead of on first use. The directory must already exist, so that a mistyped
// path is not taken for a new, empty store.
func Open(path string, compactionConfig CompactionConfig, storageConfig StorageConfig) (*KVStore, error) {
	if storageConfig.Format == "binary" {
		return nil, fmt.Errorf("binary format is not supported: %s", path)
	}
	if err := prepareLogFile(path); err != nil {
		return nil, err
	}

	kv, err := newStore(path, compactionConfig, storageConfig)
	if err != nil {
		return nil, err
	}
	if err := kv.loadMemoryMap(); err != nil {
		return nil, fmt.Errorf("failed to load %s: %w", path, err)
	}
	return kv, nil
}

// prepareLogFile checks that path can be used as a text log and removes an
// entry that was only partly written when the machine or process stopped. Such
// an entry was never reported as stored, and left in place it would swallow the
// next entry appended after it.
func prepareLogFile(path string) (err error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 - path chosen by the operator
	if err != nil {
		return fmt.Errorf("failed to open data file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("failed to close data file: %w", closeErr)
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("failed to check data file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("data file is not a regular file: %s", path)
	}

	magic := make([]byte, BinaryMagicSize)
	if _, err := file.ReadAt(magic, 0); err != nil && err != io.EOF {
		return fmt.Errorf("failed to read data file: %w", err)
	}
	if bytes.Equal(magic, BinaryMagicNumber[:]) {
		return fmt.Errorf("data file is in binary format, convert it to text first: %s", path)
	}

	end, err := lastEntryEnd(file, info.Size())
	if err != nil {
		return fmt.Errorf("failed to read data file: %w", err)
	}
	if end == info.Size() {
		return nil
	}

	log.Printf("Warning: removing an incomplete entry (%d bytes) from the end of %s", info.Size()-end, path)
	if err := file.Truncate(end); err != nil {
		return fmt.Errorf("failed to remove incomplete entry: %w", err)
	}
	if err := syncFile(file); err != nil {
		return fmt.Errorf("failed to sync data file: %w", err)
	}
	return nil
}

// lastEntryEnd returns the offset just after the last newline, or 0 if the file
// has none.
func lastEntryEnd(file io.ReaderAt, size int64) (int64, error) {
	buf := make([]byte, 4096)
	for end := size; end > 0; {
		start := max(end-int64(len(buf)), 0)
		chunk := buf[:end-start]
		if _, err := file.ReadAt(chunk, start); err != nil && err != io.EOF {
			return 0, err
		}
		if i := bytes.LastIndexByte(chunk, '\n'); i >= 0 {
			return start + int64(i) + 1, nil
		}
		end = start
	}
	return 0, nil
}

// appendEntry appends one entry to the log file and returns its offset. With
// SyncWrites it returns only after the entry has reached the disk. On failure
// the file is cut back to its previous size, so that a failed write neither
// reappears after a restart nor damages the next entry.
// The caller must hold kv.mu.
func (kv *KVStore) appendEntry(entry string) (int64, error) {
	file, err := os.OpenFile(kv.logFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return 0, fmt.Errorf("failed to open log file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			// Log close error but don't override main error
			fmt.Printf("Warning: failed to close file: %v\n", closeErr)
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return 0, fmt.Errorf("failed to check log file: %w", err)
	}
	offset := info.Size()

	if err := kv.writeEntry(file, entry, offset == 0); err != nil {
		if truncErr := file.Truncate(offset); truncErr != nil {
			return 0, fmt.Errorf("%w (and failed to undo the write: %v)", err, truncErr)
		}
		return 0, err
	}
	return offset, nil
}

func (kv *KVStore) writeEntry(file *os.File, entry string, firstEntry bool) error {
	if _, err := file.WriteString(entry); err != nil {
		return fmt.Errorf("failed to write to log: %w", err)
	}
	if !kv.storageConfig.SyncWrites {
		return nil
	}
	if err := syncFile(file); err != nil {
		return fmt.Errorf("failed to sync log file: %w", err)
	}
	if firstEntry {
		// The file itself may be new, so its directory entry must be durable too
		if err := syncDir(filepath.Dir(kv.logFile)); err != nil {
			return fmt.Errorf("failed to sync data directory: %w", err)
		}
	}
	return nil
}

// replaceLogFile atomically replaces the log file with the given entries. It
// always syncs, whatever SyncWrites says: the old file is discarded, so a lost
// write here would lose the whole store and not just the latest entries.
// The caller must hold kv.mu.
func (kv *KVStore) replaceLogFile(entries []byte) error {
	tempFile := kv.logFile + ".tmp"
	if err := writeSynced(tempFile, entries); err != nil {
		_ = os.Remove(tempFile) // Best effort cleanup
		return fmt.Errorf("failed to write temp file: %w", err)
	}
	if err := os.Rename(tempFile, kv.logFile); err != nil {
		_ = os.Remove(tempFile) // Best effort cleanup
		return fmt.Errorf("failed to replace log file: %w", err)
	}
	if err := syncDir(filepath.Dir(kv.logFile)); err != nil {
		return fmt.Errorf("failed to sync data directory: %w", err)
	}
	return nil
}

func writeSynced(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600) // #nosec G304 - derived from the data file path
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := syncFile(file); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
