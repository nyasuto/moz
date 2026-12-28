package kvstore

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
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

// ErrReadOnly is wrapped by the errors for changing a store that was made with
// StorageConfig.ReadOnly.
var ErrReadOnly = errors.New("store is read-only")

// ErrInUse is wrapped by Open when another store has the file open.
var ErrInUse = errors.New("data file is in use by another process")

// Open opens the text format store kept in the file at path, creating the file
// if needed. The caller must Close the store. Use it, and not NewWithConfig,
// wherever a stored entry must not be lost. Unlike NewWithConfig it
//   - ignores MOZ_DATA_DIR and the file names in storageConfig,
//   - requires the directory to exist, so that a mistyped path is not taken for
//     a new, empty store,
//   - refuses a file that is not a text format store, without changing it,
//   - sets aside an entry that was only partly written before a crash, which
//     would swallow the next entry, and
//   - keeps other processes from opening the same file with Open.
//
// The last point does not cover stores made by NewWithConfig or the shell version.
// While a store is open they must not write to its file: the store does not see
// their entries, and drops them when it compacts.
func Open(path string, compactionConfig CompactionConfig, storageConfig StorageConfig) (kv *KVStore, err error) {
	if storageConfig.Format == "binary" {
		return nil, fmt.Errorf("binary format is not supported: %s", path)
	}
	path, err = resolveDataFile(path)
	if err != nil {
		return nil, err
	}

	// Nothing may touch the data file before this: it may be in use
	lock, err := lockDataFile(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = lock.Close()
		}
	}()

	if err := prepareLogFile(path); err != nil {
		return nil, err
	}
	kv, err = newStore(path, compactionConfig, storageConfig)
	if err != nil {
		return nil, err
	}
	if err := kv.loadMemoryMap(); err != nil {
		return nil, fmt.Errorf("failed to load %s: %w", path, err)
	}
	kv.lock = lock
	return kv, nil
}

// resolveDataFile checks path without changing anything on disk and follows
// symbolic links. Compaction renames a new file over the data file, which would
// otherwise replace a link instead of the file it points to.
func resolveDataFile(path string) (string, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		// Anything but a link has just been created by another process
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("data file is a link to a missing file: %s", path)
		}
		if _, err := os.Stat(filepath.Dir(path)); err != nil {
			return "", fmt.Errorf("failed to find data directory: %w", err)
		}
		return path, nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to check data file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("data file is not a regular file: %s", path)
	}
	return filepath.EvalSymlinks(path)
}

// lockDataFile locks the data file at path until the returned file is closed.
// The lock is on a separate file, which stays behind, because compaction
// replaces the data file.
func lockDataFile(path string) (*os.File, error) {
	file, err := openLockFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open lock file: %w", err)
	}
	if err := tryLock(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("failed to lock %s: %w", path, err)
	}
	return file, nil
}

// openLockFile opens the lock file of the data file at path. Whoever can write to
// the data file must be able to lock it, so its access follows the data file's.
func openLockFile(path string) (*os.File, error) {
	file, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 - derived from the data file path
	if err != nil {
		return nil, err
	}
	// The owner can always write, or a data file that was read-only for a while
	// would leave a lock file that nobody can open any more
	_ = copyAccess(file, path, 0600) // Fails if the lock file belongs to another user
	return file, nil
}

// copyAccess gives file the permissions of the file at path, if that exists, plus
// those in extra, and its owner and group as far as this process may do that. It
// never lets a group in that has no access to the file at path.
func copyAccess(file *os.File, path string, extra os.FileMode) error {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	perm := info.Mode().Perm()
	if !copyOwner(file, info) {
		perm &^= 0070
	}
	return file.Chmod(perm | extra) // Unlike the mode of OpenFile, not subject to the umask
}

// prepareLogFile creates the file at path if needed, checks that it is a text
// log, and moves an entry that was only partly written when the machine or
// process stopped to a separate file. Such an entry was never reported as
// stored. It is kept all the same, because it can also be a complete entry that
// someone added with an editor.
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
	if isBinaryLog(file, info.Size()) {
		return fmt.Errorf("%s is in binary format, convert it to text first", path)
	}

	end, incomplete, err := checkEntries(file)
	if err != nil {
		return fmt.Errorf("%s was left unchanged: %w", path, err)
	}
	if len(incomplete) == 0 {
		return nil
	}

	aside := path + ".incomplete"
	log.Printf("Warning: moving an incomplete entry (%d bytes) from the end of %s to %s", len(incomplete), path, aside)
	if info, err := os.Lstat(aside); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("failed to set incomplete entry aside: not a regular file: %s", aside)
	}
	asideFile, err := os.OpenFile(aside, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600) // #nosec G304 - derived from the data file path
	if err != nil {
		return fmt.Errorf("failed to set incomplete entry aside: %w", err)
	}
	if err := writeAndClose(asideFile, append(incomplete, '\n')); err != nil {
		return fmt.Errorf("failed to set incomplete entry aside: %w", err)
	}
	if err := syncDir(filepath.Dir(aside)); err != nil {
		return fmt.Errorf("failed to sync data directory: %w", err)
	}
	if err := file.Truncate(end); err != nil {
		return fmt.Errorf("failed to remove incomplete entry: %w", err)
	}
	if err := syncFile(file); err != nil {
		return fmt.Errorf("failed to sync data file: %w", err)
	}
	return nil
}

// isBinaryLog reports whether the file starts with a complete binary entry. The
// magic number alone does not tell, because a text key can start with it too.
func isBinaryLog(file io.ReaderAt, size int64) bool {
	header := make([]byte, BinaryMagicSize+BinaryHeaderSize)
	if _, err := file.ReadAt(header, 0); err != nil || !bytes.HasPrefix(header, BinaryMagicNumber[:]) {
		return false
	}
	// Do not make room for the huge entry that text would seem to announce
	valueLength := int64(binary.LittleEndian.Uint32(header[BinaryMagicSize+8+1+2:]))
	if valueLength > size {
		return false
	}
	_, err := ReadBinaryEntry(io.NewSectionReader(file, 0, size))
	return err == nil
}

// checkEntries reads a text log and returns the offset after its last complete
// line, and what follows it. It fails on a line that moz cannot have written.
// The reader skips such lines, so the next compaction would delete them.
func checkEntries(file io.Reader) (end int64, incomplete []byte, err error) {
	reader := bufio.NewReaderSize(file, MaxEntrySize)
	for number := 1; ; number++ {
		line, err := reader.ReadSlice('\n')
		switch {
		case err == io.EOF && number == 1 && len(line) > 0 && !looksLikeEntry(line):
			return 0, nil, errors.New("it is not a moz text file")
		case err == io.EOF:
			return end, line, nil
		case errors.Is(err, bufio.ErrBufferFull):
			return 0, nil, fmt.Errorf("line %d is longer than %d bytes", number, MaxEntrySize)
		case err != nil:
			return 0, nil, fmt.Errorf("failed to read it: %w", err)
		case !looksLikeEntry(line):
			return 0, nil, fmt.Errorf("line %d is not a moz entry; correct or delete it if this is a moz text file", number)
		}
		end += int64(len(line))
	}
}

// looksLikeEntry reports whether moz can have written the line, which may be cut
// off. Any line with a tab passes, even one that the reader skips: earlier
// versions and the shell version write "key\t" for an empty value.
func looksLikeEntry(line []byte) bool {
	if bytes.Contains(line, []byte("\t")) || len(bytes.TrimSpace(line)) == 0 {
		return true
	}
	_, err := parseEntry(string(line))
	return err == nil
}

// appendEntry appends one entry to the log file and returns its offset. With
// SyncWrites it returns only after the entry has reached the disk. On failure
// the file is cut back to its previous size, so that a failed write neither
// reappears after a restart nor damages the next entry.
// The caller must hold kv.mu.
func (kv *KVStore) appendEntry(entry string) (int64, error) {
	if kv.storageConfig.ReadOnly {
		return 0, ErrReadOnly
	}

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

	if err := kv.writeEntry(file, entry); err != nil {
		if truncErr := file.Truncate(offset); truncErr != nil {
			return 0, fmt.Errorf("%w (and failed to undo the write: %v)", err, truncErr)
		}
		return 0, err
	}
	return offset, nil
}

func (kv *KVStore) writeEntry(file *os.File, entry string) error {
	if _, err := file.WriteString(entry); err != nil {
		return fmt.Errorf("failed to write to log: %w", err)
	}
	if !kv.storageConfig.SyncWrites {
		return nil
	}
	if err := syncFile(file); err != nil {
		return fmt.Errorf("failed to sync log file: %w", err)
	}
	return kv.syncLogDir()
}

// syncLogDir makes the log file's directory entry durable, unless it already is.
// Without that, a power cut can lose a new file, or bring back the file that
// compaction replaced.
// The caller must hold kv.mu.
func (kv *KVStore) syncLogDir() error {
	if kv.dirSynced {
		return nil
	}
	if err := syncDir(filepath.Dir(kv.logFile)); err != nil {
		return fmt.Errorf("failed to sync data directory: %w", err)
	}
	kv.dirSynced = true
	return nil
}

// replaceLogFile atomically replaces the log file with the given entries. It
// always syncs, whatever SyncWrites says: the old file is discarded, so a lost
// write here would lose the whole store and not just the latest entries.
// The caller must hold kv.mu.
func (kv *KVStore) replaceLogFile(entries []byte) error {
	if kv.storageConfig.ReadOnly {
		return ErrReadOnly
	}
	kv.dirSynced = false
	if err := replaceFile(kv.logFile, entries); err != nil {
		return err
	}
	return kv.syncLogDir()
}

// replaceFile atomically replaces the file at path, or creates it. If it fails,
// the old file is unchanged. The caller must hold the file's lock, and sync the
// directory afterwards.
func replaceFile(path string, data []byte) error {
	tempFile := path + ".tmp"
	if err := writeTempFile(tempFile, path, data); err != nil {
		_ = os.Remove(tempFile) // Best effort cleanup
		return fmt.Errorf("failed to write temp file: %w", err)
	}
	if err := os.Rename(tempFile, path); err != nil {
		_ = os.Remove(tempFile) // Best effort cleanup
		return fmt.Errorf("failed to replace %s: %w", path, err)
	}
	return nil
}

// writeTempFile creates the file at path, to replace target. It overwrites what
// an attempt that was cut off left there, and does not follow a link.
func writeTempFile(path, target string, data []byte) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) // #nosec G304 - derived from the data file path
	if err != nil {
		return err
	}
	if err := copyAccess(file, target, 0); err != nil {
		_ = file.Close()
		return err
	}
	return writeAndClose(file, data)
}

// writeAndClose writes data to file, flushes it to disk and closes the file.
func writeAndClose(file *os.File, data []byte) error {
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
