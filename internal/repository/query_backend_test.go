package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/execution"
	"github.com/norarrsgd/gosmos/query"
)

type alternateFake struct {
	validated execution.Request
	opened    int
	pager     alternatePage
	allowPage bool
}

func (f *alternateFake) Validate(req execution.Request) error {
	f.validated = req
	if req.Scope != execution.Container || (req.Mode != execution.List && !(f.allowPage && req.Mode == execution.Page)) {
		return execution.ErrUnsupported
	}
	return nil
}

func (f *alternateFake) Open(context.Context, execution.Request) (execution.Pager, error) {
	f.opened++
	return &f.pager, nil
}

type alternatePage struct {
	done, closed, emptyFirst bool
}

func (p *alternatePage) More() bool { return !p.done }
func (p *alternatePage) Close()     { p.closed = true }
func (p *alternatePage) NextPage(context.Context) (execution.ResultPage, error) {
	if p.emptyFirst {
		p.emptyFirst = false
		return execution.ResultPage{RU: 1}, nil
	}
	p.done = true
	return execution.ResultPage{Items: [][]byte{[]byte(`{"id":"alternate"}`)}, RU: 3}, nil
}

func TestOptionalExecutorRejectsNonResumableIntermediatePage(t *testing.T) {
	f := &alternateFake{allowPage: true, pager: alternatePage{emptyFirst: true}}
	g := &Galaxy[testQueryEntity]{metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithQueryExecutor(f)(&g.options); err != nil {
		t.Fatal(err)
	}
	rows, gravity, err := g.Query().AcrossContainer().WithConsistency(azcosmos.ConsistencyLevelEventual).
		Paged(t.Context(), query.Page{Size: 1})
	if rows != nil || gravity.RU != 1 || gravity.ContinuationToken != "" || !errors.Is(err, ErrUnsupportedCrossPartition) || !f.pager.closed {
		t.Fatalf("rows=%v gravity=%+v err=%v", rows, gravity, err)
	}
}

func TestOptionalExecutorRequiresExplicitScopeAndConsistency(t *testing.T) {
	f := &alternateFake{}
	gateway := &pagedFake{pages: []azcosmos.QueryItemsResponse{{}}}
	g := &Galaxy[testQueryEntity]{container: gateway, metadata: testQueryMetadata(t), options: galaxyOptions{crossPartition: true}}
	if err := WithQueryExecutor(f)(&g.options); err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Query().List(t.Context()); err != nil || gateway.calls != 1 || f.opened != 0 {
		t.Fatalf("default query changed: gateway=%d alternate=%d err=%v", gateway.calls, f.opened, err)
	}
	if _, _, err := g.Query().AcrossContainer().List(t.Context()); !errors.Is(err, ErrUnsupportedCrossPartition) || f.opened != 0 {
		t.Fatalf("default account consistency reached alternate: opened=%d err=%v", f.opened, err)
	}
	o := g.Query().AcrossContainer().WithConsistency(azcosmos.ConsistencyLevelEventual).OrderBy("score").Top(1)
	rows, gravity, err := o.List(t.Context())
	if err != nil || len(rows) != 1 || rows[0].ID != "alternate" || gravity.RU != 3 || !f.pager.closed {
		t.Fatalf("alternate query: rows=%v RU=%v err=%v", rows, gravity.RU, err)
	}
	if f.validated.Scope != execution.Container || !f.validated.Statement.Shape.Top || f.validated.Consistency != string(azcosmos.ConsistencyLevelEventual) {
		t.Fatalf("alternate validation received %+v", f.validated)
	}
	g.options.crossPartition = false
	if _, _, err := o.List(t.Context()); !errors.Is(err, ErrUnsupportedCrossPartition) || f.opened != 1 {
		t.Fatalf("disabled cross-partition reached alternate: opened=%d err=%v", f.opened, err)
	}
}
