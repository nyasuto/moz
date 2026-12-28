package kvstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func binaryEntry(t *testing.T, key, value string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if _, err := TextEntryToBinary(key, value).WriteTo(&buffer); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestConvert_FailureLeavesTargetUnchanged(t *testing.T) {
	toBinary := (*FormatConverter).TextToBinary
	toText := (*FormatConverter).BinaryToText
	valid := binaryEntry(t, "k", "new")

	tests := []struct {
		name    string
		convert func(*FormatConverter) error
		source  []byte
		prepare func(t *testing.T, textFile string)
		want    error
	}{
		{"invalid text line", toBinary, []byte("k\tnew\nbroken\n"), nil, nil},
		{"not binary", toText, []byte("garbage"), nil, nil},
		{"binary cut off", toText, valid[:len(valid)-1], nil, nil},
		{"value with a line break", toText, append(valid, binaryEntry(t, "x", "1\ny\t2")...), nil, ErrInvalidEntry},
		{"disk error", toText, valid, func(t *testing.T, _ string) {
			hookSync(t, func(*os.File) error { return errors.New("disk error") }, syncDir)
		}, nil},
		{"text file in use", toText, valid, func(t *testing.T, textFile string) {
			openTestStore(t, textFile, false)
		}, ErrInUse},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			textFile, binaryFile := filepath.Join(dir, "moz.log"), filepath.Join(dir, "moz.bin")
			source, target := binaryFile, textFile
			if bytes.HasPrefix(tt.source, []byte("k\t")) {
				source, target = textFile, binaryFile
			}
			const old = "k\told\n"
			for path, data := range map[string][]byte{source: tt.source, target: []byte(old)} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tt.prepare != nil {
				tt.prepare(t, textFile)
			}

			err := tt.convert(NewFormatConverter(textFile, binaryFile))
			if err == nil || !errors.Is(err, tt.want) && tt.want != nil {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != old {
				t.Errorf("target = %q, %v; want it unchanged", got, err)
			}
			if _, err := os.Stat(target + ".tmp"); !os.IsNotExist(err) {
				t.Errorf("temp file left behind: %v", err)
			}
		})
	}
}

func TestConvert_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	textFile, binaryFile := filepath.Join(dir, "moz.log"), filepath.Join(dir, "moz.bin")
	const content = "a\t1\nb\tx y\tz\na\t__DELETED__\n"
	if err := os.WriteFile(textFile, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	converter := NewFormatConverter(textFile, binaryFile)
	if err := converter.TextToBinary(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(textFile); err != nil {
		t.Fatal(err)
	}
	if err := converter.BinaryToText(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(textFile); err != nil || string(got) != content {
		t.Errorf("text = %q, %v; want %q", got, err, content)
	}
}
