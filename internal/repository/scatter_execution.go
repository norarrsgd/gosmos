package repository

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/norarrsgd/gosmos/execution"
)

var ErrQueryBudget = errors.New("gosmos: query resource budget exceeded")

type scatterExecutor struct {
	gateway execution.Executor
	options ScatterGatherOptions
	plan    scatterPlan
}

func (s scatterExecutor) Validate(req execution.Request) error {
	if req.Scope != execution.Partitions || len(req.Keys) == 0 || req.Mode == execution.Page ||
		req.OptimisticDirectExecution || req.MaxConcurrentRequests != 0 || req.MaxBufferedItems != 0 {
		return fmt.Errorf("%w: scatter-gather does not support the requested operation or hints", ErrUnsupportedCrossPartition)
	}
	return nil
}

func (s scatterExecutor) Open(_ context.Context, req execution.Request) (execution.Pager, error) {
	return &scatterPager{run: scatterRun{
		backend: s.gateway, options: s.options, plan: s.plan,
		request: req, keys: req.Keys,
	}}, nil
}

type scatterPager struct {
	run  scatterRun
	done bool
}

func (p *scatterPager) More() bool { return !p.done }
func (p *scatterPager) Close()     {}

func (p *scatterPager) NextPage(ctx context.Context) (execution.ResultPage, error) {
	p.done = true
	started := time.Now()
	items, err := p.run.execute(ctx)
	if observe := p.run.options.Observe; observe != nil {
		observe(ScatterGatherDiagnostics{
			RequestedPartitions: len(p.run.keys), ExhaustedPartitions: p.run.exhausted,
			Pages: p.run.pages, RU: p.run.ru, Duration: time.Since(started),
			Cancelled:      errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded),
			BudgetExceeded: errors.Is(err, ErrQueryBudget),
		})
	}
	return execution.ResultPage{Items: items, RU: p.run.ru}, err
}

type scatterRun struct {
	options ScatterGatherOptions
	backend execution.Executor
	request execution.Request
	keys    [][]string
	plan    scatterPlan

	mu        sync.Mutex
	pages     int
	items     int
	bytes     int
	exhausted int
	ru        float64
}

func (s *scatterRun) fetch(ctx context.Context, pager execution.Pager) (execution.ResultPage, error) {
	s.mu.Lock()
	err := ctx.Err()
	if err == nil {
		switch {
		case s.pages >= s.options.MaxPages:
			err = fmt.Errorf("%w: pages", ErrQueryBudget)
		case s.options.MaxRU > 0 && s.ru >= s.options.MaxRU:
			err = fmt.Errorf("%w: request units", ErrQueryBudget)
		default:
			s.pages++
		}
	}
	s.mu.Unlock()
	if err != nil {
		return execution.ResultPage{}, err
	}

	page, err := pager.NextPage(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ru += page.RU
	if err != nil {
		return execution.ResultPage{}, err
	}
	if s.options.MaxRU > 0 && s.ru > s.options.MaxRU {
		return execution.ResultPage{}, fmt.Errorf("%w: request units", ErrQueryBudget)
	}
	if len(page.ContinuationToken) > s.options.MaxTokenBytes {
		return execution.ResultPage{}, fmt.Errorf("%w: continuation token bytes", ErrQueryBudget)
	}
	bytes := 0
	for _, row := range page.Items {
		bytes += len(row)
	}
	if len(page.Items) > s.options.MaxBufferedItems-s.items || bytes > s.options.MaxBufferedBytes-s.bytes {
		return execution.ResultPage{}, fmt.Errorf("%w: buffered results", ErrQueryBudget)
	}
	s.items += len(page.Items)
	s.bytes += bytes
	return page, nil
}

func (s *scatterRun) open(ctx context.Context, index int) (execution.Pager, error) {
	req := s.request
	req.Scope, req.Key = execution.Partition, s.keys[index]
	req.Keys = nil
	return s.backend.Open(ctx, req)
}

func (s *scatterRun) markExhausted() {
	s.mu.Lock()
	s.exhausted++
	s.mu.Unlock()
}

func (s *scatterRun) release(rows [][]byte) {
	s.mu.Lock()
	s.items -= len(rows)
	for _, row := range rows {
		s.bytes -= len(row)
	}
	s.mu.Unlock()
	clear(rows)
}

func (s *scatterRun) parallel(ctx context.Context, visit func(context.Context, int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan int)
	var workers sync.WaitGroup
	for range min(s.options.MaxConcurrency, len(s.keys)) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := visit(ctx, i); err != nil {
					cancel(scatterPartitionError{index: i, err: err})
					return
				}
			}
		})
	}
submit:
	for i := range s.keys {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break submit
		}
	}
	close(jobs)
	workers.Wait()
	return context.Cause(ctx)
}

type scatterPartitionError struct {
	index int
	err   error
}

func (e scatterPartitionError) Error() string {
	if errors.Is(e.err, ErrQueryBudget) || errors.Is(e.err, ErrUnsupportedCrossPartition) {
		return fmt.Sprintf("partition %d: %v", e.index+1, e.err)
	}
	return fmt.Sprintf("scatter-gather partition %d failed", e.index+1)
}

func (e scatterPartitionError) Unwrap() error { return e.err }

func (s *scatterRun) list(ctx context.Context) ([][]byte, error) {
	results := make([][][]byte, len(s.keys))
	err := s.parallel(ctx, func(ctx context.Context, i int) error {
		return s.walk(ctx, i, true, func(row []byte) (bool, error) {
			s.mu.Lock()
			overLimit := s.items > s.options.MaxResults
			s.mu.Unlock()
			if overLimit {
				return false, fmt.Errorf("%w: returned results", ErrQueryBudget)
			}
			results[i] = append(results[i], row)
			return false, nil
		})
	})
	if err != nil {
		return nil, err
	}
	rows := make([][]byte, 0, s.items)
	for _, partition := range results {
		rows = append(rows, partition...)
	}
	return rows, nil
}

func (o *Orbit[T]) scatterKeys() [][]string {
	seen := make(map[partitionComponents]bool, len(o.partitions))
	keys := make([][]string, 0, len(o.partitions))
	for _, key := range o.partitions {
		id := partitionIdentity(key)
		if !seen[id] {
			keys = append(keys, key)
			seen[id] = true
		}
	}
	return keys
}
