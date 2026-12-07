package repository

import (
	"context"
	"encoding/json"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/execution"
	"github.com/norarrsgd/gosmos/query"
)

// Orbit builds a query. Create a separate Orbit for each concurrent operation.
type Orbit[T Entity] struct {
	g             *Galaxy[T]
	input         query.Input
	pk            []string
	partitions    [][]string
	across        bool
	explicitKey   bool
	executorScope execution.Scope
	prefix        []string
	read          ReadOptions
	hints         Hints
	err           error
}

func (g *Galaxy[T]) Query() *Orbit[T] { return &Orbit[T]{g: g} }
func (o *Orbit[T]) Cluster(fn func(*ClusterBuilder)) *Orbit[T] {
	b := new(ClusterBuilder)
	if fn != nil {
		fn(b)
	}
	o.input.Clusters = append(o.input.Clusters, query.Cluster{Catalysts: b.items})
	return o
}
func (o *Orbit[T]) InPartition(pk ...string) *Orbit[T] {
	if o.across || o.executorScope != "" {
		o.err = validation("conflicting partition scopes")
	}
	o.explicitKey = true
	o.pk = append([]string(nil), pk...)
	return o
}

// AcrossPartitions queries only the supplied complete logical partition keys.
func (o *Orbit[T]) AcrossPartitions(keys [][]string) *Orbit[T] {
	o.across = true
	if o.explicitKey || len(o.pk) != 0 || o.executorScope != "" {
		o.err = validation("conflicting partition scopes")
		return o
	}
	maxKeys := defaultScatterPartitions
	if o.g.options.scatter != nil {
		maxKeys = o.g.options.scatter.MaxPartitions
	}
	if len(keys) == 0 || len(keys) > maxKeys {
		o.err = validation("scatter-gather requires 1 to %d partition keys", maxKeys)
		return o
	}
	o.partitions = make([][]string, len(keys))
	for i, key := range keys {
		if _, err := o.g.metadata.explicitKey(key); err != nil {
			o.err = err
			return o
		}
		o.partitions[i] = append([]string(nil), key...)
	}
	return o
}

// AcrossContainer uses the configured query executor for a full-container query.
func (o *Orbit[T]) AcrossContainer() *Orbit[T] {
	return o.setExecutorScope(execution.Container, nil)
}

// InPartitionPrefix uses the configured executor for a nonempty hierarchical key prefix.
func (o *Orbit[T]) InPartitionPrefix(prefix ...string) *Orbit[T] {
	if len(prefix) == 0 || len(prefix) >= o.g.metadata.componentCount {
		o.err = validation("partition prefix requires a known hierarchical key and fewer components than its full key")
		return o
	}
	if err := validateKeyComponents(prefix); err != nil {
		o.err = err
		return o
	}
	return o.setExecutorScope(execution.PartitionPrefix, prefix)
}

func (o *Orbit[T]) setExecutorScope(scope execution.Scope, prefix []string) *Orbit[T] {
	if o.explicitKey || len(o.pk) != 0 || o.across || o.executorScope != "" {
		o.err = validation("conflicting partition scopes")
		return o
	}
	o.executorScope, o.prefix = scope, append([]string(nil), prefix...)
	return o
}
func (o *Orbit[T]) Top(n int) *Orbit[T] {
	if n < 1 {
		o.err = validation("TOP must be positive")
	}
	o.input.Columns.Top = n
	return o
}
func (o *Orbit[T]) Distinct() *Orbit[T] { o.input.Columns.IsDistinct = true; return o }
func (o *Orbit[T]) Select(columns ...string) *Orbit[T] {
	o.input.Columns.Names = append([]string(nil), columns...)
	return o
}

// OrderBy sorts ascending. An optional alias names the declared join alias that owns column.
func (o *Orbit[T]) OrderBy(column string, alias ...string) *Orbit[T] {
	return o.orderBy(column, query.Asc, alias)
}
func (o *Orbit[T]) OrderByDescending(column string, alias ...string) *Orbit[T] {
	return o.orderBy(column, query.Desc, alias)
}
func (o *Orbit[T]) orderBy(column string, direction query.Direction, alias []string) *Orbit[T] {
	s := query.Sorting{Column: column, Direction: direction}
	if len(alias) > 0 {
		s.Alias = alias[0]
	}
	o.input.Sorting = append(o.input.Sorting, s)
	return o
}
func (o *Orbit[T]) GroupBy(columns ...string) *Orbit[T] {
	o.input.Groups = append([]string(nil), columns...)
	return o
}
func (o *Orbit[T]) Aggregate(column string, ag query.Aggregate) *Orbit[T] {
	o.input.Columns.Aggregates = append(o.input.Columns.Aggregates, query.AggregationOption{Column: column, Aggregate: ag})
	return o
}
func (o *Orbit[T]) Join(join query.JoinOptions) *Orbit[T] { o.input.Columns.Join = &join; return o }
func (o *Orbit[T]) Project(fn func(*query.ProjectionBuilder)) *Orbit[T] {
	b := new(query.ProjectionBuilder)
	if fn != nil {
		fn(b)
	}
	p := b.Build()
	o.input.Columns.Projection = &p
	return o
}
func (o *Orbit[T]) WithConsistency(level azcosmos.ConsistencyLevel) *Orbit[T] {
	v, e := copyConsistency(&level)
	o.read.ConsistencyLevel = v
	if e != nil {
		o.err = e
	}
	return o
}
func (o *Orbit[T]) WithHints(h Hints) *Orbit[T] { o.hints = h; return o }
func (o *Orbit[T]) GenerateQuery() (query.Statement, error) {
	if o.err != nil {
		return query.Statement{}, o.err
	}
	input := o.input
	if input.NamingPolicy == nil {
		input.NamingPolicy = o.g.options.namingPolicy
	}
	s, e := query.Build(input)
	if e != nil {
		return s, validation("%s", e)
	}
	return s, nil
}
func (o *Orbit[T]) List(ctx context.Context) ([]T, Gravity, error) { return ListAs[T](ctx, o) }
func (o *Orbit[T]) Get(ctx context.Context) (T, Gravity, error)    { return GetAs[T](ctx, o) }
func (o *Orbit[T]) Paged(ctx context.Context, p query.Page) ([]T, Gravity, error) {
	return PagedAs[T](ctx, o, p)
}

// WithWeights supplies RRF weights. The query builder validates their rank count.
func (o *Orbit[T]) WithWeights(weights ...float64) *Orbit[T] {
	b, e := json.Marshal(weights)
	if e != nil {
		o.err = validation("invalid rank weights")
		return o
	}
	o.input.Sorting = append(o.input.Sorting, query.Sorting{Column: string(b), Direction: query.Weighted})
	return o
}
