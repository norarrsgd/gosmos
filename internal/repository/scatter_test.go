package repository

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/query"
)

type scatterFake struct {
	fakeContainer
	calls atomic.Int32
	pages map[string][]string
	err   error
	sql   func(string)
}

func (f *scatterFake) NewQueryItemsPager(sql string, key azcosmos.PartitionKey, _ *azcosmos.QueryOptions) *runtime.Pager[azcosmos.QueryItemsResponse] {
	if f.sql != nil {
		f.sql(sql)
	}
	return runtime.NewPager(runtime.PagingHandler[azcosmos.QueryItemsResponse]{
		More: func(page azcosmos.QueryItemsResponse) bool { return page.ContinuationToken != nil },
		Fetcher: func(_ context.Context, previous *azcosmos.QueryItemsResponse) (azcosmos.QueryItemsResponse, error) {
			f.calls.Add(1)
			if previous != nil {
				return azcosmos.QueryItemsResponse{}, f.err
			}
			response := azcosmos.QueryItemsResponse{Response: azcosmos.Response{RequestCharge: 2}}
			for partition, rows := range f.pages {
				if reflect.DeepEqual(azcosmos.NewPartitionKeyString(partition), key) {
					for _, row := range rows {
						response.Items = append(response.Items, []byte(row))
					}
				}
			}
			if f.err != nil {
				next := "next"
				response.ContinuationToken = &next
			}
			return response, nil
		},
	})
}

func TestScatterOrderedTopAndGet(t *testing.T) {
	f := &scatterFake{pages: map[string][]string{
		"a": {`{"id":"a","score":9}`, `{"id":"c","score":3}`},
		"b": {`{"id":"b","score":7}`, `{"id":"d","score":1}`},
	}}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
		t.Fatal(err)
	}
	keys := [][]string{{"b"}, {"a"}}
	o := g.Query().AcrossPartitions(keys).OrderByDescending("score")
	rows, gravity, err := o.Top(3).List(t.Context())
	if err != nil || len(rows) != 3 || rows[0].ID != "a" || rows[1].ID != "b" || rows[2].ID != "c" || gravity.RU != 4 {
		t.Fatalf("rows=%v RU=%v err=%v", rows, gravity.RU, err)
	}
	row, _, err := o.Get(t.Context())
	if err != nil || row.ID != "a" {
		t.Fatalf("row=%v err=%v", row, err)
	}
}

func TestScatterAggregates(t *testing.T) {
	data, err := os.ReadFile("../../testdata/execution/scatter-aggregates.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name      string
		Aggregate query.Aggregate
		A, B      []json.RawMessage
		Want      map[string]json.RawMessage
	}
	if err := json.Unmarshal(data, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("invalid execution fixtures: %v", err)
	}
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			f := &scatterFake{pages: make(map[string][]string), sql: func(sql string) {
				if test.Aggregate != query.Count && !strings.Contains(sql, `c["score"] AS value`) {
					t.Errorf("incorrect partial input query: %s", sql)
				}
			}}
			for _, row := range test.A {
				f.pages["a"] = append(f.pages["a"], string(row))
			}
			for _, row := range test.B {
				f.pages["b"] = append(f.pages["b"], string(row))
			}
			g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
			if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
				t.Fatal(err)
			}
			o := g.Query().AcrossPartitions([][]string{{"a"}, {"b"}, {"empty"}}).Project(func(p *query.ProjectionBuilder) {
				p.Aggregate("result", "score", test.Aggregate)
			})
			rows, _, err := ListAs[map[string]json.RawMessage](t.Context(), o)
			if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], test.Want) {
				t.Fatalf("rows=%v err=%v", rows, err)
			}
		})
	}
}

func TestScatterBudgetIsFailClosed(t *testing.T) {
	f := &scatterFake{pages: map[string][]string{"a": {`{"id":"a"}`, `{"id":"b"}`}}}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{MaxResults: 1})(&g.options); err != nil {
		t.Fatal(err)
	}
	rows, gravity, err := g.Query().AcrossPartitions([][]string{{"a"}}).List(t.Context())
	if rows != nil || gravity.RU != 2 || !errors.Is(err, ErrQueryBudget) {
		t.Fatalf("rows=%v gravity=%+v err=%v", rows, gravity, err)
	}
}

func TestAcrossPartitionsList(t *testing.T) {
	f := &scatterFake{pages: map[string][]string{
		"a": {`{"id":"a"}`},
		"b": {`{"id":"b"}`},
	}}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
		t.Fatal(err)
	}
	keys := [][]string{{"a"}, {"b"}, {"a"}}
	o := g.Query().AcrossPartitions(keys)
	keys[0][0] = "outside"
	rows, gravity, err := o.List(t.Context())
	if err != nil || len(rows) != 2 || rows[0].ID != "a" || rows[1].ID != "b" || gravity.RU != 4 || f.calls.Load() != 2 {
		t.Fatalf("rows=%v RU=%v calls=%v err=%v", rows, gravity.RU, f.calls.Load(), err)
	}
}

func TestAcrossPartitionsRejectsBeforeTransport(t *testing.T) {
	f := &scatterFake{}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{MaxPartitions: 2})(&g.options); err != nil {
		t.Fatal(err)
	}
	for name, o := range map[string]*Orbit[testQueryEntity]{
		"empty":                     g.Query().AcrossPartitions(nil),
		"invalid later key":         g.Query().AcrossPartitions([][]string{{"a"}, {"b", "extra"}}),
		"too many duplicate inputs": g.Query().AcrossPartitions([][]string{{"a"}, {"a"}, {"a"}}),
		"single then multi":         g.Query().InPartition("a").AcrossPartitions([][]string{{"a"}}),
		"multi then single":         g.Query().AcrossPartitions([][]string{{"a"}}).InPartition("a"),
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := o.List(t.Context()); !errors.Is(err, ErrValidation) {
				t.Fatal(err)
			}
		})
	}
	if _, _, err := g.Query().AcrossPartitions([][]string{{"a"}}).Paged(t.Context(), query.Page{Size: 1}); !errors.Is(err, ErrUnsupportedCrossPartition) {
		t.Fatal(err)
	}
	g.options.crossPartition = false
	if _, _, err := g.Query().AcrossPartitions([][]string{{"a"}}).List(t.Context()); !errors.Is(err, ErrUnsupportedCrossPartition) {
		t.Fatal(err)
	}
	if f.calls.Load() != 0 {
		t.Fatalf("unexpected page calls: %d", f.calls.Load())
	}
}

func TestAcrossPartitionsFailureReturnsNoRows(t *testing.T) {
	transportErr := errors.New("query page failed")
	f := &scatterFake{err: transportErr, pages: map[string][]string{"a": {`{"id":"partial"}`}}}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
		t.Fatal(err)
	}
	rows, gravity, err := g.Query().AcrossPartitions([][]string{{"a"}}).List(t.Context())
	if rows != nil || gravity.RU != 2 || gravity.ContinuationToken != "" || !errors.Is(err, transportErr) {
		t.Fatalf("rows=%v gravity=%+v err=%v", rows, gravity, err)
	}
}

func TestSortingAliasAPIs(t *testing.T) {
	f := &scatterFake{}
	g := &Galaxy[testQueryEntity]{container: f, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithScatterGather(ScatterGatherOptions{})(&g.options); err != nil {
		t.Fatal(err)
	}
	join := query.JoinOptions{Alias: "t", ArrayPath: "tags", Columns: []string{"name"}}
	const want = `SELECT c["id"], t["name"] FROM c JOIN t IN c["tags"] ORDER BY t["name"] ASC, c["id"] DESC`
	fluent, err := g.Query().Select("id").Join(join).OrderBy("name", "t").OrderByDescending("id").GenerateQuery()
	if err != nil || fluent.Text != want {
		t.Fatalf("fluent %q %v", fluent.Text, err)
	}
	declarative, err := g.GenerateQuery(nil, ListOptions{
		Columns: query.ColumnOptions{Names: []string{"id"}, Join: &join},
		Sorting: []query.Sorting{{Column: "name", Alias: "t"}, {Column: "id", Direction: query.Desc}},
	})
	if err != nil || declarative.Text != want {
		t.Fatalf("declarative %q %v", declarative.Text, err)
	}
	_, _, err = g.Query().AcrossPartitions([][]string{{"a"}, {"b"}}).Join(join).OrderBy("name", "t").List(t.Context())
	if !errors.Is(err, ErrUnsupportedCrossPartition) {
		t.Fatalf("scatter: %v", err)
	}
}
