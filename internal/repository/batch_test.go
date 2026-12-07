package repository

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/internal/cache"
)

type batchFake struct {
	fakeContainer
	calls   int
	failure bool
}

func (f *batchFake) NewTransactionalBatch(pk azcosmos.PartitionKey) azcosmos.TransactionalBatch {
	return azcosmos.TransactionalBatch{}
}
func (f *batchFake) ExecuteTransactionalBatch(context.Context, azcosmos.TransactionalBatch, *azcosmos.TransactionalBatchOptions) (azcosmos.TransactionalBatchResponse, error) {
	f.calls++
	return azcosmos.TransactionalBatchResponse{Success: !f.failure, OperationResults: []azcosmos.TransactionalBatchResult{{StatusCode: 201, ResourceBody: f.body}}}, nil
}
func TestAtomicValidation(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &batchFake{}
	g.container = f
	b := g.Atomic("t")
	for range 101 {
		b.Create(testEntity{Tenant: "t"})
	}
	if _, err := b.Execute(context.Background()); !errors.Is(err, ErrValidation) || f.calls != 0 {
		t.Fatalf("%v calls=%d", err, f.calls)
	}
	b = g.Atomic("t")
	b.Create(testEntity{Tenant: "other"})
	if _, err := b.Execute(context.Background()); !errors.Is(err, ErrValidation) {
		t.Fatal(err)
	}
}
func TestAtomicSuccess(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &batchFake{}
	g.container = f
	result, err := g.Atomic("t").Create(testEntity{Tenant: "t"}).Execute(context.Background())
	if err != nil || f.calls != 1 || len(result.Items) != 1 || !result.Items[0].Committed || result.Items[0].DecodeError != nil || result.Items[0].Err != nil {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestBatchRejectsDivergentSerializedID(t *testing.T) {
	m, err := inspectEntity[shadowIDEntity]()
	if err != nil {
		t.Fatal(err)
	}
	f := &batchFake{}
	g := &Galaxy[shadowIDEntity]{container: f, metadata: m}
	item := shadowIDEntity{Base: Base{ID: "trusted"}, BodyID: "attacker", Tenant: "t"}

	for _, test := range []struct {
		name    string
		execute func() error
	}{
		{name: "atomic create", execute: func() error { _, err := g.Atomic("t").Create(item).Execute(context.Background()); return err }},
		{name: "atomic replace", execute: func() error { _, err := g.Atomic("t").Replace(item).Execute(context.Background()); return err }},
		{name: "atomic upsert", execute: func() error { _, err := g.Atomic("t").Upsert(item).Execute(context.Background()); return err }},
		{name: "bulk create", execute: func() error { _, err := g.Bulk().Create(item).Execute(context.Background()); return err }},
		{name: "bulk replace", execute: func() error { _, err := g.Bulk().Replace(item).Execute(context.Background()); return err }},
		{name: "bulk upsert", execute: func() error { _, err := g.Bulk().Upsert(item).Execute(context.Background()); return err }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.execute(); !errors.Is(err, ErrValidation) || f.calls != 0 {
				t.Fatalf("calls=%d err=%v", f.calls, err)
			}
		})
	}
}

type chunkFake struct {
	fakeContainer
	mu                sync.Mutex
	sizes             []int
	active, maxActive int
	status            int32
	cancel            context.CancelFunc
}

func (f *chunkFake) NewTransactionalBatch(pk azcosmos.PartitionKey) azcosmos.TransactionalBatch {
	var c *azcosmos.ContainerClient
	return c.NewTransactionalBatch(pk)
}
func (f *chunkFake) ExecuteTransactionalBatch(ctx context.Context, b azcosmos.TransactionalBatch, _ *azcosmos.TransactionalBatchOptions) (azcosmos.TransactionalBatchResponse, error) {
	count := reflect.ValueOf(b).FieldByName("operations").Len()
	f.mu.Lock()
	f.sizes = append(f.sizes, count)
	f.active++
	f.maxActive = max(f.maxActive, f.active)
	f.mu.Unlock()
	runtime.Gosched()
	f.mu.Lock()
	f.active--
	f.mu.Unlock()
	results := make([]azcosmos.TransactionalBatchResult, count)
	for i := range results {
		results[i].StatusCode = 201
		results[i].ResourceBody = f.body
		if f.status != 0 {
			results[i].StatusCode = f.status
		}
	}
	if f.cancel != nil {
		f.cancel()
	}
	return azcosmos.TransactionalBatchResponse{Success: f.status == 0, Response: azcosmos.Response{RequestCharge: 2}, OperationResults: results}, nil
}
func TestBulkChunkingAndPartialCancellation(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	b := g.Bulk()
	for range 205 {
		b.Create(testEntity{Tenant: "t"})
	}
	result, err := b.Execute(context.Background())
	if err != nil || !reflect.DeepEqual(f.sizes, []int{100, 100, 5}) || len(result.Items) != 205 || result.Gravity.RU != 6 {
		t.Fatalf("chunks=%v result=%+v err=%v", f.sizes, result, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f = &chunkFake{cancel: cancel}
	g.container = f
	b = g.Bulk()
	for range 105 {
		b.Create(testEntity{Tenant: "t"})
	}
	result, err = b.Execute(ctx)
	if !errors.Is(err, context.Canceled) || len(f.sizes) != 1 || result.Items[0].Err != nil || !errors.Is(result.Items[100].Err, context.Canceled) {
		t.Fatalf("partial cancellation: calls=%v err=%v items=%+v", f.sizes, err, result.Items)
	}
}
func TestBulkConcurrencyBound(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	b := g.Bulk()
	for i := range 50 {
		b.Create(testEntity{Tenant: fmt.Sprintf("t%d", i)})
	}
	result, err := b.Execute(context.Background())
	if err != nil || f.maxActive > 4 || len(result.Items) != 50 {
		t.Fatalf("active=%d %v", f.maxActive, err)
	}
}

func TestBulkConfiguredConcurrency(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	if err := WithBulkConcurrency(1)(&g.options); err != nil {
		t.Fatal(err)
	}
	b := g.Bulk()
	for i := range 20 {
		b.Create(testEntity{Tenant: fmt.Sprintf("t%d", i)})
	}
	result, err := b.Execute(t.Context())
	if err != nil || f.maxActive != 1 || len(result.Items) != 20 {
		t.Fatalf("active=%d items=%d err=%v", f.maxActive, len(result.Items), err)
	}
	for _, invalid := range []int{0, -1, 65} {
		if err := WithBulkConcurrency(invalid)(&g.options); !errors.Is(err, ErrValidation) {
			t.Fatalf("workers=%d error=%v", invalid, err)
		}
	}
}
func TestCommittedBatchDecodeFailureIsSeparated(t *testing.T) {
	const incompatibleBody = `{"tenant":42}`
	t.Run("valid body", func(t *testing.T) {
		g, _ := testGalaxy(t)
		f := &batchFake{}
		f.body = []byte(`{"id":"returned","tenant":"t"}`)
		g.container = f
		result, err := g.Atomic("t").Create(testEntity{Tenant: "t"}).Execute(context.Background())
		if err != nil || len(result.Items) != 1 {
			t.Fatalf("%+v %v", result, err)
		}
		item := result.Items[0]
		if !item.Committed || item.Err != nil || item.DecodeError != nil || item.Item.ID != "returned" {
			t.Fatalf("%+v", item)
		}
	})
	t.Run("atomic", func(t *testing.T) {
		g, _ := testGalaxy(t)
		f := &batchFake{}
		f.body = []byte(incompatibleBody)
		g.container = f
		result, err := g.Atomic("t").Create(testEntity{Tenant: "t"}).Execute(context.Background())
		if err != nil || len(result.Items) != 1 {
			t.Fatalf("%+v %v", result, err)
		}
		item := result.Items[0]
		if !item.Committed || item.Err != nil || item.DecodeError == nil || item.Item.Tenant != "t" {
			t.Fatalf("%+v", item)
		}
	})
	t.Run("bulk continues", func(t *testing.T) {
		g, _ := testGalaxy(t)
		f := &chunkFake{}
		f.body = []byte(incompatibleBody)
		g.container = f
		b := g.Bulk()
		for range 101 {
			b.Create(testEntity{Tenant: "t"})
		}
		result, err := b.Execute(context.Background())
		if err != nil || !reflect.DeepEqual(f.sizes, []int{100, 1}) || len(result.Items) != 101 {
			t.Fatalf("chunks=%v result=%+v err=%v", f.sizes, result, err)
		}
		for i, item := range result.Items {
			if !item.Committed || item.Err != nil || item.DecodeError == nil || item.Item.Tenant != "t" {
				t.Fatalf("item %d: %+v", i, item)
			}
		}
	})
}
func TestBulkAdmissionLimits(t *testing.T) {
	t.Run("operation count", func(t *testing.T) {
		g, _ := testGalaxy(t)
		f := &chunkFake{}
		g.container = f
		b := g.Bulk()
		if b.builder.operationLimit != bulkMaxOperations || b.builder.byteLimit != bulkMaxBytes {
			t.Fatalf("limits=%d/%d", b.builder.operationLimit, b.builder.byteLimit)
		}
		b.builder.operationLimit = 2
		b.Create(testEntity{Tenant: "t"}).Create(testEntity{Tenant: "t"}).Create(testEntity{Tenant: "t"})
		result, err := b.Execute(context.Background())
		if !errors.Is(err, ErrValidation) || len(result.Items) != 2 || len(f.sizes) != 0 {
			t.Fatalf("items=%d calls=%v err=%v", len(result.Items), f.sizes, err)
		}
	})
	t.Run("aggregate bytes", func(t *testing.T) {
		g, _ := testGalaxy(t)
		f := &chunkFake{}
		g.container = f
		b := g.Bulk().Create(testEntity{Tenant: "t"})
		b.builder.byteLimit = 1 + b.builder.estimatedBytes
		b.Create(testEntity{Tenant: "t"})
		result, err := b.Execute(context.Background())
		if !errors.Is(err, ErrValidation) || len(result.Items) != 1 || len(f.sizes) != 0 {
			t.Fatalf("items=%d calls=%v err=%v", len(result.Items), f.sizes, err)
		}
	})
}
func TestBulkCancellationBeforeGrouping(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	b := g.Bulk()
	for i := range 50 {
		b.Create(testEntity{Tenant: fmt.Sprintf("t%d", i)})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := b.Execute(ctx)
	if !errors.Is(err, context.Canceled) || len(f.sizes) != 0 || len(result.Items) != 50 {
		t.Fatalf("items=%d calls=%v err=%v", len(result.Items), f.sizes, err)
	}
	for i, item := range result.Items {
		if !errors.Is(item.Err, context.Canceled) {
			t.Fatalf("item %d: %v", i, item.Err)
		}
	}
}
func TestBulkCancellationStopsDispatch(t *testing.T) {
	g, _ := testGalaxy(t)
	ctx, cancel := context.WithCancel(context.Background())
	f := &chunkFake{cancel: cancel}
	g.container = f
	b := g.Bulk()
	for i := range 50 {
		b.Create(testEntity{Tenant: fmt.Sprintf("t%d", i)})
	}
	result, err := b.Execute(ctx)
	if !errors.Is(err, context.Canceled) || len(f.sizes) == 0 || len(f.sizes) > 4 {
		t.Fatalf("calls=%v err=%v", f.sizes, err)
	}
	for i, item := range result.Items {
		if item.Status == 0 && !errors.Is(item.Err, context.Canceled) {
			t.Fatalf("unattempted item %d: %v", i, item.Err)
		}
	}
}
func TestPartitionIdentitySeparatesComponents(t *testing.T) {
	if partitionIdentity([]string{"ab", "c"}) == partitionIdentity([]string{"a", "bc"}) {
		t.Fatal("component boundaries collided")
	}
	if partitionIdentity([]string{string([]byte{0xff})}) == partitionIdentity([]string{"�"}) {
		t.Fatal("invalid UTF-8 collided")
	}
	if partitionIdentity([]string{"tenant", "region"}) != partitionIdentity([]string{"tenant", "region"}) {
		t.Fatal("equal components produced distinct identities")
	}
	if partitionIdentity([]string{"tenant"}) == partitionIdentity([]string{"tenant", ""}) {
		t.Fatal("missing component collided with an empty component")
	}
}

func TestBulkAdmissionIncludesRoutingBytes(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	b := g.Bulk()
	b.builder.byteLimit = 256
	key := []string{strings.Repeat("x", 128)}
	result, err := b.Read("one", key).Read("two", key).Execute(t.Context())
	if !errors.Is(err, ErrValidation) || len(result.Items) != 1 || len(f.sizes) != 0 {
		t.Fatalf("items=%d calls=%v err=%v", len(result.Items), f.sizes, err)
	}
}
func TestBatchFailuresAndSize(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{status: 409}
	g.container = f
	result, err := g.Atomic("t").Read("id").Execute(context.Background())
	if !errors.Is(err, ErrConflict) || !errors.Is(result.Items[0].Err, ErrConflict) {
		t.Fatalf("%v %+v", err, result)
	}
	rolledBack := &batchFake{failure: true}
	g.container = rolledBack
	result, err = g.Atomic("t").Read("id").Execute(context.Background())
	if err == nil || result.Items[0].Committed || result.Items[0].DecodeError != nil || result.Items[0].Err == nil {
		t.Fatalf("rollback: %v %+v", err, result)
	}
	b := g.Atomic("t")
	for range 2 {
		b.Create(testEntity{Base: Base{ID: strings.Repeat("a", 1024*1024)}, Tenant: "t"})
	}
	before := len(f.sizes)
	if _, err = b.Execute(context.Background()); !errors.Is(err, ErrValidation) || len(f.sizes) != before {
		t.Fatalf("oversize: %v", err)
	}
}
func TestBatchAllOperations(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &chunkFake{}
	g.container = f
	b := g.Atomic("t").Create(testEntity{Tenant: "t"}).Replace(testEntity{Base: Base{ID: "replace"}, Tenant: "t"}, IfMatch("etag")).Upsert(testEntity{Tenant: "t"}).Remove("remove", IfMatch("etag")).Read("read").Patch("patch", func(p *Patch[testEntity]) { p.Set("tenant", "t") })
	result, err := b.Execute(context.Background())
	if err != nil || len(result.Items) != 6 {
		t.Fatalf("%v %+v", err, result)
	}
}

func TestPreflightErrorsMarkEveryIncludedItem(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &batchFake{}
	g.container = f
	assertRejected := func(t *testing.T, result BatchResult[testEntity], err error, want int) {
		t.Helper()
		if !errors.Is(err, ErrValidation) || len(result.Items) != want {
			t.Fatalf("items=%d err=%v", len(result.Items), err)
		}
		for i, item := range result.Items {
			if item.Err != err || item.Status != 0 {
				t.Fatalf("item %d: status=%d err=%v, overall %v", i, item.Status, item.Err, err)
			}
		}
		if f.calls != 0 {
			t.Fatal("preflight reached network")
		}
	}
	t.Run("sticky atomic", func(t *testing.T) {
		b := g.Atomic("t").Create(testEntity{Tenant: "t"}).Create(testEntity{Tenant: "other"})
		result, err := b.Execute(context.Background())
		assertRejected(t, result, err, 1)
	})
	t.Run("sticky bulk", func(t *testing.T) {
		b := g.Bulk().Create(testEntity{Tenant: "t"}).Read("invalid/id", []string{"t"})
		result, err := b.Execute(context.Background())
		assertRejected(t, result, err, 1)
	})
	t.Run("operation count", func(t *testing.T) {
		b := g.Atomic("t")
		for range 100 {
			b.Create(testEntity{Tenant: "t"})
		}
		b.Patch("extra", func(p *Patch[testEntity]) {
			t.Error("patch callback ran after reaching the operation limit")
			p.Set("tenant", "t")
		})
		result, err := b.Execute(context.Background())
		assertRejected(t, result, err, 100)
	})
	t.Run("payload limit", func(t *testing.T) {
		b := g.Atomic("t")
		for range 2 {
			b.Create(testEntity{Base: Base{ID: strings.Repeat("a", 1024*1024)}, Tenant: "t"})
		}
		b.Patch("extra", func(p *Patch[testEntity]) {
			t.Error("patch callback ran after exceeding the payload limit")
			p.Set("tenant", "t")
		})
		result, err := b.Execute(context.Background())
		assertRejected(t, result, err, 1)
	})
}

type bulkCacheFake struct {
	fakeContainer
	reads     int
	responses []azcosmos.TransactionalBatchResponse
	next      int
}

func (f *bulkCacheFake) ReadItem(ctx context.Context, pk azcosmos.PartitionKey, id string, o *azcosmos.ItemOptions) (azcosmos.ItemResponse, error) {
	f.reads++
	return f.fakeContainer.ReadItem(ctx, pk, id, o)
}

func (f *bulkCacheFake) NewTransactionalBatch(azcosmos.PartitionKey) azcosmos.TransactionalBatch {
	return azcosmos.TransactionalBatch{}
}

func (f *bulkCacheFake) ExecuteTransactionalBatch(context.Context, azcosmos.TransactionalBatch, *azcosmos.TransactionalBatchOptions) (azcosmos.TransactionalBatchResponse, error) {
	resp := f.responses[f.next]
	f.next++
	return resp, nil
}

func TestBulkTargetedCacheEvictionOnPartialSuccess(t *testing.T) {
	g, _ := testGalaxy(t)
	g.options.cache = cache.New(10, time.Minute)
	f := &bulkCacheFake{}
	g.container = f
	ctx := context.Background()

	// Warm p1 (mutated in batch), p2 (failed in batch), and p3 (unrelated).
	f.body = []byte(`{"id":"p1","tenant":"t"}`)
	if _, _, err := g.Get(ctx, "p1", []string{"t"}); err != nil {
		t.Fatal(err)
	}
	f.body = []byte(`{"id":"p2","tenant":"t"}`)
	if _, _, err := g.Get(ctx, "p2", []string{"t"}); err != nil {
		t.Fatal(err)
	}
	f.body = []byte(`{"id":"p3","tenant":"keep"}`)
	if _, _, err := g.Get(ctx, "p3", []string{"t"}); err != nil {
		t.Fatal(err)
	}

	// Partial success in same partition where p1 succeeds (200) and p2 fails (412).
	f.responses = []azcosmos.TransactionalBatchResponse{
		{Success: false, OperationResults: []azcosmos.TransactionalBatchResult{
			{StatusCode: 200},
			{StatusCode: 412},
		}},
	}
	_, _ = g.Bulk().
		Replace(testEntity{Base: Base{ID: "p1"}, Tenant: "t"}).
		Remove("p2", []string{"t"}).
		Execute(ctx)

	readsBefore := f.reads
	got3, _, err := g.Get(ctx, "p3", []string{"t"})
	if err != nil || got3.Tenant != "keep" || f.reads != readsBefore {
		t.Fatalf("expected unrelated p3 to remain cached, got %+v err=%v reads=%d->%d", got3, err, readsBefore, f.reads)
	}
	f.body = []byte(`{"id":"p1","tenant":"fresh1"}`)
	got1, _, err := g.Get(ctx, "p1", []string{"t"})
	if err != nil || got1.Tenant != "fresh1" {
		t.Fatalf("expected p1 evicted, got %+v err=%v", got1, err)
	}
	f.body = []byte(`{"id":"p2","tenant":"fresh2"}`)
	got2, _, err := g.Get(ctx, "p2", []string{"t"})
	if err != nil || got2.Tenant != "fresh2" {
		t.Fatalf("expected p2 evicted on partial failure, got %+v err=%v", got2, err)
	}
}

func TestBatchConditionalPatchBudgetAndPreconditionFailed(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &bulkCacheFake{}
	g.container = f

	// Condition bytes count toward the 2 MiB atomic batch size budget.
	largeVal := strings.Repeat("a", 1024*1024)
	b := g.Atomic("t").
		Patch("id1", func(p *Patch[testEntity]) {
			p.Set("tenant", "t").Condition(func(c *PatchCondition[testEntity]) { c.Eq("tenant", largeVal) })
		}).
		Patch("id2", func(p *Patch[testEntity]) {
			p.Set("tenant", "t").Condition(func(c *PatchCondition[testEntity]) { c.Eq("tenant", largeVal) })
		})
	res, err := b.Execute(context.Background())
	if !errors.Is(err, ErrValidation) || len(res.Items) != 1 || f.next != 0 {
		t.Fatalf("expected batch budget rejection before transport, items=%d err=%v calls=%d", len(res.Items), err, f.next)
	}

	// Unmet condition (412) matches ErrPreconditionFailed in Atomic and Bulk results.
	f.responses = []azcosmos.TransactionalBatchResponse{
		{Success: false, OperationResults: []azcosmos.TransactionalBatchResult{{StatusCode: 412}}},
		{Success: false, OperationResults: []azcosmos.TransactionalBatchResult{{StatusCode: 412}}},
	}
	atomicRes, atomicErr := g.Atomic("t").Patch("id1", func(p *Patch[testEntity]) {
		p.Set("tenant", "t2").Condition(func(c *PatchCondition[testEntity]) { c.Eq("tenant", "t1") })
	}).Execute(context.Background())
	if !errors.Is(atomicErr, ErrPreconditionFailed) || !errors.Is(atomicRes.Items[0].Err, ErrPreconditionFailed) || atomicRes.Items[0].Committed || atomicRes.Items[0].Status != 412 {
		t.Fatalf("expected ErrPreconditionFailed for atomic patch, res=%+v err=%v", atomicRes, atomicErr)
	}

	bulkRes, bulkErr := g.Bulk().Patch("id1", []string{"t"}, func(p *Patch[testEntity]) {
		p.Set("tenant", "t2").Condition(func(c *PatchCondition[testEntity]) { c.Eq("tenant", "t1") })
	}).Execute(context.Background())
	if !errors.Is(bulkErr, ErrPreconditionFailed) || !errors.Is(bulkRes.Items[0].Err, ErrPreconditionFailed) || bulkRes.Items[0].Committed || bulkRes.Items[0].Status != 412 {
		t.Fatalf("expected ErrPreconditionFailed for bulk patch, res=%+v err=%v", bulkRes, bulkErr)
	}
}

type batchWireTransport struct {
	bodies [][]byte
}

func (t *batchWireTransport) Do(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		body := `{}`
		if strings.Contains(req.URL.Path, "pkranges") {
			body = `{"PartitionKeyRanges":[{"id":"0","minInclusive":"","maxExclusive":"FF"}]}`
		} else if strings.Contains(req.URL.Path, "/colls/") {
			body = `{"id":"col","partitionKey":{"paths":["/tenant"],"kind":"Hash"}}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    req,
		}, nil
	}
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		t.bodies = append(t.bodies, b)
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(`[{"statusCode":200}]`))),
		Request:    req,
	}, nil
}

func TestBatchConditionalPatchWireSerialization(t *testing.T) {
	tr := &batchWireTransport{}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	cred, err := azcosmos.NewKeyCredential(key)
	if err != nil {
		t.Fatal(err)
	}
	client, err := azcosmos.NewClientWithKey("https://localhost:8081", cred, &azcosmos.ClientOptions{
		ClientOptions: azcore.ClientOptions{Transport: tr},
	})
	if err != nil {
		t.Fatal(err)
	}
	container, err := client.NewContainer("db", "col")
	if err != nil {
		t.Fatal(err)
	}
	m, err := inspectEntity[testEntity]()
	if err != nil {
		t.Fatal(err)
	}
	g := &Galaxy[testEntity]{container: container, metadata: m}

	hostile := "a\"b\\c\nd"
	res, err := g.Atomic("t").Patch("id1", func(p *Patch[testEntity]) {
		p.Set("tenant", "t2").Condition(func(c *PatchCondition[testEntity]) {
			c.Eq("tenant", hostile)
		})
	}).Execute(context.Background())
	if err != nil || !res.Items[0].Committed {
		t.Fatalf("expected committed batch patch, res=%+v err=%v", res, err)
	}
	if len(tr.bodies) != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", len(tr.bodies))
	}
	var ops []struct {
		OperationType string `json:"operationType"`
		ID            string `json:"id"`
		ResourceBody  struct {
			Condition  string           `json:"condition"`
			Operations []map[string]any `json:"operations"`
		} `json:"resourceBody"`
	}
	if err := json.Unmarshal(tr.bodies[0], &ops); err != nil {
		t.Fatalf("invalid batch wire JSON: %v\nbody: %s", err, tr.bodies[0])
	}
	if len(ops) != 1 || ops[0].OperationType != "Patch" || ops[0].ID != "id1" {
		t.Fatalf("unexpected batch wire op: %+v", ops)
	}
	wantHostile, _ := json.Marshal(hostile)
	wantCond := `from c where c["tenant"] = ` + string(wantHostile)
	if ops[0].ResourceBody.Condition != wantCond {
		t.Fatalf("batch wire condition mismatch:\ngot:  %s\nwant: %s", ops[0].ResourceBody.Condition, wantCond)
	}
}

type mutableKeyEntity struct {
	Base
	pk []string
}

func (e mutableKeyEntity) PartitionKeyValues() []string { return e.pk }

func TestBatchPartitionKeyerSnapshotBeforeMutation(t *testing.T) {
	m, err := inspectEntity[mutableKeyEntity]()
	if err != nil {
		t.Fatal(err)
	}
	m, err = m.withPartitionKeyCount(1)
	if err != nil {
		t.Fatal(err)
	}
	f := &bulkCacheFake{}
	g := &Galaxy[mutableKeyEntity]{
		container: f,
		metadata:  m,
		options:   galaxyOptions{cache: cache.New(10, time.Minute), partitionKeyCount: 1},
	}
	ctx := context.Background()

	f.body = []byte(`{"id":"doc1"}`)
	if _, _, err := g.Get(ctx, "doc1", []string{"t"}); err != nil {
		t.Fatal(err)
	}

	pk := []string{"t"}
	batch := g.Atomic("t").Replace(mutableKeyEntity{Base: Base{ID: "doc1"}, pk: pk})
	pk[0] = "mutated"

	f.responses = []azcosmos.TransactionalBatchResponse{
		{Success: true, OperationResults: []azcosmos.TransactionalBatchResult{{StatusCode: 200}}},
	}
	if _, err := batch.Execute(ctx); err != nil {
		t.Fatal(err)
	}

	readsBefore := f.reads
	if _, _, err := g.Get(ctx, "doc1", []string{"t"}); err != nil {
		t.Fatal(err)
	}
	if f.reads != readsBefore+1 {
		t.Fatalf("expected cache entry for original partition key to be evicted, reads=%d->%d", readsBefore, f.reads)
	}
}
