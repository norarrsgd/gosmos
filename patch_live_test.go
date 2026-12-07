package gosmos_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos"
)

type patchLiveDocument struct {
	gosmos.Base
	Tenant string `json:"tenant" gosmos:"pk=1"`
	Name   string `json:"name"`
	Score  int64  `json:"score"`
}

// TestLivePatchConditions writes and removes its own documents in a dedicated container partitioned on /tenant.
func TestLivePatchConditions(t *testing.T) {
	if os.Getenv("GOSMOS_PATCH_TEST_ONLY") != "1" {
		t.Skip("requires an explicitly enabled dedicated Cosmos test container")
	}
	connection, database, container := os.Getenv("GOSMOS_TEST_CONNECTION_STRING"), os.Getenv("GOSMOS_TEST_DATABASE"), os.Getenv("GOSMOS_TEST_CONTAINER")
	if connection == "" || database == "" || container == "" {
		t.Fatal("test connection, database, and container are required")
	}
	client, err := azcosmos.NewClientFromConnectionString(connection, nil)
	if err != nil {
		t.Fatal("invalid test client configuration")
	}
	defer client.Close()
	g, err := gosmos.New[patchLiveDocument](client, database, container)
	if err != nil {
		t.Fatal(err)
	}
	const tenant = "patch-condition"
	key := []string{tenant}
	create := func(t *testing.T, name string) string {
		t.Helper()
		doc, _, err := g.Create(t.Context(), patchLiveDocument{Tenant: tenant, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := g.Remove(ctx, doc.ID, key); err != nil {
				t.Errorf("cleanup %s: %v", doc.ID, err)
			}
		})
		return doc.ID
	}
	increment := func(condition func(*gosmos.PatchCondition[patchLiveDocument])) func(*gosmos.Patch[patchLiveDocument]) {
		return func(p *gosmos.Patch[patchLiveDocument]) { p.Increment("score", 1).Condition(condition) }
	}
	eq := func(name string) func(*gosmos.Patch[patchLiveDocument]) {
		return increment(func(c *gosmos.PatchCondition[patchLiveDocument]) { c.Eq("name", name) })
	}
	score := func(t *testing.T, id string, want int64) {
		t.Helper()
		doc, _, err := g.Get(t.Context(), id, key)
		if err != nil || doc.Score != want {
			t.Fatalf("score = %d, want %d, err = %v", doc.Score, want, err)
		}
	}

	hostile := map[string]string{
		"plain":     "open",
		"quotes":    `a"b'c`,
		"backslash": `a\b\\c\"`,
		"control":   "a\nb\r\tc\x01\x1f",
		"nul":       "a\x00b",
		"unicode":   "é \u2028 <&> 🚀",
		"injection": `x" OR "1" = "1`,
	}
	for label, value := range hostile {
		t.Run(label, func(t *testing.T) {
			if label == "nul" && strings.Contains(connection, "//localhost") {
				t.Skip("vNext emulator cannot match U+0000, in conditions or bound query parameters")
			}
			id := create(t, value)
			if _, err := g.Patch(t.Context(), id, key, eq(value)); err != nil {
				t.Fatalf("met condition: %v", err)
			}
			if _, err := g.Patch(t.Context(), id, key, eq("!"+value)); !errors.Is(err, gosmos.ErrPreconditionFailed) {
				t.Fatalf("unmet condition: %v", err)
			}
			score(t, id, 1)
		})
	}

	t.Run("operators", func(t *testing.T) {
		id := create(t, "open")
		if _, err := g.Patch(t.Context(), id, key, increment(func(c *gosmos.PatchCondition[patchLiveDocument]) {
			c.Gte("score", 0).And().Lte("score", 0).And().Lt("score", 1).And().NotEq("name", "closed").Or().Gt("score", 100)
		})); err != nil {
			t.Fatal(err)
		}
		score(t, id, 1)
	})

	for label, execute := range map[string]func(context.Context, string, string) (gosmos.BatchResult[patchLiveDocument], error){
		"atomic": func(ctx context.Context, first, second string) (gosmos.BatchResult[patchLiveDocument], error) {
			return g.Atomic(tenant).Patch(first, eq("open")).Patch(second, eq("open")).Execute(ctx)
		},
		"bulk": func(ctx context.Context, first, second string) (gosmos.BatchResult[patchLiveDocument], error) {
			return g.Bulk().Patch(first, key, eq("open")).Patch(second, key, eq("open")).Execute(ctx)
		},
	} {
		t.Run(label, func(t *testing.T) {
			met, also, unmet := create(t, "open"), create(t, "open"), create(t, "closed")
			if _, err := execute(t.Context(), met, also); err != nil {
				t.Fatalf("met conditions: %v", err)
			}
			score(t, met, 1)
			score(t, also, 1)
			result, err := execute(t.Context(), met, unmet)
			if err == nil || len(result.Items) != 2 || !errors.Is(result.Items[1].Err, gosmos.ErrPreconditionFailed) || result.Items[0].Committed {
				t.Fatalf("unmet condition: result=%+v err=%v", result, err)
			}
			score(t, met, 1)
			score(t, unmet, 0)
		})
	}
}
