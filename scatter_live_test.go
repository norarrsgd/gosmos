package gosmos_test

import (
	"os"
	"reflect"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos"
	"github.com/norarrsgd/gosmos/query"
)

type scatterLiveDocument struct {
	gosmos.Base
	Tenant string `json:"tenant" gosmos:"pk=1"`
	Score  int64  `json:"score"`
}

func TestLiveScatterGather(t *testing.T) {
	if os.Getenv("GOSMOS_SCATTER_TEST_ONLY") != "1" {
		t.Skip("requires an explicitly enabled dedicated Cosmos test fixture")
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
	g, err := gosmos.New[scatterLiveDocument](client, database, container, gosmos.WithScatterGather(gosmos.ScatterGatherOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	keys := [][]string{{"scatter-a"}, {"scatter-b"}}
	rows, _, err := g.Query().AcrossPartitions(keys).OrderByDescending("score").Top(3).List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var scores []int64
	for _, row := range rows {
		scores = append(scores, row.Score)
	}
	if !reflect.DeepEqual(scores, []int64{9, 7, 3}) {
		t.Fatalf("top scores = %v", scores)
	}
	type totals struct {
		Value float64 `json:"value"`
	}
	orbit := g.Query().AcrossPartitions(keys).Project(func(p *query.ProjectionBuilder) {
		p.Aggregate("value", "score", query.Avg)
	})
	averages, _, err := gosmos.ListAs[totals](t.Context(), orbit)
	if err != nil || len(averages) != 1 || averages[0].Value != 5 {
		t.Fatalf("averages=%+v err=%v", averages, err)
	}
}
