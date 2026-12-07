package gosmos_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos"
	"github.com/norarrsgd/gosmos/query"
)

type sortLiveTag struct {
	Name string `json:"name"`
}

type sortLiveDocument struct {
	gosmos.Base
	Tenant string        `json:"tenant" gosmos:"pk=1"`
	Tags   []sortLiveTag `json:"tags"`
}

// TestLiveSortingAlias writes and removes its own documents in a dedicated container partitioned on /tenant.
func TestLiveSortingAlias(t *testing.T) {
	if os.Getenv("GOSMOS_SORT_TEST_ONLY") != "1" {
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
	g, err := gosmos.New[sortLiveDocument](client, database, container)
	if err != nil {
		t.Fatal(err)
	}
	const tenant = "sorting-alias"
	for _, names := range [][]string{{"d", "a"}, {"c", "b"}} {
		doc := sortLiveDocument{Tenant: tenant}
		for _, name := range names {
			doc.Tags = append(doc.Tags, sortLiveTag{Name: name})
		}
		doc, _, err := g.Create(t.Context(), doc)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			if _, err := g.Remove(ctx, doc.ID, []string{tenant}); err != nil {
				t.Errorf("cleanup %s: %v", doc.ID, err)
			}
		})
	}

	type row struct {
		Name string `json:"name"`
	}
	check := func(t *testing.T, o *gosmos.Orbit[sortLiveDocument], want ...string) {
		t.Helper()
		statement, err := o.GenerateQuery()
		if err != nil {
			t.Fatal(err)
		}
		t.Log(statement.Text)
		rows, _, err := gosmos.ListAs[row](t.Context(), o)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, r.Name)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("names = %v, want %v", got, want)
		}
	}
	join := query.JoinOptions{Alias: "t", ArrayPath: "tags", Columns: []string{"name"}}
	t.Run("selected columns", func(t *testing.T) {
		check(t, g.Query().InPartition(tenant).Select("id").Join(join).OrderBy("name", "t"), "a", "b", "c", "d")
	})
	t.Run("projection", func(t *testing.T) {
		check(t, g.Query().InPartition(tenant).Join(query.JoinOptions{Alias: "t", ArrayPath: "tags"}).
			Project(func(p *query.ProjectionBuilder) { p.Field("name", "name", "t") }).OrderByDescending("name", "t"), "d", "c", "b", "a")
	})
}
