package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const validCase = `{"schemaVersion":1,"universeCommit":"0123456789abcdef0123456789abcdef01234567","name":"example","tags":["basic"],"input":{},"sql":"SELECT * FROM c","params":[]}`

func TestSyncSourceFileLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"at limit", 1 << 20},
		{"over limit", 1<<20 + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, parent := t.TempDir(), t.TempDir()
			dst := filepath.Join(parent, "out")
			data := append([]byte(validCase), bytes.Repeat([]byte(" "), tc.size-len(validCase))...)
			if err := os.WriteFile(filepath.Join(src, "case.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			err := syncCorpus(src, dst)
			if errors.Is(err, errors.ErrUnsupported) {
				t.Skipf("safe source opens unavailable: %v", err)
			}
			if tc.size > 1<<20 {
				if err == nil || !strings.Contains(err.Error(), "exceeds") {
					t.Fatalf("want size error, got %v", err)
				}
				entries, err := os.ReadDir(parent)
				if err != nil || len(entries) != 0 {
					t.Fatalf("failed import left output: %v, %v", entries, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dst, "case.json")
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("imported bytes differ: got %d bytes, %v", len(got), err)
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if mode := info.Mode().Perm(); mode&0077 != 0 {
					t.Fatalf("imported file mode %04o grants group or other access", mode)
				}
			}
		})
	}
}

func TestSyncRejectsSymlinkCases(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "fixture"), []byte(validCase), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("fixture", filepath.Join(src, "case.json")); err != nil {
		if os.IsPermission(err) || runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "out")
	if err := syncCorpus(src, dst); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatalf("want non-regular file error, got %v", err)
	}
}

func TestWriteCorpusCaseRejectsExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "case.json")
	if err := writeCorpusCase(path, []byte(validCase)); err != nil {
		t.Fatal(err)
	}
	if err := writeCorpusCase(path, []byte(`{}`)); !errors.Is(err, os.ErrExist) {
		t.Fatalf("want existing-file error, got %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != validCase {
		t.Fatalf("original case changed: %v", err)
	}
}

func TestSyncRejectsWrongSchemaWithoutWriting(t *testing.T) {
	src := t.TempDir()
	parent := t.TempDir()
	dst := filepath.Join(parent, "out")
	if e := os.WriteFile(filepath.Join(src, "a-valid.json"), []byte(validCase), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(src, "b-invalid.json"), []byte(`{"schemaVersion":2}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e := syncCorpus(src, dst); e == nil {
		t.Fatal("accepted incompatible schema")
	}
	if entries, e := os.ReadDir(parent); e != nil || len(entries) != 0 {
		t.Fatalf("failed import left output: %v, %v", entries, e)
	}
}
