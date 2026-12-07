package repository

import (
	"reflect"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/execution"
	"github.com/norarrsgd/gosmos/internal/cache"
	"github.com/norarrsgd/gosmos/tuner"
)

type galaxyOptions struct {
	namingPolicy      func(string) string
	statistics        tuner.Storage
	cache             *cache.Cache
	consistency       *azcosmos.ConsistencyLevel
	recordQueries     bool
	crossPartition    bool
	autoProvision     bool
	partitionKeyCount int
	scatter           *ScatterGatherOptions
	queryExecutor     execution.Executor
	bulkConcurrency   int
	tuningMaxPageSize int
}

type Option func(*galaxyOptions) error

// WithNamingPolicy transforms source query path segments, not entity JSON tags or projection output names.
func WithNamingPolicy(policy func(string) string) Option {
	return func(o *galaxyOptions) error {
		if policy == nil {
			return validation("naming policy is nil")
		}
		o.namingPolicy = policy
		return nil
	}
}

func WithTuner(storage tuner.Storage) Option {
	return func(o *galaxyOptions) error {
		if storage == nil {
			return validation("statistics storage is nil")
		}
		o.statistics = storage
		return nil
	}
}

// WithCache enables process-local document caching for this repository.
func WithCache(maxEntries int, ttl time.Duration) Option {
	return func(o *galaxyOptions) error {
		if maxEntries < 1 || ttl <= 0 {
			return validation("cache requires positive capacity and TTL")
		}
		o.cache = cache.New(maxEntries, ttl)
		return nil
	}
}

// WithCacheBudgets enables process-local document caching bounded by entry count, TTL, and serialized byte budgets.
func WithCacheBudgets(maxEntries int, ttl time.Duration, maxEntryBytes, maxTotalBytes int) Option {
	return func(o *galaxyOptions) error {
		if maxEntries < 1 || ttl <= 0 || maxEntryBytes < 1 || maxTotalBytes < 1 {
			return validation("cache requires positive capacity, TTL, and byte budgets")
		}
		o.cache = cache.NewWithBudgets(maxEntries, ttl, maxEntryBytes, maxTotalBytes)
		return nil
	}
}

func WithConsistency(level azcosmos.ConsistencyLevel) Option {
	return func(o *galaxyOptions) error { copy, err := copyConsistency(&level); o.consistency = copy; return err }
}

func WithRecordQueries(enabled bool) Option {
	return func(o *galaxyOptions) error { o.recordQueries = enabled; return nil }
}

func WithCrossPartition(enabled bool) Option {
	return func(o *galaxyOptions) error { o.crossPartition = enabled; return nil }
}

func WithQueryExecutor(executor execution.Executor) Option {
	return func(o *galaxyOptions) error {
		if executor == nil || (reflect.ValueOf(executor).Kind() == reflect.Pointer && reflect.ValueOf(executor).IsNil()) {
			return validation("query executor is nil")
		}
		o.queryExecutor = executor
		return nil
	}
}

func WithBulkConcurrency(workers int) Option {
	return func(o *galaxyOptions) error {
		if workers < 1 || workers > 64 {
			return validation("bulk concurrency must be between 1 and 64")
		}
		o.bulkConcurrency = workers
		return nil
	}
}

func WithAutomaticTuning(maxPageSize int) Option {
	return func(o *galaxyOptions) error {
		if maxPageSize < 1 || maxPageSize > 1000 {
			return validation("automatic tuning page size limit must be between 1 and 1000")
		}
		o.tuningMaxPageSize = maxPageSize
		return nil
	}
}

// WithPartitionKeyCount declares the complete key width for an untagged PartitionKeyer.
func WithPartitionKeyCount(count int) Option {
	return func(o *galaxyOptions) error {
		if count < 1 || count > 3 {
			return validation("partition key count must be 1 to 3")
		}
		o.partitionKeyCount = count
		return nil
	}
}

// WithAutoProvision enables explicit EnsureProvisioned calls; construction never performs I/O.
func WithAutoProvision(enabled bool) Option {
	return func(o *galaxyOptions) error { o.autoProvision = enabled; return nil }
}
