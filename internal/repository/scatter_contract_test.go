package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/query"
)

type scatterTransport struct {
	fakeContainer
	fetch func(context.Context, azcosmos.PartitionKey, int, *azcosmos.QueryOptions) (azcosmos.QueryItemsResponse, error)
}

func (s scatterTransport) NewQueryItemsPager(_ string, key azcosmos.PartitionKey, opts *azcosmos.QueryOptions) *runtime.Pager[azcosmos.QueryItemsResponse] {
	return runtime.NewPager(runtime.PagingHandler[azcosmos.QueryItemsResponse]{
		More: func(page azcosmos.QueryItemsResponse) bool { return page.ContinuationToken != nil },
		Fetcher: func(ctx context.Context, previous *azcosmos.QueryItemsResponse) (azcosmos.QueryItemsResponse, error) {
			index := 0
			if previous != nil {
				index, _ = strconv.Atoi(*previous.ContinuationToken)
			}
			return s.fetch(ctx, key, index, opts)
		},
	})
}

func scatterPage(index int, rows ...string) azcosmos.QueryItemsResponse {
	page := azcosmos.QueryItemsResponse{Response: azcosmos.Response{RequestCharge: 1}}
	if index > 0 {
		next := strconv.Itoa(index)
		page.ContinuationToken = &next
	}
	for _, row := range rows {
		page.Items = append(page.Items, []byte(row))
	}
	return page
}

func TestScatterOrderedRespectsGlobalTopAcrossEmptyPages(t *testing.T) {
	var observed ScatterGatherDiagnostics
	f := scatterTransport{fetch: func(_ context.Context, key azcosmos.PartitionKey, i int, opts *azcosmos.QueryOptions) (azcosmos.QueryItemsResponse, error) {
		if len(opts.QueryParameters) != 1 || opts.QueryParameters[0].Value != "open" {
			t.Errorf("filters lost during execution: %+v", opts.QueryParameters)
		}
		if reflect.DeepEqual(key, azcosmos.NewPartitionKeyString("a")) {
			switch i {
			case 0:
				return scatterPage(1), nil
			case 1:
				return scatterPage(2, `{"id":"a","score":9}`), nil
			case 2:
				return scatterPage(3, `{"id":"b","score":8}`), nil
			}
		} else if i == 0 {
			return scatterPage(1, `{"id":"c","score":7}`), nil
		}
		t.Error("fetched data after global TOP was satisfied")
		return scatterPage(0), nil
	}}
	g := &Galaxy[testQueryEntity]{container: &f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{Observe: func(d ScatterGatherDiagnostics) { observed = d }})(&g.options); err != nil {
		t.Fatal(err)
	}
	rows, gravity, err := g.Query().AcrossPartitions([][]string{{"a"}, {"b"}}).
		Cluster(func(c *ClusterBuilder) { c.Eq("status", "open") }).OrderByDescending("score").Top(2).List(t.Context())
	if err != nil || len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" || gravity.RU != 4 || gravity.ContinuationToken != "" {
		t.Fatalf("rows=%v gravity=%+v err=%v", rows, gravity, err)
	}
	if observed.RequestedPartitions != 2 || observed.ExhaustedPartitions != 0 || observed.Pages != 4 || observed.RU != 4 {
		t.Fatal(observed)
	}
}

func TestScatterFailureCancelsActiveHierarchicalQueries(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	entered := make(chan struct{})
	failed := errors.New("partition failure")
	var calls atomic.Int32
	expected := azcosmos.NewPartitionKeyString("tenant").AppendString("r").AppendString("a")
	f := scatterTransport{fetch: func(ctx context.Context, key azcosmos.PartitionKey, _ int, _ *azcosmos.QueryOptions) (azcosmos.QueryItemsResponse, error) {
		calls.Add(1)
		if reflect.DeepEqual(key, expected) {
			close(entered)
			<-ctx.Done()
			return azcosmos.QueryItemsResponse{}, ctx.Err()
		}
		select {
		case <-ctx.Done():
			return azcosmos.QueryItemsResponse{}, ctx.Err()
		case <-entered:
		}
		return azcosmos.QueryItemsResponse{}, failed
	}}
	m, err := inspectEntity[hierarchicalQueryEntity]()
	if err != nil {
		t.Fatal(err)
	}
	g := &Galaxy[hierarchicalQueryEntity]{container: &f, metadata: m, options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{MaxConcurrency: 2})(&g.options); err != nil {
		t.Fatal(err)
	}
	rows, gravity, err := g.Query().AcrossPartitions([][]string{{"tenant", "r", "a"}, {"tenant", "r", "b"}, {"tenant", "r", "c"}}).List(ctx)
	if rows != nil || !errors.Is(err, failed) || calls.Load() != 2 || gravity.ContinuationToken != "" {
		t.Fatalf("rows=%v calls=%d gravity=%+v err=%v", rows, calls.Load(), gravity, err)
	}
}

func TestScatterNumericDomainAndPrecision(t *testing.T) {
	for _, row := range []string{
		`{"value":null}`, `{"value":"7"}`, `{"value":true}`, `{"value":1.5}`,
		`{"value":9007199254740992}`, `{"value":1e1000000}`, `{"value":`,
	} {
		t.Run(row, func(t *testing.T) {
			f := &scatterFake{pages: map[string][]string{"a": {row}}}
			g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
			if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
				t.Fatal(err)
			}
			o := g.Query().AcrossPartitions([][]string{{"a"}}).Project(func(p *query.ProjectionBuilder) {
				p.Aggregate("result", "score", query.Sum)
			})
			rows, gravity, err := ListAs[map[string]json.RawMessage](t.Context(), o)
			if rows != nil || gravity.RU != 2 || !errors.Is(err, ErrUnsupportedCrossPartition) {
				t.Fatalf("rows=%v gravity=%+v err=%v", rows, gravity, err)
			}
		})
	}
}

func FuzzScatterScope(f *testing.F) {
	f.Add("tenant", "region", "user")
	f.Add(string([]byte{0xff}), "region", "user")
	f.Fuzz(func(t *testing.T, key, region, user string) {
		m, err := inspectEntity[hierarchicalQueryEntity]()
		if err != nil {
			t.Fatal(err)
		}
		parts := []string{key, region, user}
		if err := m.validateScatterKey(parts); err == nil {
			for _, part := range parts {
				if !utf8.ValidString(part) || len(part) > 2048 {
					t.Fatal("invalid accepted scope")
				}
			}
			if partitionIdentity(parts) == partitionIdentity([]string{key + region, user}) {
				t.Fatal("different key widths collided")
			}
		}
	})
}

func FuzzScatterNumeric(f *testing.F) {
	for _, raw := range []string{"0", "-1", "9007199254740991", "9007199254740992", "3e123456789", "null", `"2"`} {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		n, err := exactQueryInteger(json.RawMessage(raw))
		if err == nil && (n < -maxExactQueryInteger || n > maxExactQueryInteger) {
			t.Fatal("value escaped exact integer domain")
		}
	})
}

func FuzzScatterOrderedMerge(f *testing.F) {
	f.Add([]byte{9, 1}, []byte{7, 4}, uint8(3))
	f.Add([]byte{}, []byte{2, 2}, uint8(1))
	f.Fuzz(func(t *testing.T, a, b []byte, limit uint8) {
		fake := &scatterFake{pages: make(map[string][]string)}
		var want []int
		for _, partition := range []struct {
			name string
			data []byte
		}{{"a", a}, {"b", b}} {
			values := slices.Clone(partition.data[:min(16, len(partition.data))])
			slices.Sort(values)
			for _, v := range values {
				fake.pages[partition.name] = append(fake.pages[partition.name], fmt.Sprintf(`{"score":%d}`, v))
				want = append(want, int(v))
			}
		}
		slices.Sort(want)
		top := 1 + int(limit%32)
		want = want[:min(top, len(want))]
		g := &Galaxy[testQueryEntity]{container: fake, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
		if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
			t.Fatal(err)
		}
		type row struct{ Score int }
		o := g.Query().AcrossPartitions([][]string{{"a"}, {"b"}}).OrderBy("score").Top(top)
		got, _, err := ListAs[row](t.Context(), o)
		if err != nil || len(got) != len(want) {
			t.Fatalf("got=%v want=%v err=%v", got, want, err)
		}
		for i, row := range got {
			if row.Score != want[i] {
				t.Fatalf("got=%v want=%v", got, want)
			}
		}
	})
}

func BenchmarkScatterOrderedTop(b *testing.B) {
	for _, size := range []int{4, 32, 100} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			keys := make([][]string, size)
			f := &scatterFake{pages: make(map[string][]string, size)}
			for i := range keys {
				k := strconv.Itoa(i)
				keys[i] = []string{k}
				f.pages[k] = []string{fmt.Sprintf(`{"id":"%d","score":%d}`, i, i)}
			}
			m, err := inspectEntity[testQueryEntity]()
			if err != nil {
				b.Fatal(err)
			}
			g := &Galaxy[testQueryEntity]{container: f, metadata: m, options: galaxyOptions{crossPartition: true}}
			if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, _, err := g.Query().AcrossPartitions(keys).OrderByDescending("score").Top(3).List(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkScatterAggregateReduction(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		var total partialAggregate
		for range 100 {
			var local partialAggregate
			for n := range 1000 {
				if err := local.add(int64(n), query.Avg); err != nil {
					b.Fatal(err)
				}
			}
			if err := total.merge(local); err != nil {
				b.Fatal(err)
			}
		}
		if total.count != 100000 || total.sum != 49950000 {
			b.Fatal(total)
		}
	}
}
