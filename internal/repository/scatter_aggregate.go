package repository

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/norarrsgd/gosmos/query"
)

type partialAggregate struct {
	count     int64
	sum       int64
	magnitude int64
	min, max  int64
}

func (p *partialAggregate) add(value int64, aggregate query.Aggregate) error {
	if aggregate == query.Count {
		if value < 0 || value > maxExactQueryInteger-p.count {
			return fmt.Errorf("%w: count exceeds exact range", ErrUnsupportedCrossPartition)
		}
		p.count += value
		return nil
	}
	if aggregate == query.Sum || aggregate == query.Avg {
		magnitude := max(value, -value)
		if magnitude > maxExactQueryInteger-p.magnitude {
			return fmt.Errorf("%w: aggregate exceeds exact range", ErrUnsupportedCrossPartition)
		}
		p.magnitude += magnitude
		p.sum += value
	}
	if p.count == 0 {
		p.min, p.max = value, value
	} else {
		p.min, p.max = min(p.min, value), max(p.max, value)
	}
	p.count++
	return nil
}

func (p *partialAggregate) merge(other partialAggregate) error {
	if other.count == 0 {
		return nil
	}
	if other.count > maxExactQueryInteger-p.count || other.magnitude > maxExactQueryInteger-p.magnitude {
		return fmt.Errorf("%w: aggregate exceeds exact range", ErrUnsupportedCrossPartition)
	}
	if p.count == 0 {
		p.min, p.max = other.min, other.max
	} else {
		p.min, p.max = min(p.min, other.min), max(p.max, other.max)
	}
	p.count += other.count
	p.sum += other.sum
	p.magnitude += other.magnitude
	return nil
}

func (s *scatterRun) reduce(ctx context.Context) ([][]byte, error) {
	partials := make([]partialAggregate, len(s.keys))
	aggregate := s.plan.aggregate
	field := "value"
	if aggregate == query.Count {
		field = s.plan.output
	}
	err := s.parallel(ctx, func(ctx context.Context, i int) error {
		countRow := false
		return s.walk(ctx, i, false, func(row []byte) (bool, error) {
			if aggregate == query.Count {
				if countRow {
					return false, fmt.Errorf("%w: multiple partial count rows", ErrUnsupportedCrossPartition)
				}
				countRow = true
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row, &fields); err != nil || fields == nil {
				return false, fmt.Errorf("%w: invalid aggregate input row", ErrUnsupportedCrossPartition)
			}
			raw, defined := fields[field]
			if !defined && aggregate != query.Count {
				return false, nil
			}
			value, err := exactQueryInteger(raw)
			if err != nil {
				return false, err
			}
			return false, partials[i].add(value, aggregate)
		})
	})
	if err != nil {
		return nil, err
	}
	var total partialAggregate
	for _, partial := range partials {
		if err := total.merge(partial); err != nil {
			return nil, err
		}
	}
	result := map[string]any{}
	switch aggregate {
	case query.Count:
		result[s.plan.output] = total.count
	case query.Sum:
		result[s.plan.output] = total.sum
	case query.Min, query.Max, query.Avg:
		if total.count != 0 {
			switch aggregate {
			case query.Min:
				result[s.plan.output] = total.min
			case query.Max:
				result[s.plan.output] = total.max
			case query.Avg:
				result[s.plan.output] = float64(total.sum) / float64(total.count)
			}
		}
	}
	row, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if len(row) > s.options.MaxBufferedBytes {
		return nil, fmt.Errorf("%w: aggregate result bytes", ErrQueryBudget)
	}
	return [][]byte{row}, nil
}
