// sync-corpus vendors an externally generated Universe corpus without changing its contents.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

type corpusCase struct {
	SchemaVersion  int             `json:"schemaVersion"`
	UniverseCommit string          `json:"universeCommit"`
	Name           string          `json:"name"`
	Tags           []string        `json:"tags"`
	Input          json.RawMessage `json:"input"`
	SQL            string          `json:"sql"`
	Params         json.RawMessage `json:"params"`
	ErrorCategory  string          `json:"errorCategory"`
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

const (
	maxSourceEntries = 4096
	maxCaseBytes     = 1 << 20
	maxCorpusBytes   = 64 << 20
)

func syncCorpus(src, dst string) error {
	root, e := os.OpenRoot(src)
	if e != nil {
		return e
	}
	defer root.Close()
	dir, e := root.Open(".")
	if e != nil {
		return e
	}
	defer dir.Close()
	entries, e := dir.ReadDir(maxSourceEntries + 1)
	if e != nil && !errors.Is(e, io.EOF) {
		return e
	}
	if len(entries) > maxSourceEntries {
		return fmt.Errorf("source exceeds %d directory entries", maxSourceEntries)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	if _, e = os.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
		return errors.New("destination must not exist; review corpus changes in a separate directory")
	}
	stage, e := os.MkdirTemp(filepath.Dir(dst), ".corpus-*")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	names := map[string]bool{}
	remaining := int64(maxCorpusBytes)
	for _, entry := range entries {
		name := entry.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		b, e := readCorpusCase(root, dir, name, min(maxCaseBytes, remaining))
		if e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		remaining -= int64(len(b))
		var c corpusCase
		if e = json.Unmarshal(b, &c); e != nil {
			return fmt.Errorf("%s: %w", name, e)
		}
		if c.SchemaVersion != 1 || !commitPattern.MatchString(c.UniverseCommit) || c.Name == "" || names[c.Name] || len(c.Input) == 0 || len(c.Tags) == 0 {
			return fmt.Errorf("%s: invalid corpus metadata or schema", name)
		}
		names[c.Name] = true
		reject := false
		for _, tag := range c.Tags {
			if tag == "reject" {
				reject = true
			}
		}
		if reject && c.ErrorCategory == "" || !reject && (c.SQL == "" || len(c.Params) == 0) {
			return fmt.Errorf("%s: expected result missing", name)
		}
		if e = writeCorpusCase(filepath.Join(stage, name), b); e != nil {
			return e
		}
	}
	if len(names) == 0 {
		return errors.New("source contains no corpus cases")
	}
	if _, e = os.Lstat(dst); !errors.Is(e, os.ErrNotExist) {
		return errors.New("destination must not exist; review corpus changes in a separate directory")
	}
	if e = os.Rename(stage, dst); e != nil {
		return e
	}
	fmt.Printf("validated %d cases into %s\n", len(names), dst)
	return nil
}

func readCorpusCase(root *os.Root, dir *os.File, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("source case must be a regular file")
	}
	file, err := openCorpusSource(root, dir, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("source case changed while opening")
	}
	if opened.Size() > limit {
		return nil, fmt.Errorf("source case exceeds the remaining corpus or per-file budget of %d bytes", limit)
	}
	b, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("source case exceeds the remaining corpus or per-file budget of %d bytes", limit)
	}
	return b, nil
}

func writeCorpusCase(path string, b []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(b)
	return errors.Join(err, file.Close())
}

func main() {
	src := flag.String("source", "", "Universe corpus directory")
	dst := flag.String("destination", "testdata/corpus", "new destination directory")
	flag.Parse()
	if *src == "" {
		fmt.Fprintln(os.Stderr, "-source is required")
		os.Exit(2)
	}
	if e := syncCorpus(*src, *dst); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
