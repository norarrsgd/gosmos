package cache

import (
	"testing"
	"time"
)

func TestIsolationExpiryAndFIFO(t *testing.T) {
	c := New(2, time.Minute)
	now := time.Now()
	c.now = func() time.Time { return now }
	v := []byte("one")
	c.Put("a", v)
	v[0] = 'x'
	got, ok := c.Get("a")
	if !ok || string(got) != "one" {
		t.Fatal(string(got), ok)
	}
	got[0] = 'y'
	got, _ = c.Get("a")
	if string(got) != "one" {
		t.Fatal("shared read")
	}
	c.Put("b", []byte("two"))
	c.Put("c", []byte("three"))
	if _, ok = c.Get("a"); ok {
		t.Fatal("not evicted")
	}
	now = now.Add(time.Minute)
	if _, ok = c.Get("b"); ok {
		t.Fatal("not expired")
	}
	c.Clear()
	if _, ok = c.Get("c"); ok {
		t.Fatal("not cleared")
	}
}
func TestDisabled(t *testing.T) {
	c := New(0, time.Minute)
	c.Put("a", []byte("x"))
	if _, ok := c.Get("a"); ok {
		t.Fatal("disabled cache stored value")
	}
}
func TestInvalidationPreventsStaleFill(t *testing.T) {
	c := New(2, time.Minute)
	version := c.Version()
	c.Clear()
	c.PutIfVersion("a", []byte("stale"), version)
	if _, ok := c.Get("a"); ok {
		t.Fatal("stale in-flight response repopulated invalidated cache")
	}
}

func TestByteBudgetsAndAccounting(t *testing.T) {
	c := NewWithBudgets(10, time.Minute, 5, 10)
	now := time.Now()
	c.now = func() time.Time { return now }

	// Oversized entry (> maxEntryBytes) is skipped.
	c.Put("big", []byte("123456"))
	if _, ok := c.Get("big"); ok || c.totalBytes != 0 {
		t.Fatalf("expected oversized entry skipped, totalBytes=%d", c.totalBytes)
	}

	// Insert two entries totaling 8 bytes.
	c.Put("a", []byte("1234"))
	c.Put("b", []byte("5678"))
	if c.totalBytes != 8 {
		t.Fatalf("expected totalBytes=8, got %d", c.totalBytes)
	}

	// Overwrite "a" with 3 bytes -> 3 + 4 = 7 bytes.
	c.Put("a", []byte("xyz"))
	if c.totalBytes != 7 {
		t.Fatalf("expected totalBytes=7 after overwrite, got %d", c.totalBytes)
	}

	// Insert "c" (5 bytes): 7 + 5 = 12 > 10, so oldest ("b", 4 bytes) is evicted -> 3 + 5 = 8.
	c.Put("c", []byte("abcde"))
	if _, ok := c.Get("b"); ok {
		t.Fatal("expected oldest entry b to be evicted by byte budget")
	}
	if c.totalBytes != 8 {
		t.Fatalf("expected totalBytes=8 after byte eviction, got %d", c.totalBytes)
	}

	// Oversized replacement must remove the previous entry and not leave it cached.
	c.Put("c", []byte("123456"))
	if _, ok := c.Get("c"); ok {
		t.Fatal("oversized replacement left previous value cached")
	}
	if c.totalBytes != 3 {
		t.Fatalf("expected totalBytes=3 after oversized replacement, got %d", c.totalBytes)
	}

	// Delete updates totalBytes.
	c.Delete("a")
	if c.totalBytes != 0 {
		t.Fatalf("expected totalBytes=0 after delete, got %d", c.totalBytes)
	}

	// Expiry updates totalBytes.
	c.Put("d", []byte("1234"))
	now = now.Add(time.Minute)
	if _, ok := c.Get("d"); ok || c.totalBytes != 0 {
		t.Fatalf("expected expired entry removed and totalBytes=0, got ok=%v totalBytes=%d", ok, c.totalBytes)
	}

	// Clear resets totalBytes.
	c.Put("e", []byte("1234"))
	c.Clear()
	if c.totalBytes != 0 || c.fifo.Len() != 0 {
		t.Fatalf("expected empty cache after clear, totalBytes=%d len=%d", c.totalBytes, c.fifo.Len())
	}
}

func TestNonPositiveByteBudgetsDisableCache(t *testing.T) {
	for _, c := range []*Cache{
		NewWithBudgets(2, time.Minute, 0, 10),
		NewWithBudgets(2, time.Minute, 10, 0),
		NewWithBudgets(2, time.Minute, -1, 10),
	} {
		c.Put("a", []byte("x"))
		if _, ok := c.Get("a"); ok {
			t.Fatal("cache with non-positive byte budget stored value")
		}
	}
}

func TestTargetedInvalidatePreservesUnrelatedPointsAndClearsQueries(t *testing.T) {
	c := New(10, time.Minute)
	v := c.Version()
	c.PutIfVersion("p1", []byte("one"), v)
	c.PutIfVersion("p2", []byte("two"), v)
	// Same raw key string as point "p1" to verify point/query namespaces are distinct.
	c.PutQueryIfVersion("p1", []byte("query-one"), v)

	inflightVersion := c.Version()
	c.Invalidate("p1")

	if _, ok := c.Get("p1"); ok {
		t.Fatal("expected p1 to be invalidated")
	}
	if _, ok := c.GetQuery("p1"); ok {
		t.Fatal("expected query entry to be cleared")
	}
	if got, ok := c.Get("p2"); !ok || string(got) != "two" {
		t.Fatalf("expected unrelated point p2 to survive, got %q ok=%v", string(got), ok)
	}
	if c.totalBytes != len("two") {
		t.Fatalf("expected totalBytes=%d, got %d", len("two"), c.totalBytes)
	}

	// Concurrent in-flight read captured inflightVersion before Invalidate; it must not refill.
	c.PutIfVersion("p1", []byte("stale"), inflightVersion)
	c.PutQueryIfVersion("q2", []byte("stale-query"), inflightVersion)
	if _, ok := c.Get("p1"); ok {
		t.Fatal("stale in-flight point read refilled cache")
	}
	if _, ok := c.GetQuery("q2"); ok {
		t.Fatal("stale in-flight query read refilled cache")
	}
}
