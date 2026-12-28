package kvstore

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// FormatConverter handles conversion between text and binary formats
type FormatConverter struct {
	// Configuration
	textFile   string
	binaryFile string
}

// validateFilePath validates that the file path is safe to use
func validateFilePath(filename string) error {
	// Clean the path to prevent directory traversal
	cleanPath := filepath.Clean(filename)

	// Check for directory traversal attempts
	if strings.Contains(cleanPath, "..") {
		return fmt.Errorf("invalid file path: contains directory traversal")
	}

	// Ensure the path is not absolute (for security)
	if filepath.IsAbs(cleanPath) {
		return fmt.Errorf("invalid file path: absolute paths not allowed")
	}

	return nil
}

// NewFormatConverter creates a new format converter
func NewFormatConverter(textFile, binaryFile string) *FormatConverter {
	return &FormatConverter{
		textFile:   textFile,
		binaryFile: binaryFile,
	}
}

// TextToBinary converts text format log to binary format. It fails with ErrInUse
// if a store made by Open uses one of the files, and leaves an existing binary
// file as it was if it fails for any reason.
func (fc *FormatConverter) TextToBinary() error {
	return convertFile(fc.textFile, fc.binaryFile, func(source io.Reader, target *bytes.Buffer) error {
		scanner := bufio.NewScanner(source)
		scanner.Buffer(nil, MaxEntrySize)
		entryCount := 0

		for scanner.Scan() {
			line := scanner.Text()
			if strings.TrimSpace(line) == "" {
				continue
			}

			textEntry, err := parseEntry(line)
			if err != nil {
				return fmt.Errorf("invalid text format: %w", err)
			}
			entry := TextEntryToBinary(textEntry.Key, textEntry.Value)
			if _, err := entry.WriteTo(target); err != nil {
				return fmt.Errorf("failed to write binary entry: %w", err)
			}
			entryCount++
		}
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("error reading text file: %w", err)
		}

		fmt.Printf("Converting %d entries from text to binary format\n", entryCount)
		return nil
	})
}

// BinaryToText converts binary format log to text format. It fails in the same
// way as TextToBinary, and also on an entry that the text format cannot hold.
func (fc *FormatConverter) BinaryToText() error {
	return convertFile(fc.binaryFile, fc.textFile, func(source io.Reader, target *bytes.Buffer) error {
		entryCount := 0

		for {
			entry, err := ReadBinaryEntry(source)
			if err != nil {
				if err == io.EOF || err.Error() == "failed to read magic number: EOF" {
					break
				}
				return fmt.Errorf("failed to read binary entry: %w", err)
			}

			if entry.IsDeleted() {
				err = ValidateKey(string(entry.Key))
			} else {
				err = ValidateEntry(string(entry.Key), string(entry.Value))
			}
			if err != nil {
				return fmt.Errorf("entry %d: %w", entryCount+1, err)
			}
			target.WriteString(BinaryEntryToText(entry) + "\n")
			entryCount++
		}

		fmt.Printf("Converting %d entries from binary to text format\n", entryCount)
		return nil
	})
}

// convertFile replaces the file at targetPath with what convert makes of the file
// at sourcePath, while holding the locks of both.
func convertFile(sourcePath, targetPath string, convert func(source io.Reader, target *bytes.Buffer) error) error {
	if _, err := os.Stat(sourcePath); err != nil { // Do not leave a lock file for it
		return fmt.Errorf("failed to find source file: %w", err)
	}
	paths := [2]string{sourcePath, targetPath}
	for i, path := range paths {
		resolved, err := resolveDataFile(path)
		if err != nil {
			return err
		}
		lock, err := lockDataFile(resolved)
		if err != nil {
			return err
		}
		defer func() { _ = lock.Close() }()
		paths[i] = resolved
	}

	source, err := os.Open(paths[0])
	if err != nil {
		return fmt.Errorf("failed to open source file: %w", err)
	}
	defer func() { _ = source.Close() }()

	var target bytes.Buffer
	if err := convert(bufio.NewReader(source), &target); err != nil {
		return err
	}
	if err := replaceFile(paths[1], target.Bytes()); err != nil {
		return err
	}
	if err := syncDir(filepath.Dir(paths[1])); err != nil {
		return fmt.Errorf("failed to sync data directory: %w", err)
	}
	return nil
}

// TextEntryToBinary converts a single text entry to binary entry
func TextEntryToBinary(key, value string) *BinaryEntry {
	if IsDeleted(value) {
		return NewBinaryEntry(BinaryOpDelete, []byte(key), []byte(""))
	}
	return NewBinaryEntry(BinaryOpPut, []byte(key), []byte(value))
}

// BinaryEntryToText converts a binary entry to text format string
func BinaryEntryToText(entry *BinaryEntry) string {
	if entry.IsDeleted() {
		return fmt.Sprintf("%s\t%s", string(entry.Key), deletionMarker)
	}
	return fmt.Sprintf("%s\t%s", string(entry.Key), string(entry.Value))
}

// ValidateBinaryFile checks if a binary file is valid
func ValidateBinaryFile(filename string) error {
	if err := validateFilePath(filename); err != nil {
		return fmt.Errorf("file path validation failed: %w", err)
	}

	file, err := os.Open(filepath.Clean(filename))
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", filename, err)
	}
	defer func() { _ = file.Close() }()

	entryCount := 0
	for {
		entry, err := ReadBinaryEntry(file)
		if err != nil {
			if err == io.EOF || err.Error() == "failed to read magic number: EOF" {
				break
			}
			return fmt.Errorf("validation failed at entry %d: %w", entryCount+1, err)
		}

		// Verify entry integrity
		if err := entry.Verify(); err != nil {
			return fmt.Errorf("checksum verification failed at entry %d: %w", entryCount+1, err)
		}

		entryCount++
	}

	fmt.Printf("Binary file %s is valid (%d entries)\n", filename, entryCount)
	return nil
}

// GetBinaryFileStats returns statistics about a binary file
func GetBinaryFileStats(filename string) (*BinaryFileStats, error) {
	if err := validateFilePath(filename); err != nil {
		return nil, fmt.Errorf("file path validation failed: %w", err)
	}

	file, err := os.Open(filepath.Clean(filename))
	if err != nil {
		return nil, fmt.Errorf("failed to open file %s: %w", filename, err)
	}
	defer func() { _ = file.Close() }()

	stats := &BinaryFileStats{
		Filename: filename,
	}

	fileInfo, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to get file info: %w", err)
	}
	stats.FileSize = fileInfo.Size()

	for {
		entry, err := ReadBinaryEntry(file)
		if err != nil {
			if err == io.EOF || err.Error() == "failed to read magic number: EOF" {
				break
			}
			return nil, fmt.Errorf("failed to read entry: %w", err)
		}

		stats.EntryCount++
		stats.TotalKeySize += int64(len(entry.Key))
		stats.TotalValueSize += int64(len(entry.Value))

		if entry.IsDeleted() {
			stats.DeletedCount++
		} else {
			stats.ActiveCount++
		}

		// Track timestamp range
		timestamp := time.Unix(0, int64(entry.Timestamp))
		if stats.EarliestTimestamp.IsZero() || timestamp.Before(stats.EarliestTimestamp) {
			stats.EarliestTimestamp = timestamp
		}
		if timestamp.After(stats.LatestTimestamp) {
			stats.LatestTimestamp = timestamp
		}
	}

	return stats, nil
}

// BinaryFileStats contains statistics about a binary file
type BinaryFileStats struct {
	Filename          string
	FileSize          int64
	EntryCount        int64
	ActiveCount       int64
	DeletedCount      int64
	TotalKeySize      int64
	TotalValueSize    int64
	EarliestTimestamp time.Time
	LatestTimestamp   time.Time
}

// String returns a formatted string representation of the stats
func (s *BinaryFileStats) String() string {
	var sb strings.Builder

	fmt.Fprintf(&sb, "Binary File Statistics: %s\n", s.Filename)
	fmt.Fprintf(&sb, "File Size: %s\n", formatBytes(s.FileSize))
	fmt.Fprintf(&sb, "Total Entries: %d\n", s.EntryCount)
	fmt.Fprintf(&sb, "Active Entries: %d\n", s.ActiveCount)
	fmt.Fprintf(&sb, "Deleted Entries: %d\n", s.DeletedCount)
	fmt.Fprintf(&sb, "Total Key Size: %s\n", formatBytes(s.TotalKeySize))
	fmt.Fprintf(&sb, "Total Value Size: %s\n", formatBytes(s.TotalValueSize))

	if !s.EarliestTimestamp.IsZero() {
		fmt.Fprintf(&sb, "Time Range: %s to %s\n",
			s.EarliestTimestamp.Format(time.RFC3339),
			s.LatestTimestamp.Format(time.RFC3339))
	}

	if s.EntryCount > 0 {
		avgKeySize := float64(s.TotalKeySize) / float64(s.EntryCount)
		avgValueSize := float64(s.TotalValueSize) / float64(s.EntryCount)
		deletionRate := float64(s.DeletedCount) / float64(s.EntryCount) * 100

		fmt.Fprintf(&sb, "Average Key Size: %.1f bytes\n", avgKeySize)
		fmt.Fprintf(&sb, "Average Value Size: %.1f bytes\n", avgValueSize)
		fmt.Fprintf(&sb, "Deletion Rate: %.1f%%\n", deletionRate)
	}

	return sb.String()
}

// formatBytes formats byte size in human readable format
func formatBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
