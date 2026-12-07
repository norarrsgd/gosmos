package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
)

func TestPatchValidation(t *testing.T) {
	for _, path := range []string{"typo", "/typo", "/tenant/x", "/id"} {
		p := &Patch[testEntity]{}
		p.Set(path, "x")
		if _, err := p.Build(); !errors.Is(err, ErrValidation) {
			t.Fatalf("%s: %v", path, err)
		}
	}
	p := &Patch[testEntity]{}
	p.Set("tenant", "x")
	if _, err := p.Build(); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		p.Set("tenant", "x")
	}
	if _, err := p.Build(); !errors.Is(err, ErrValidation) {
		t.Fatal(err)
	}
}

type patchFake struct {
	fakeContainer
	calls int
}

func (f *patchFake) PatchItem(context.Context, azcosmos.PartitionKey, string, azcosmos.PatchOperations, *azcosmos.ItemOptions) (azcosmos.ItemResponse, error) {
	f.calls++
	return azcosmos.ItemResponse{}, nil
}
func TestPatchRejectBeforeNetwork(t *testing.T) {
	g, _ := testGalaxy(t)
	f := &patchFake{}
	g.container = f
	_, err := g.Patch(context.Background(), "id", []string{"t"}, func(p *Patch[testEntity]) { p.Set("typo", 1) })
	if !errors.Is(err, ErrValidation) || f.calls != 0 {
		t.Fatalf("%v calls=%d", err, f.calls)
	}
}

func TestPatchNullAndJSONPaths(t *testing.T) {
	p := &Patch[testEntity]{}
	p.Set("tenant", nil)
	operations, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(operations)
	if err != nil || !strings.Contains(string(encoded), `"value":null`) {
		t.Fatalf("null value: %s %v", encoded, err)
	}
	type nested struct {
		Base
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
		Labels map[string]string `json:"labels"`
	}
	for _, path := range []string{"items.0.name", "/items/-", "/labels/a~1b"} {
		if _, err := patchPath(reflect.TypeFor[nested](), path); err != nil {
			t.Fatal(path, err)
		}
	}
	for _, path := range []string{"/items/-1/name", "/labels/a~2b", "/items/01/name"} {
		if _, err := patchPath(reflect.TypeFor[nested](), path); !errors.Is(err, ErrValidation) {
			t.Fatalf("%s: %v", path, err)
		}
	}
}

func TestPatchConditionWireAndHostileStrings(t *testing.T) {
	type condEntity struct {
		Base
		Status  string            `json:"status"`
		Count   int               `json:"count"`
		Score   float64           `json:"score"`
		Active  bool              `json:"active"`
		Note    *string           `json:"note"`
		Tags    []string          `json:"tags"`
		Labels  map[string]string `json:"labels"`
		Payload struct {
			Rank int `json:"rank"`
		} `json:"payload"`
	}

	hostile := "a\"b\\c\nd\re\tf\x00g\", \"operations\":[]}"
	p := &Patch[condEntity]{}
	p.Set("status", "updated").
		Condition(func(c *PatchCondition[condEntity]) {
			c.Eq("status", hostile).
				And().NotEq("note", nil).
				And().Gt("count", 1).
				And().Gte("score", 2.5).
				And().Lt("payload.rank", 10).
				Or().Lte("/tags/0", "z").
				And().Eq("active", true).
				And().Eq("/labels/a~1b", "v")
		})
	ops, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(ops)
	if err != nil {
		t.Fatalf("wire marshal failed: %v", err)
	}
	var decoded struct {
		Condition  string           `json:"condition"`
		Operations []map[string]any `json:"operations"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatalf("wire JSON invalid: %v\nwire: %s", err, wire)
	}
	if len(decoded.Operations) != 1 {
		t.Fatalf("expected 1 operation, got %d", len(decoded.Operations))
	}
	wantHostile, _ := json.Marshal(hostile)
	want := `from c where c["status"] = ` + string(wantHostile) +
		` AND c["note"] != null AND c["count"] > 1 AND c["score"] >= 2.5 AND c["payload"]["rank"] < 10 OR c["tags"][0] <= "z" AND c["active"] = true AND c["labels"]["a/b"] = "v"`
	if decoded.Condition != want {
		t.Fatalf("condition mismatch:\ngot:  %s\nwant: %s", decoded.Condition, want)
	}
}

func TestPatchConditionValidation(t *testing.T) {
	type condEntity struct {
		Base
		Status string   `json:"status"`
		Tags   []string `json:"tags"`
	}
	cases := []struct {
		name  string
		build func(*Patch[condEntity])
	}{
		{"nil callback", func(p *Patch[condEntity]) { p.Set("status", "x").Condition(nil) }},
		{"empty condition", func(p *Patch[condEntity]) { p.Set("status", "x").Condition(func(*PatchCondition[condEntity]) {}) }},
		{"leading and", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.And().Eq("status", "x") })
		}},
		{"leading or", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Or().Eq("status", "x") })
		}},
		{"trailing and", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "x").And() })
		}},
		{"trailing or", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "x").Or() })
		}},
		{"consecutive connectors", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "x").And().Or().Eq("status", "y") })
		}},
		{"missing connector", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "x").Eq("status", "y") })
		}},
		{"duplicate condition", func(p *Patch[condEntity]) {
			p.Set("status", "x").
				Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "x") }).
				Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", "y") })
		}},
		{"unknown path", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("missing", "x") })
		}},
		{"id path", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("id", "x") })
		}},
		{"append marker", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("/tags/-", "x") })
		}},
		{"non-scalar slice", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("tags", []string{"a"}) })
		}},
		{"non-scalar struct", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", struct{}{}) })
		}},
		{"nan float", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", math.NaN()) })
		}},
		{"inf float", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", math.Inf(1)) })
		}},
		{"invalid utf8", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", string([]byte{0xff})) })
		}},
		{"non-json hex number", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", json.Number("0x1p0")) })
		}},
		{"non-json plus number", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", json.Number("+1")) })
		}},
		{"non-json leading zero number", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", json.Number("01")) })
		}},
		{"non-json trailing dot number", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", json.Number("1.")) })
		}},
		{"non-json leading dot number", func(p *Patch[condEntity]) {
			p.Set("status", "x").Condition(func(c *PatchCondition[condEntity]) { c.Eq("status", json.Number(".5")) })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &Patch[condEntity]{}
			tc.build(p)
			if _, err := p.Build(); !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}
}

func TestPatchConditionDefinedScalarTypes(t *testing.T) {
	type customStatus string
	type customCount int32
	type customFlag bool
	type customScore float64
	type condEntity struct {
		Base
		Status customStatus `json:"status"`
		Count  customCount  `json:"count"`
		Active customFlag   `json:"active"`
		Score  customScore  `json:"score"`
	}
	p := &Patch[condEntity]{}
	p.Set("status", customStatus("closed")).
		Condition(func(c *PatchCondition[condEntity]) {
			c.Eq("status", customStatus("open")).
				And().Gt("count", customCount(2)).
				And().Eq("active", customFlag(true)).
				And().Lte("score", customScore(9.5))
		})
	ops, err := p.Build()
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Condition string `json:"condition"`
	}
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	want := `from c where c["status"] = "open" AND c["count"] > 2 AND c["active"] = true AND c["score"] <= 9.5`
	if decoded.Condition != want {
		t.Fatalf("got %q, want %q", decoded.Condition, want)
	}
}
