package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/execution"
	"github.com/norarrsgd/gosmos/query"
	"github.com/norarrsgd/gosmos/tuner"
)

func executeQuery[R any, T Entity](ctx context.Context, o *Orbit[T], page *query.Page, single bool) (result []R, metadata Gravity, resultErr error) {
	var g Gravity
	fail := func(err error) ([]R, Gravity, error) { return nil, g, wrapError("query", o.g.metadata.name, err) }
	if e := ctx.Err(); e != nil {
		return fail(e)
	}
	if page != nil && (page.Size < 1 || page.Size > 1000) {
		return fail(validation("page size must be 1 to 1000"))
	}
	h := o.hints
	if h.Strategy != Auto && h.Strategy != SinglePartition && h.Strategy != Gateway {
		return fail(validation("unknown strategy"))
	}
	if h.Strategy == SinglePartition && len(o.pk) == 0 {
		return fail(validation("single-partition strategy requires partition key"))
	}
	if h.MaxItemCount < 0 || h.MaxItemCount > 1000 || h.ResponseContinuationTokenLimitInKB < 0 || h.ResponseContinuationTokenLimitInKB > 16 || h.MaxConcurrency < 0 || h.MaxBufferedItemCount < 0 {
		return fail(validation("invalid hints"))
	}
	if page != nil && h != (Hints{}) {
		return fail(validation("paging and hints are mutually exclusive"))
	}
	level := o.read.ConsistencyLevel
	if level == nil {
		level = o.g.options.consistency
	}
	level, e := copyConsistency(level)
	if e != nil {
		return fail(e)
	}
	s, e := o.GenerateQuery()
	if e != nil {
		return fail(e)
	}
	req := execution.Request{Statement: s, Scope: execution.Container, Mode: execution.List, PageSizeHint: int(h.MaxItemCount), ContinuationKB: int(h.ResponseContinuationTokenLimitInKB)}
	req.MaxConcurrentRequests, req.MaxBufferedItems, req.OptimisticDirectExecution = h.MaxConcurrency, h.MaxBufferedItemCount, h.EnableOptimisticDirectExecution
	if level != nil {
		req.Consistency = string(*level)
	}
	if o.explicitKey || len(o.pk) > 0 {
		if _, e = o.g.metadata.explicitKey(o.pk); e != nil {
			return fail(e)
		}
		req.Scope, req.Key = execution.Partition, o.pk
	}
	external := o.executorScope != ""
	if external {
		req.Scope, req.Key = o.executorScope, append([]string(nil), o.prefix...)
	} else if o.across {
		req.Scope = execution.Partitions
	}
	if req.Scope != execution.Partition && !o.g.options.crossPartition {
		return fail(fmt.Errorf("%w: cross-partition execution disabled", ErrUnsupportedCrossPartition))
	}
	if page != nil {
		req.Mode, req.PageSizeHint, req.ContinuationToken = execution.Page, page.Size, page.ContinuationToken
	}
	if single {
		req.Mode, req.PageSizeHint = execution.Get, 1
	}
	var backend execution.Executor
	var scatter *scatterExecutor
	if external {
		if o.g.options.queryExecutor == nil || h.Strategy != Auto {
			return fail(fmt.Errorf("%w: explicit scope requires a configured query executor and automatic strategy", ErrUnsupportedCrossPartition))
		}
		if level == nil || *level == azcosmos.ConsistencyLevelSession {
			return fail(fmt.Errorf("%w: an alternate executor requires explicit non-Session consistency", ErrUnsupportedCrossPartition))
		}
		backend = o.g.options.queryExecutor
		if e = backend.Validate(req); e != nil {
			return fail(errors.Join(ErrUnsupportedCrossPartition, e))
		}
	} else if o.across {
		if o.g.options.scatter == nil || h.Strategy != Auto {
			return fail(fmt.Errorf("%w: scatter-gather requires repository opt-in and automatic strategy", ErrUnsupportedCrossPartition))
		}
		if req.Mode == execution.Get && h.MaxItemCount > 1 {
			return fail(fmt.Errorf("%w: scatter-gather Get requires a page-size hint of at most one", ErrUnsupportedCrossPartition))
		}
		req.Keys = o.scatterKeys()
		scatter = &scatterExecutor{options: *o.g.options.scatter}
		if err := scatter.Validate(req); err != nil {
			return fail(err)
		}
		plan, err := o.planScatter(&req)
		if err != nil {
			return fail(err)
		}
		scatter.plan = plan
	} else if e = (gatewayExecutor{}).Validate(req); e != nil {
		return fail(errors.Join(ErrUnsupportedCrossPartition, e))
	}
	if o.g.options.recordQueries {
		g.Query = &QueryInfo{Text: s.Text}
		for _, p := range s.Params {
			g.Query.Params = append(g.Query.Params, QueryParameter{Name: p.Name, Value: p.Value})
		}
	}
	if single && scatter == nil && !external && level == nil && o.g.options.cache != nil {
		normalized, _ := query.Normalize(s.Text)
		wire, marshalErr := json.Marshal([]any{"query", normalized, s.Params, o.pk, reflect.TypeFor[R]().PkgPath(), reflect.TypeFor[R]().String()})
		if marshalErr == nil {
			cacheKey := fmt.Sprintf("%x", sha256.Sum256(wire))
			version := o.g.options.cache.Version()
			if b, found := o.g.options.cache.GetQuery(cacheKey); found {
				var cached []R
				if json.Unmarshal(b, &cached) == nil {
					return cached, g, nil
				}
				o.g.options.cache.DeleteQuery(cacheKey)
			}
			defer func() {
				if resultErr == nil {
					if b, e := json.Marshal(result); e == nil {
						o.g.options.cache.PutQueryIfVersion(cacheKey, b, version)
					}
				}
			}()
		}
	}
	if o.g.options.statistics != nil {
		started := time.Now()
		strategy := "Gateway"
		switch {
		case scatter != nil:
			strategy = "ScatterGather"
		case external:
			strategy = "External"
		case len(o.pk) > 0:
			strategy = "SinglePartition"
		}
		automaticallyTuned := false
		if scatter == nil && !external && req.Mode == execution.List && h == (Hints{}) && o.g.options.tuningMaxPageSize > 0 {
			tuningCtx, cancel := context.WithTimeout(ctx, time.Second)
			store := successfulQuerySamples{Storage: o.g.options.statistics, strategy: strategy}
			recommendation, err := tuner.Recommend(tuningCtx, store, queryStatisticsHash(s.Text, false), started)
			cancel()
			g.StatisticsError = err
			if recommendation.Hints.PageSize > 0 {
				req.PageSizeHint = min(recommendation.Hints.PageSize, o.g.options.tuningMaxPageSize)
				automaticallyTuned = true
			}
		}
		defer func() {
			statsCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			err := o.g.options.statistics.Record(statsCtx, tuner.Sample{Hash: queryStatisticsHash(s.Text, automaticallyTuned), RU: metadata.RU, Success: resultErr == nil, Timestamp: started, Strategy: strategy, Hints: tuner.Hints{PageSize: req.PageSizeHint}, Duration: time.Since(started), Count: len(result)})
			if err != nil {
				if metadata.StatisticsError == nil {
					metadata.StatisticsError = err
				} else {
					metadata.StatisticsError = errors.Join(metadata.StatisticsError, err)
				}
			}
		}()
	}
	if backend == nil {
		c, ok := o.g.container.(queryContainer)
		if !ok {
			return fail(validation("container does not support queries"))
		}
		backend = gatewayExecutor{c}
	}
	if scatter != nil {
		scatter.gateway = backend
		backend = scatter
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, scatter.options.Timeout)
		defer cancel()
	}
	pager, err := backend.Open(ctx, req)
	if err != nil {
		return fail(err)
	}
	defer pager.Close()
	rows := []R{}
	for pager.More() {
		response, err := pager.NextPage(ctx)
		g.RU += response.RU
		if err != nil {
			return fail(err)
		}
		g.ContinuationToken = response.ContinuationToken
		if page != nil && external && g.ContinuationToken == "" && pager.More() {
			return fail(fmt.Errorf("%w: backend returned a non-resumable page", ErrUnsupportedCrossPartition))
		}
		for _, item := range response.Items {
			if scatter != nil {
				if err := ctx.Err(); err != nil {
					return fail(err)
				}
			}
			var value R
			if err = json.Unmarshal(item, &value); err != nil {
				return fail(err)
			}
			rows = append(rows, value)
			if single {
				return rows, g, nil
			}
		}
		if page != nil && len(rows) > 0 && !s.Shape.GroupBy {
			return rows, g, nil
		}
	}
	return rows, g, nil
}
