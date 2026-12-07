# Explicit multi-partition queries

[Query execution](QUERY_EXECUTION.md) · [Execution backends](EXECUTION_BACKENDS.md)

Enable scatter-gather on a repository and supply the complete logical keys for each query.

```go
orders, err := gosmos.New[Order](client, "shop", "orders",
    gosmos.WithScatterGather(gosmos.ScatterGatherOptions{
        MaxPartitions: 20, MaxConcurrency: 4,
    }))
if err != nil {
    return err
}

rows, gravity, err := orders.Query().
    AcrossPartitions([][]string{{"tenant-1"}, {"tenant-2"}}).
    OrderByDescending("score").Top(10).List(ctx)
```

For hierarchical keys, supply each component in schema order. The builder copies the keys, validates their width and encoding, and deduplicates identical keys in first-supplied order. Empty sets, mixed scopes, and unknown or incomplete key widths fail before transport. `WithCrossPartition(false)` takes precedence over `WithScatterGather`. The application must authorize each key before passing it to Gosmos.

## Supported operations

- Unordered filters, field and object projections, and plain document-array joins work with `List` and `ListAs`. Results are concatenated in supplied partition order. Service row order within a partition is unspecified without ORDER BY.
- For unordered TOP and query-based Get, Gosmos takes rows in supplied partition order and stops after the global limit. Without a sort the selected rows depend on the service's order. Multi-partition Get keeps the configured shape, sets TOP 1, and returns `ErrNotFound` on exhaustion.
- A single ascending or descending property sort on whole documents is supported when the sort values are JSON integer literals in the range −(2⁵³−1) through 2⁵³−1. Use a deterministic naming policy so the SQL path and decoded sort path match. Missing sort fields, nulls, other JSON types, decimals, and values outside that range fail if encountered. The coordinator merges ordered partition streams by heap, breaking equal values by input partition order. The tie order within a partition is the service's order. Local TOP limits per-partition work, and the merge applies the global TOP.
- A flat `Project` containing one aliased COUNT, SUM, MIN, MAX, or AVG can execute with `ListAs`. COUNT sums service partial counts. The other operations fetch the selected operand and reduce it per partition before combining partials. Missing values are skipped. The numeric contract is the same integer range as ordering. SUM and AVG also require the sum of absolute operand values to fit that range, so accumulation stays exact. Nulls, mixed types, invalid JSON, and out-of-domain numbers fail explicitly. AVG divides the merged sum by the number of contributing values. Empty input returns zero for COUNT and SUM and omits the alias for MIN, MAX, and AVG.

`Paged`, DISTINCT, GROUP BY, multiple or nested aggregates, ordering over projections or joins (including join-alias sorts), multi-column ordering, and vector or relevance ranking are outside the supported scatter-gather shapes. `GenerateQuery` remains available to inspect valid SQL that the executor would reject.

## Limits and failures

Zero-valued options use these defaults.

| Option | Default | Maximum configurable value |
|---|---:|---:|
| `MaxPartitions` (submitted keys) | 100 | 1,000 |
| `MaxConcurrency` (partition fetches) | 4 | 64 |
| `MaxBufferedItems` | 10,000 | 100,000 |
| `MaxBufferedBytes` (raw JSON) | 16 MiB | 256 MiB |
| `MaxResults` | 10,000 | 100,000 |
| `MaxPages` | 1,000 | 10,000 |
| `MaxTokenBytes` (per SDK token) | 16 KiB | 128 KiB |
| `Timeout` | 30 seconds | 10 minutes |
| `MaxRU` | Disabled | Any finite positive value |

The raw JSON caps apply to responses when Gosmos receives them from the SDK. SDK response decoding, in-flight pages, and application model decoding have their own allocations. The RU limit is best effort and can be exceeded by requests already in flight. Budget errors wrap `ErrQueryBudget`. A failed partition cancels outstanding fetches, returns no successful result or continuation token, and preserves the request charges available to the library. The underlying cause remains available through `errors.Is` and `errors.As`.

The stable client applies the effective Cosmos read consistency to each partition request. The combined result is not an atomic snapshot. Scatter results bypass the document cache. Optional tuner storage records strategy, fetch charge, and outcome through its existing schema. `ScatterGatherOptions.Observe` receives redacted timing, request charge, page count, partition exhaustion, and termination information. The callback must be safe for concurrent queries and runs synchronously.

## Verify against a dedicated test container

`TestLiveScatterGather` is read-only. Use an isolated test database and a test container partitioned by `/tenant`. Seed two records with scores 9 and 3 in `scatter-a`, and two with scores 7 and 1 in `scatter-b`. Give each record a unique `id` within its logical partition. The test checks the global top three scores and the average.

With dedicated test credentials set in `GOSMOS_TEST_CONNECTION_STRING`, `GOSMOS_TEST_DATABASE`, and `GOSMOS_TEST_CONTAINER`, run:

```sh
GOSMOS_SCATTER_TEST_ONLY=1 go test . -run '^TestLiveScatterGather$'
```
