package query

import (
	"math"
	"reflect"
	"strings"
	"testing"
)

func sql(t *testing.T, in Input) (string, Statement) {
	t.Helper()
	s, e := Build(in)
	if e != nil {
		t.Fatal(e)
	}
	n, _ := Normalize(s.Text)
	return n, s
}
func TestPredicates(t *testing.T) {
	cases := []struct {
		op    Operator
		value any
		want  string
	}{
		{Eq, "x", `c["a"]["b"] = @p0`}, {NotEq, 1, `c["a"]["b"] != @p0`}, {Gt, 1, `c["a"]["b"] > @p0`}, {Gte, 1, `c["a"]["b"] >= @p0`}, {Lt, 1, `c["a"]["b"] < @p0`}, {Lte, 1, `c["a"]["b"] <= @p0`},
		{In, "x", `ARRAY_CONTAINS(c["a"]["b"], @p0)`}, {NotIn, "x", `NOT ARRAY_CONTAINS(c["a"]["b"], @p0)`}, {Contains, []string{"x"}, `ARRAY_CONTAINS(@p0, c["a"]["b"])`}, {NotContains, []int{1}, `NOT ARRAY_CONTAINS(@p0, c["a"]["b"])`},
		{Len, 2, `ARRAY_LENGTH(c["a"]["b"]) = @p0`}, {Like, "x%", `c["a"]["b"] LIKE @p0`}, {NotLike, "x%", `c["a"]["b"] NOT LIKE @p0`},
		{Defined, nil, `IS_DEFINED(c["a"]["b"])`}, {NotDefined, nil, `NOT IS_DEFINED(c["a"]["b"])`}, {IsNull, nil, `IS_NULL(c["a"]["b"])`}, {IsString, nil, `IS_STRING(c["a"]["b"])`},
		{StartsWith, "x", `STARTSWITH(c["a"]["b"], @p0)`}, {StringContains, "x", `CONTAINS(c["a"]["b"], @p0)`}, {StringEquals, "x", `STRINGEQUALS(c["a"]["b"], @p0)`},
		{FTContains, "x", `FullTextContains(c["a"]["b"], @p0)`}, {NotFTContains, "x", `NOT FullTextContains(c["a"]["b"], @p0)`}, {FTContainsAll, []string{"x"}, `FullTextContainsAll(c["a"]["b"], @p0)`}, {NotFTContainsAll, []string{"x"}, `NOT FullTextContainsAll(c["a"]["b"], @p0)`}, {FTContainsAny, []string{"x"}, `FullTextContainsAny(c["a"]["b"], @p0)`}, {NotFTContainsAny, []string{"x"}, `NOT FullTextContainsAny(c["a"]["b"], @p0)`},
	}
	for _, c := range cases {
		t.Run(string(c.op), func(t *testing.T) {
			n, s := sql(t, Input{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "a.b", Operator: c.op, Value: c.value}}}}})
			if n != "SELECT * FROM c WHERE ("+c.want+")" {
				t.Fatal(n)
			}
			if c.value == nil && len(s.Params) != 0 {
				t.Fatal(s.Params)
			}
			if c.value != nil && !reflect.DeepEqual(s.Params[0].Value, c.value) {
				t.Fatal(s.Params)
			}
		})
	}
}
func TestComposition(t *testing.T) {
	n, s := sql(t, Input{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "title", Operator: StringContains, Value: "%;' --", IgnoreCase: true}, {Column: "shares", Operator: In, Value: map[string]any{"id": "a"}, PartialMatch: true, Where: Or}}}, {Where: Or, Catalysts: []Catalyst{Compare(ArrayLength("events"), Gt, Field("queued", "share"))}}}})
	want := `SELECT * FROM c WHERE (CONTAINS(c["title"], @p0, true) OR ARRAY_CONTAINS(c["shares"], @p1, true)) OR (ARRAY_LENGTH(c["events"]) > share["queued"])`
	if n != want || len(s.Params) != 2 {
		t.Fatalf("%s %+v", n, s.Params)
	}
}
func TestProjectionAndSnapshot(t *testing.T) {
	b := new(ProjectionBuilder).Object("data", func(b *ProjectionBuilder) {
		b.Field("OwnerName", "data.owner").Object("nested", func(b *ProjectionBuilder) { b.Field(`quote"key`, "data.ticketId") })
	})
	p := b.Build()
	b.Field("extra", "x")
	n, _ := sql(t, Input{Columns: ColumnOptions{Names: []string{"id"}, Projection: &p}})
	if n != `SELECT c["id"], {"OwnerName": c["data"]["owner"], "nested": {"quote\u0022key": c["data"]["ticketId"]}} AS data FROM c` {
		t.Fatal(n)
	}
}
func TestAggregatesJoinGroup(t *testing.T) {
	n, s := sql(t, Input{Columns: ColumnOptions{Names: []string{"status"}, Top: 5, IsDistinct: true, Aggregates: []AggregationOption{{Column: "amount", Aggregate: Sum}}, Join: &JoinOptions{Alias: "j", ArrayPath: "items", Columns: []string{"sku"}, Aggregates: []AggregationOption{{Column: "price", Aggregate: Avg}}}}})
	want := `SELECT DISTINCT TOP 5 c["status"], SUM(c["amount"]) AS amount_Sum, j["sku"], AVG(j["price"]) AS price_Avg FROM c JOIN j IN c["items"] GROUP BY c["status"], j["sku"]`
	if n != want || !s.Shape.Aggregate || !s.Shape.Join || !s.Shape.GroupBy || s.Shape.OrderBy || !s.Shape.Top || !s.Shape.Distinct {
		t.Fatalf("%s %+v", n, s.Shape)
	}
}
func TestNestedAggregateShape(t *testing.T) {
	p := new(ProjectionBuilder).Object("data", func(b *ProjectionBuilder) { b.Field("name", "owner").Aggregate("total", "amount", Sum) }).Build()
	n, s := sql(t, Input{Columns: ColumnOptions{Projection: &p}})
	if !s.Shape.Aggregate || !s.Shape.GroupBy || !strings.HasSuffix(n, ` GROUP BY c["owner"]`) {
		t.Fatalf("%s %+v", n, s.Shape)
	}
}
func TestRanking(t *testing.T) {
	n, s := sql(t, Input{Columns: ColumnOptions{Names: []string{"id"}, Top: 5}, Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "vector", Operator: VectorDistance, Value: []float32{1, 2}}, {Column: "text", Operator: FTScore, Value: []string{"one", "two"}}}}}, Sorting: []Sorting{{Direction: Weighted, Column: "0.7, 0.3"}}})
	want := `SELECT TOP 5 c["id"], VectorDistance(c["vector"], @p0) AS vectorScore FROM c ORDER BY RANK RRF(VectorDistance(c["vector"], @p0), FullTextScore(c["text"], @p1, @p2), [0.7, 0.3])`
	if n != want || len(s.Params) != 3 || !s.Shape.RRF || !s.Shape.Vector || !s.Shape.FullText {
		t.Fatalf("%s %+v", n, s)
	}
}
func TestNormalize(t *testing.T) {
	n, names := Normalize(`SELECT "@a", '@b''@c', "x\"@d" FROM c WHERE c["@e"] = @abc AND @abc = @other`)
	if n != `SELECT "@a", '@b''@c', "x\"@d" FROM c WHERE c["@e"] = @p0 AND @p0 = @p1` || !reflect.DeepEqual(names, []string{"@abc", "@other"}) {
		t.Fatalf("%s %v", n, names)
	}
	for _, text := range []string{`SELECT * FROM c`, `SELECT c["@name"], '@a''@b', @ FROM c`} {
		if normalized, names := Normalize(text); normalized != text || names != nil {
			t.Fatalf("Normalize(%q) = %q, %v", text, normalized, names)
		}
	}
}

func TestBuildParameterNamesWithEscapedID(t *testing.T) {
	_, statement := sql(t, Input{Clusters: []Cluster{{Catalysts: []Catalyst{
		{Column: "data.score", Value: 1},
		{Column: "data.score", ID: "<id>", Operator: Defined},
		{Column: "data.score", ID: "<id>", Value: 2},
	}}}})
	want := []Param{
		{Name: "@p_8e6fa4ad746faaa11bf026147316e9cc130f922ebcbbf9467fc5dcbab4331682", Value: 1},
		{Name: "@p_4d8bc284e00c4fbbec4f2ac09639dc4883c37361775675fd07ec05cd65a86a78_1", Value: 2},
	}
	if !reflect.DeepEqual(statement.Params, want) {
		t.Fatalf("bindings = %v, want %v", statement.Params, want)
	}
}
func TestValidation(t *testing.T) {
	bad := []Input{
		{Clusters: []Cluster{{}}}, {Columns: ColumnOptions{Top: -1}}, {Columns: ColumnOptions{Top: 1001}},
		{Columns: ColumnOptions{Join: &JoinOptions{Alias: "x;--", ArrayPath: "items"}}}, {Sorting: []Sorting{{Column: "x]", Direction: Asc}}}, {Groups: []string{"x/*"}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: Operator("oops"), Value: 1}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Value: nil}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: Defined, Value: 1}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: Contains, Value: "x"}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: StringContains, Value: 4}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Value: 1, IgnoreCase: true}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Value: 1, PartialMatch: true}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: VectorDistance, Value: []float64{math.NaN()}}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: FTScore, Value: []string{"a"}}}}}},
		{Columns: ColumnOptions{Top: 1}, Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "x", Operator: FTScore, Value: []string{""}}}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{Compare(Field("x"), Eq, Parameter(nil))}}}},
		{Clusters: []Cluster{{Catalysts: []Catalyst{Compare(Parameter(1), Eq, Field("x"))}}}},
		{Sorting: []Sorting{{Column: "x", Direction: Direction("bad")}}},
	}
	for i, in := range bad {
		if s, e := Build(in); e == nil {
			t.Errorf("case %d accepted: %s", i, s.Text)
		}
	}
	for _, id := range []string{"", ".", "a;", `a"`, "a]", "a--b", "a/*b", "a\n", strings.Repeat("a", 256)} {
		if ValidateIdentifier(id) == nil {
			t.Errorf("accepted %q", id)
		}
	}
}

func BenchmarkBuild(b *testing.B) {
	catalysts := make([]Catalyst, 32)
	for i := range catalysts {
		catalysts[i] = Catalyst{Column: "data.score", Value: i, Operator: Gte}
	}
	for _, test := range []struct {
		name  string
		input Input
	}{
		{name: "SelectAll"},
		{name: "Filtered", input: Input{
			Columns:  ColumnOptions{Names: []string{"id", "data.score"}},
			Clusters: []Cluster{{Catalysts: catalysts[:2]}},
			Sorting:  []Sorting{{Column: "data.score", Direction: Desc}},
		}},
		{name: "ManyPredicates", input: Input{Clusters: []Cluster{{Catalysts: catalysts}}}},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Build(test.input); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkNormalize(b *testing.B) {
	for _, test := range []struct{ name, sql string }{
		{name: "SelectAll", sql: "SELECT * FROM c"},
		{name: "Filtered", sql: `SELECT c["data"]["@score"] FROM c WHERE c["id"] = @p_35e16563db28ecbcc5f1803d97f9b99fbbe1ee12c42f723bf7883c36d910ee9f AND c["other"] = @p_35e16563db28ecbcc5f1803d97f9b99fbbe1ee12c42f723bf7883c36d910ee9f`},
	} {
		b.Run(test.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Normalize(test.sql)
			}
		})
	}
}

func TestSortingAlias(t *testing.T) {
	join := &JoinOptions{Alias: "t", ArrayPath: "tags", Columns: []string{"name"}}
	projection := new(ProjectionBuilder).Field("tag", "name", "t").Build()
	for _, test := range []struct {
		input Input
		want  string
	}{
		{Input{Sorting: []Sorting{{Column: "name"}}}, `SELECT * FROM c ORDER BY c["name"] ASC`},
		{Input{Sorting: []Sorting{{Column: "name", Alias: "c"}}}, `SELECT * FROM c ORDER BY c["name"] ASC`},
		{Input{Columns: ColumnOptions{Names: []string{"id"}, Join: join}, Sorting: []Sorting{{Column: "name", Alias: "t", Direction: Desc}}}, `SELECT c["id"], t["name"] FROM c JOIN t IN c["tags"] ORDER BY t["name"] DESC`},
		{Input{Columns: ColumnOptions{Projection: &projection, Join: &JoinOptions{Alias: "t", ArrayPath: "tags"}}, Sorting: []Sorting{{Column: "name", Alias: "t"}}}, `SELECT t["name"] AS tag FROM c JOIN t IN c["tags"] ORDER BY t["name"] ASC`},
	} {
		s, err := Build(test.input)
		if err != nil || s.Text != test.want || !s.Shape.OrderBy {
			t.Fatalf("got %q %v, want %q", s.Text, err, test.want)
		}
	}
	for _, input := range []Input{
		{Sorting: []Sorting{{Column: "name", Alias: "t"}}},
		{Columns: ColumnOptions{Join: join}, Sorting: []Sorting{{Column: "name", Alias: "zz"}}},
		{Columns: ColumnOptions{Join: join}, Sorting: []Sorting{{Column: "name", Alias: "T"}}},
		{Columns: ColumnOptions{Join: join}, Sorting: []Sorting{{Column: "name", Alias: "t;--"}}},
		{Columns: ColumnOptions{Join: join}, Sorting: []Sorting{{Column: "name", Alias: "t]"}}},
		{Columns: ColumnOptions{Join: &JoinOptions{Alias: "ORDER", ArrayPath: "tags"}}, Sorting: []Sorting{{Column: "name", Alias: "ORDER"}}},
		{Columns: ColumnOptions{Top: 1}, Clusters: []Cluster{{Catalysts: []Catalyst{{Column: "a", Operator: FTScore, Value: []string{"a"}}, {Column: "b", Operator: FTScore, Value: []string{"b"}}}}}, Sorting: []Sorting{{Direction: Weighted, Column: "1, 2", Alias: "c"}}},
		{Sorting: []Sorting{{Column: "name", Alias: strings.Repeat("a", MaxQueryTextBytes+1)}}},
	} {
		if s, err := Build(input); err == nil {
			t.Fatalf("accepted %q", s.Text)
		}
	}
}
