package kvstore

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// MaxEntrySize is the longest line in bytes that the reader accepts, including
// the tab and the newline. The limit on request bodies in internal/api follows it.
const MaxEntrySize = 64 * 1024

// deletionMarker is the value that marks a key as deleted.
const deletionMarker = "__DELETED__"

// LogEntry represents a single entry in the moz.log file
type LogEntry struct {
	Key   string
	Value string
}

// LogReader provides functionality to read and parse moz.log files
type LogReader struct {
	filename string
	pools    *MemoryPools
}

// NewLogReader creates a new LogReader for the specified file
func NewLogReader(filename string) *LogReader {
	return &LogReader{
		filename: filename,
		pools:    NewMemoryPools(DefaultMemoryPoolConfig()),
	}
}

// NewLogReaderWithPools creates a new LogReader with existing memory pools
func NewLogReaderWithPools(filename string, pools *MemoryPools) *LogReader {
	return &LogReader{
		filename: filename,
		pools:    pools,
	}
}

// logState is what the lines of a log file add up to. It also counts them, so
// that a store can decide about compaction without reading the file again.
type logState struct {
	values    map[string]string
	liveBytes int64 // Size of the log file if it were compacted now
	lines     int   // Entries in the log file, including deletions
	deletions int
}

func newLogState(capacity int) *logState {
	return &logState{values: make(map[string]string, capacity)}
}

// apply adds the next entry of the log file. It must be called exactly once for
// each entry.
func (s *logState) apply(key, value string) {
	if old, exists := s.values[key]; exists {
		s.liveBytes -= entrySize(key, old)
	}
	s.lines++
	if IsDeleted(value) {
		s.deletions++
		delete(s.values, key)
		return
	}
	s.values[key] = value
	s.liveBytes += entrySize(key, value)
}

// deletedRatio returns the share of the log file's entries that are deletions.
func (s *logState) deletedRatio() float64 {
	if s.lines == 0 {
		return 0
	}
	return float64(s.deletions) / float64(s.lines)
}

// entrySize returns the length of the line that stores the entry.
func entrySize(key, value string) int64 {
	return int64(len(key) + len(value) + len("\t\n"))
}

// ReadAll reads all entries from the log file and returns the current state
// This method handles both TAB-delimited format (legacy) and space-delimited format
func (lr *LogReader) ReadAll() (map[string]string, error) {
	state, err := lr.readState()
	if err != nil {
		return nil, err
	}
	return state.values, nil
}

func (lr *LogReader) readState() (*logState, error) {
	file, err := os.Open(lr.filename)
	if os.IsNotExist(err) {
		return newLogState(0), nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to open log file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			// Log close error but don't override main error
			fmt.Printf("Warning: failed to close file: %v\n", closeErr)
		}
	}()

	return lr.parseLogFile(file)
}

// ReadAllEntries reads all entries from the log file as a slice
// Useful for debugging and testing
func (lr *LogReader) ReadAllEntries() ([]LogEntry, error) {
	file, err := os.Open(lr.filename)
	if os.IsNotExist(err) {
		return []LogEntry{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to open log file: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			// Log close error but don't override main error
			fmt.Printf("Warning: failed to close file: %v\n", closeErr)
		}
	}()

	// Pre-allocate slice with estimated capacity
	fileInfo, _ := file.Stat()
	estimatedEntries := int(fileInfo.Size() / 50) // Estimate ~50 bytes per entry
	if estimatedEntries < 100 {
		estimatedEntries = 100
	}

	entries := make([]LogEntry, 0, estimatedEntries)
	scanner := bufio.NewScanner(file)

	// Use memory pool for scan buffer optimization
	if lr.pools != nil {
		scanBuffer := lr.pools.GetBuffer()
		defer lr.pools.PutBuffer(scanBuffer)

		// Resize buffer if needed for scanner
		if cap(scanBuffer) < MaxEntrySize {
			scanBuffer = make([]byte, 0, MaxEntrySize) // 64KB scan buffer
		}
		scanner.Buffer(scanBuffer, cap(scanBuffer))
	}

	for scanner.Scan() {
		line := scanner.Text()

		// Use memory pool for log entries if available
		var entry LogEntry
		if lr.pools != nil {
			pooledEntry := lr.pools.GetLogEntry()
			entryResult, err := lr.parseLineToPooledEntry(line, pooledEntry)
			if err != nil {
				lr.pools.PutLogEntry(pooledEntry)
				continue
			}
			entry = *entryResult
			lr.pools.PutLogEntry(pooledEntry)
		} else {
			entryResult, err := lr.parseLine(line)
			if err != nil {
				continue
			}
			entry = entryResult
		}

		entries = append(entries, entry)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading log file: %w", err)
	}

	return entries, nil
}

// parseLogFile parses the log file and builds the current state
func (lr *LogReader) parseLogFile(reader io.Reader) (*logState, error) {
	// Pre-allocate map with estimated capacity
	state := newLogState(1000) // Start with reasonable default
	scanner := bufio.NewScanner(reader)

	// Use memory pool for scan buffer optimization
	if lr.pools != nil {
		scanBuffer := lr.pools.GetBuffer()
		defer lr.pools.PutBuffer(scanBuffer)

		// Resize buffer if needed for scanner
		if cap(scanBuffer) < MaxEntrySize {
			scanBuffer = make([]byte, 0, MaxEntrySize) // 64KB scan buffer
		}
		scanner.Buffer(scanBuffer, cap(scanBuffer))
	}

	for scanner.Scan() {
		entry, err := lr.parseLine(scanner.Text())
		if err != nil {
			// Skip empty and invalid lines instead of failing
			continue
		}

		state.apply(entry.Key, entry.Value)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("error reading log file: %w", err)
	}

	return state, nil
}

// parseLineToPooledEntry parses a single line into a pooled LogEntry
func (lr *LogReader) parseLineToPooledEntry(line string, entry *LogEntry) (*LogEntry, error) {
	parsed, err := parseEntry(line)
	if err != nil {
		return nil, err
	}
	*entry = parsed
	return entry, nil
}

// parseLine parses a single line from the log file
func (lr *LogReader) parseLine(line string) (LogEntry, error) {
	return parseEntry(line)
}

// parseEntry is the only definition of what a line of the log file means.
// ValidateEntry uses it too, so that what it accepts is what is read. So does
// Open: rejecting more lines here can keep a store with existing data from
// opening.
// White space around the line is ignored. Supports both formats:
// - TAB-delimited: key\tvalue (legacy format)
// - Space-delimited: PUT key value or DEL key (new format)
func parseEntry(line string) (LogEntry, error) {
	line = strings.TrimSpace(line)

	// Try TAB-delimited format first (legacy compatibility)
	if strings.Contains(line, "\t") {
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			return LogEntry{}, fmt.Errorf("invalid TAB-delimited format: %s", line)
		}
		return LogEntry{
			Key:   parts[0],
			Value: parts[1],
		}, nil
	}

	// Try space-delimited format (PUT key value or DEL key)
	parts := strings.SplitN(line, " ", 3)
	if len(parts) < 2 {
		return LogEntry{}, fmt.Errorf("invalid line format: %s", line)
	}

	operation := parts[0]
	key := parts[1]
	if key == "" {
		return LogEntry{}, fmt.Errorf("missing key: %s", line) // Compaction could not write it back
	}

	switch operation {
	case "PUT":
		if len(parts) != 3 {
			return LogEntry{}, fmt.Errorf("invalid PUT format: %s", line)
		}
		return LogEntry{
			Key:   key,
			Value: parts[2],
		}, nil
	case "DEL":
		return LogEntry{
			Key:   key,
			Value: deletionMarker,
		}, nil
	default:
		return LogEntry{}, fmt.Errorf("unknown operation: %s", operation)
	}
}

// ErrInvalidEntry is wrapped by the errors for keys and values that the log
// format cannot hold.
var ErrInvalidEntry = errors.New("invalid entry")

// ValidateKey checks if a key can be used in a deletion entry. That is not enough
// for writing it with a value; use ValidateEntry there.
func ValidateKey(key string) error {
	if strings.Contains(key, "\t") {
		return fmt.Errorf("%w: key cannot contain tab characters: %s", ErrInvalidEntry, key)
	}
	if strings.Contains(key, "\n") {
		return fmt.Errorf("%w: key cannot contain newline characters: %q", ErrInvalidEntry, key)
	}
	return validateSize(key, deletionMarker)
}

// ValidateEntry checks if a key and value can be read back after being written.
// Every function that writes entries must call it before it reports success.
func ValidateEntry(key, value string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if strings.Contains(value, "\n") {
		return fmt.Errorf("%w: value cannot contain newline characters", ErrInvalidEntry)
	}
	if err := validateSize(key, value); err != nil {
		return err
	}
	if entry, err := parseEntry(key + "\t" + value); err != nil || entry != (LogEntry{Key: key, Value: value}) || IsDeleted(value) {
		return fmt.Errorf("%w: key cannot be empty or start with white space; value cannot be empty, end with white space or be %s",
			ErrInvalidEntry, deletionMarker)
	}
	return nil
}

// validateSize checks the length of the entry's line. A line longer than the
// read buffer would make the whole file unreadable.
func validateSize(key, value string) error {
	if size := entrySize(key, value); size > MaxEntrySize {
		return fmt.Errorf("%w: key and value are too large: %d bytes, limit %d", ErrInvalidEntry, size, MaxEntrySize)
	}
	return nil
}

// IsDeleted checks if a value represents a deletion marker
func IsDeleted(value string) bool {
	return value == deletionMarker
}
