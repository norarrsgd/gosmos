package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/norarrsgd/gosmos/execution"
	policy "github.com/norarrsgd/gosmos/internal/exec"
	"github.com/norarrsgd/gosmos/query"
)

type scatterPlan struct {
	top       int
	sortPath  []string
	desc      bool
	aggregate query.Aggregate
	output    string
}

func (o *Orbit[T]) planScatter(req *execution.Request) (scatterPlan, error) {
	shape := req.Statement.Shape
	in := o.input
	if in.NamingPolicy == nil {
		in.NamingPolicy = o.g.options.namingPolicy
	}
	if in.Columns.IsDistinct {
		shape.Distinct = true
	}
	if err := policy.GuardScatter(shape); err != nil {
		return scatterPlan{}, errors.Join(ErrUnsupportedCrossPartition, err)
	}
	plan := scatterPlan{top: in.Columns.Top}
	if shape.OrderBy {
		if len(in.Sorting) != 1 || shape.Join || len(in.Columns.Names) != 0 || in.Columns.Projection != nil {
			return scatterPlan{}, fmt.Errorf("%w: scatter-gather ordering requires a single sort field on whole documents", ErrUnsupportedCrossPartition)
		}
		sorting := in.Sorting[0]
		path, err := query.PropertySegments(sorting.Column, in.NamingPolicy)
		if err != nil {
			return scatterPlan{}, validation("%s", err)
		}
		plan.sortPath, plan.desc = path, sorting.Direction == query.Desc
	}
	if !shape.Aggregate {
		return plan, nil
	}
	if shape.Top || shape.Join || in.Columns.Projection == nil || len(in.Columns.Names) != 0 || len(in.Columns.Aggregates) != 0 {
		return scatterPlan{}, fmt.Errorf("%w: scatter-gather requires a flat projection with a single aggregate", ErrUnsupportedCrossPartition)
	}
	output, aggregate, ok := in.Columns.Projection.SingleAggregate()
	if !ok {
		return scatterPlan{}, fmt.Errorf("%w: scatter-gather requires a flat projection with a single aggregate", ErrUnsupportedCrossPartition)
	}
	plan.output, plan.aggregate = output, aggregate.Aggregate
	if plan.aggregate != query.Count {
		p := new(query.ProjectionBuilder).Field("value", aggregate.Column).Build()
		in.Columns.Projection = &p
		partial, err := query.Build(in)
		if err != nil {
			return scatterPlan{}, validation("%s", err)
		}
		req.Statement = partial
	}
	return plan, nil
}

func (s *scatterRun) execute(ctx context.Context) ([][]byte, error) {
	switch {
	case s.plan.aggregate != "":
		return s.reduce(ctx)
	case len(s.plan.sortPath) > 0:
		return s.ordered(ctx)
	case s.plan.top > 0:
		return s.take(ctx)
	default:
		return s.list(ctx)
	}
}

func (s *scatterRun) take(ctx context.Context) ([][]byte, error) {
	rows := [][]byte{}
	for i := range s.keys {
		err := s.walk(ctx, i, true, func(row []byte) (bool, error) {
			if len(rows) >= s.options.MaxResults {
				return false, fmt.Errorf("%w: returned results", ErrQueryBudget)
			}
			rows = append(rows, row)
			return len(rows) == s.plan.top, nil
		})
		if err != nil {
			return nil, scatterPartitionError{index: i, err: err}
		}
		if len(rows) == s.plan.top {
			return rows, ctx.Err()
		}
	}
	return rows, ctx.Err()
}

func (s *scatterRun) walk(ctx context.Context, i int, retain bool, visit func([]byte) (bool, error)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pager, err := s.open(ctx, i)
	if err != nil {
		return err
	}
	defer pager.Close()
	for pager.More() {
		page, err := s.fetch(ctx, pager)
		if err != nil {
			return err
		}
		for _, row := range page.Items {
			stop, err := visit(row)
			if stop || err != nil {
				if !retain {
					s.release(page.Items)
				}
				return err
			}
		}
		if !retain {
			s.release(page.Items)
		}
	}
	s.markExhausted()
	return ctx.Err()
}
