package tuner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStorageAndRecommendations(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	s := NewMemory()
	for i := 0; i < 10; i++ {
		if err := s.Record(ctx, Sample{Hash: "q", RU: 2, Success: true, Timestamp: now, Strategy: "single", Hints: Hints{PageSize: 50}}); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Recommend(ctx, s, "q", now)
	if err != nil || r.Strategy != "single" || r.Hints.PageSize != 50 {
		t.Fatal(r, err)
	}
}

func BenchmarkMemoryRecordAtCapacity(b *testing.B) {
	store := NewMemory()
	sample := Sample{Hash: "q", Timestamp: time.Now()}
	ctx := b.Context()
	for range 1000 {
		if err := store.Record(ctx, sample); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := store.Record(ctx, sample); err != nil {
			b.Fatal(err)
		}
	}
}

func TestMemoryKeepsNewestSamplesInRecordOrder(t *testing.T) {
	store := NewMemory()
	ctx := t.Context()
	since := time.Unix(100, 0)
	for i := range 2003 {
		sample := Sample{Hash: "q", Timestamp: since, Count: i}
		if i == 1004 {
			sample.Hash = "other"
		}
		if i == 1005 {
			sample.Timestamp = since.Add(-time.Second)
		}
		if err := store.Record(ctx, sample); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := store.Samples(ctx, "q", since)
	if err != nil || len(rows) != 998 {
		t.Fatalf("got %d samples, error %v", len(rows), err)
	}
	if rows[0].Count != 1003 {
		t.Fatalf("first retained sample = %d, want 1003", rows[0].Count)
	}
	for i, row := range rows[1:] {
		if row.Count != 1006+i {
			t.Fatalf("sample %d = %d, want %d", i+1, row.Count, 1006+i)
		}
	}
	rows[0].Count = -1
	rows, err = store.Samples(ctx, "q", since)
	if err != nil || len(rows) == 0 || rows[0].Count != 1003 {
		t.Fatalf("sample snapshot mutated storage: samples=%d error=%v", len(rows), err)
	}
}

func requireProtectedStatisticsFiles(t *testing.T) {
	t.Helper()
	if !protectedStatisticsFilesSupported {
		t.Skip("statistics file storage requires Unix file ownership checks")
	}
}

func TestFileRecordsSamples(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	ctx, now := t.Context(), time.Now()
	f, err := NewFile(filepath.Join(t.TempDir(), "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Record(ctx, Sample{Hash: "q", Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.Samples(ctx, "q", now.Add(-time.Hour))
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	info, _ := os.Stat(f.path)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
}
func TestInsufficientSamples(t *testing.T) {
	r, e := Recommend(context.Background(), NewMemory(), "q", time.Now())
	if e != nil || r.Strategy != "" {
		t.Fatal(r, e)
	}
}
func TestFileRecoversCorruptionAndBoundsHistory(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	path := filepath.Join(t.TempDir(), "stats.json")
	os.WriteFile(path, []byte("broken"), 0600)
	f, e := NewFile(path)
	if e != nil {
		t.Fatal(e)
	}
	rows, e := f.Samples(context.Background(), "q", time.Time{})
	if e != nil || len(rows) != 0 {
		t.Fatal(rows, e)
	}
	for range 1001 {
		if e = f.Record(context.Background(), Sample{Hash: "q", Timestamp: time.Now()}); e != nil {
			t.Fatal(e)
		}
	}
	rows, e = f.Samples(context.Background(), "q", time.Time{})
	if e != nil || len(rows) != 1000 {
		t.Fatal(len(rows), e)
	}
}
func TestDefaults(t *testing.T) {
	h := Defaults("vector")
	if h.PageSize != 50 || h.BufferSize != 50 {
		t.Fatal(h)
	}
	h = Defaults("aggregation")
	if h.PageSize != 500 || h.BufferSize != 1000 {
		t.Fatal(h)
	}
}
func TestFileLockWaitHonorsContext(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	f, e := NewFile(filepath.Join(t.TempDir(), "stats.json"))
	if e != nil {
		t.Fatal(e)
	}
	_, unlock, e := f.lock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if e = f.Record(ctx, Sample{Hash: "q", Timestamp: time.Now()}); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal(e)
	}
	other, e := NewFile(filepath.Join(t.TempDir(), "other.json"))
	if e != nil || other.Record(context.Background(), Sample{Hash: "q", Timestamp: time.Now()}) != nil {
		t.Fatal("a held lock blocked a different file", e)
	}
}
func TestFileAliasesShareLockAndEntriesAreReleased(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	real := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if e := os.Symlink(real, alias); e != nil {
		t.Fatal(e)
	}
	a, e := NewFile(filepath.Join(real, "stats.json"))
	if e != nil {
		t.Fatal(e)
	}
	b, e := NewFile(filepath.Join(alias, "stats.json"))
	if e != nil {
		t.Fatal(e)
	}
	_, unlock, e := a.lock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if e = b.Record(ctx, Sample{Hash: "q", Timestamp: time.Now()}); !errors.Is(e, context.DeadlineExceeded) {
		t.Fatal("alias acquired a separate lock:", e)
	}
	unlock()
	locks.Lock()
	defer locks.Unlock()
	if len(locks.active) != 0 {
		t.Fatal(len(locks.active))
	}
}

func TestFileLockRejectsCancelledContext(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	f, err := NewFile(filepath.Join(t.TempDir(), "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 128 {
		_, unlock, err := f.lock(ctx)
		if unlock != nil {
			unlock()
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context acquired the lock: %v", err)
		}
	}
	locks.Lock()
	defer locks.Unlock()
	if len(locks.active) != 0 {
		t.Fatal("cancelled lock retained entries:", len(locks.active))
	}
}

func TestFileKeepsResolvedPathAfterParentSymlinkChanges(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	base, replacement := t.TempDir(), t.TempDir()
	original := filepath.Join(base, "original")
	if err := os.MkdirAll(filepath.Join(original, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("original", "nested"), filepath.Join(base, "inner")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink("inner"+string(filepath.Separator)+"..", alias); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(filepath.Join(alias, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(replacement, alias); err != nil {
		t.Fatal(err)
	}
	if err := f.Record(context.Background(), Sample{Hash: "q", Timestamp: time.Now()}); err != nil {
		t.Fatal(err)
	}
	originalStore, err := NewFile(filepath.Join(original, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := originalStore.Samples(context.Background(), "q", time.Time{})
	if err != nil || len(rows) != 1 {
		t.Fatal("sample was not written to the original directory:", rows, err)
	}
	if _, err := os.Stat(filepath.Join(replacement, "stats.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("record followed the changed parent symlink:", err)
	}
}

func TestFileRejectsSharedParent(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(filepath.Join(dir, "stats.json")); err == nil {
		t.Fatal("accepted a statistics directory writable by others")
	}
}

func TestFileRejectsReplaceableDirectoryChain(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	base := t.TempDir()
	shared := filepath.Join(base, "shared")
	private := filepath.Join(shared, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(filepath.Join(private, "stats.json")); err == nil {
		t.Error("accepted a private directory beneath a replaceable ancestor")
	}

	protected := filepath.Join(base, "protected")
	if err := os.Mkdir(protected, 0700); err != nil {
		t.Fatal(err)
	}
	redirect := filepath.Join(shared, "redirect")
	if err := os.Symlink(protected, redirect); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(redirect, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := NewFile(filepath.Join(alias, "stats.json")); err == nil {
		t.Error("accepted a protected leaf reached through a replaceable link")
	}
}

func TestFileRejectsChangedDirectory(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "stats")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(filepath.Join(dir, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir, filepath.Join(parent, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Samples(t.Context(), "q", time.Time{}); err == nil {
		t.Fatal("read accepted a different directory")
	}
	if err := f.Record(t.Context(), Sample{Hash: "q", Timestamp: time.Now()}); err == nil {
		t.Fatal("write accepted a different directory")
	}
}

func TestFileRechecksDirectoryAfterWaitingForLock(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	parent := t.TempDir()
	dir := filepath.Join(parent, "stats")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(filepath.Join(dir, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, unlock, err := f.lock(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if unlock != nil {
			unlock()
		}
	}()

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- f.Record(ctx, Sample{Hash: "q", Timestamp: time.Now()})
	}()

	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		locks.Lock()
		waiting := false
		for _, lock := range locks.active {
			if lock.path == f.path && lock.refs == 2 {
				waiting = true
				break
			}
		}
		locks.Unlock()
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("record returned before acquiring the slot: %v", err)
		case <-ctx.Done():
			t.Fatal("record did not wait for the slot")
		case <-tick.C:
		}
	}

	original := filepath.Join(parent, "original")
	if err := os.Rename(dir, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	unlock()
	unlock = nil
	if err := <-done; err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("record did not reject the replacement directory: %v", err)
	}
	locks.Lock()
	remaining := len(locks.active)
	locks.Unlock()
	if remaining != 0 {
		t.Fatalf("directory verification failure retained %d locks", remaining)
	}
	for _, path := range []string{dir, original} {
		if _, err := os.Stat(filepath.Join(path, "stats.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("queued record touched directory %s: %v", path, err)
		}
	}
}

func TestFileRechecksStatisticsFilePermissions(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	path := filepath.Join(t.TempDir(), "stats.json")
	if err := os.WriteFile(path, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Samples(t.Context(), "q", time.Time{}); err == nil {
		t.Fatal("read accepted statistics with changed permissions")
	}
}

func TestFileRejectsOversizedHistory(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	path := filepath.Join(t.TempDir(), "stats.json")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, maxStatisticsFileBytes+1); err != nil {
		t.Fatal(err)
	}
	f, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Samples(t.Context(), "q", time.Time{}); err == nil {
		t.Fatal("read accepted oversized statistics")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("oversized history was moved or removed:", err)
	}
}

func TestFilePreservesHistoryOnOversizedRecord(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	f, err := NewFile(filepath.Join(t.TempDir(), "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := f.Record(t.Context(), Sample{Hash: "q", Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	oversized := Sample{Hash: "q", Timestamp: now, Strategy: strings.Repeat("a", maxStatisticsFileBytes)}
	if err := f.Record(t.Context(), oversized); err == nil {
		t.Fatal("accepted a record above the file size limit")
	}
	rows, err := f.Samples(t.Context(), "q", time.Time{})
	if err != nil || len(rows) != 1 || rows[0].Strategy != "" {
		t.Fatalf("history changed after a rejected record: count=%d, err=%v", len(rows), err)
	}
}

func TestFileAliasesOnDiskShareLock(t *testing.T) {
	requireProtectedStatisticsFiles(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "stats.json")
	f, e := NewFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if e = f.Record(context.Background(), Sample{Hash: "q", Timestamp: time.Now()}); e != nil {
		t.Fatal(e)
	}
	aliases := []string{filepath.Join(dir, "hard.json")}
	if e = os.Link(path, aliases[0]); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(filepath.Join(dir, "STATS.JSON")); e == nil {
		aliases = append(aliases, filepath.Join(dir, "STATS.JSON"))
	}
	_, unlock, e := f.lock(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer unlock()
	for _, alias := range aliases {
		g, e := NewFile(alias)
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		e = g.Record(ctx, Sample{Hash: "q", Timestamp: time.Now()})
		cancel()
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatalf("%s acquired a separate lock: %v", alias, e)
		}
	}
}
