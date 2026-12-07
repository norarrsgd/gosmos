# UniverseQuery feature parity

[Query execution](QUERY_EXECUTION.md) · [Scatter-gather](SCATTER_GATHER.md) · [Execution backends](EXECUTION_BACKENDS.md)

UniverseQuery delegates database execution to the .NET Cosmos SDK. The baseline and current Gosmos v1 columns refer to the default path. A generated statement only establishes SQL-generation support. Service features, data, indexing, and routing still determine execution.

| Query capability | UniverseQuery | Gosmos v1 before and now | Gosmos scatter-gather | Optional Go v2 upstream |
|---|---|---|---|---|
| Complete logical key | .NET SDK | v1 SDK | Each supplied key is complete | Documented |
| Simple keyless filters and projections | .NET SDK | Gateway supported shapes | Caller-supplied keys | Full-container scope documented |
| Explicit sets of logical keys | Caller composition or query filter | No coordinator | Bounded execution and merge | No Gosmos adapter |
| Global ORDER BY and TOP | .NET SDK query pipeline | Complete key only | One sort field on integer whole-document data. Unordered TOP also supported | Documented ordered-query tests and shape restrictions |
| Global query Get | .NET SDK query pipeline | Complete key only | First result under supported ordering and TOP | No Gosmos adapter |
| Global COUNT, SUM, MIN, MAX, AVG | .NET SDK for supported queries | Complete key only | One flat aliased aggregate with documented numeric limits | COUNT and SUM blocked in reviewed driver |
| DISTINCT and GROUP BY | .NET SDK with shape and paging restrictions | Complete key only | Rejected | Unverified |
| Vector, full-text, hybrid ranking | .NET SDK and service policies | Complete key only | Rejected | Unverified |
| Continuation paging | .NET SDK where resumable | Existing SDK token | Rejected | Checkpoints for supported plans |
| Hierarchical prefix | Depends on .NET query scope | Complete logical keys only | Complete logical keys only | Scope documented, no Gosmos adapter |

| Repository capability | UniverseQuery | Gosmos before | Gosmos now |
|---|---|---|---|
| Bulk worker count | Configurable | Four | Four by default, configurable independently of queries |
| Tuner recommendations | Applied by query strategy | Advisory | Advisory by default, opt-in measured page size on v1 lists |
| Join-alias sorting | `Sorting.Option.Alias` | Unavailable | `Sorting.Alias` limited to `c` or the declared join; single complete key verified on the vNext emulator, live service unverified, rejected by scatter-gather |
| Conditional patch | Atomic SDK predicate | Supported | Typed `PatchCondition` on point, `Atomic`, and `Bulk` patches; wire-tested offline and verified on the vNext emulator (U+0000 values do not match there); live service unverified |
| Stored procedures | .NET SDK Scripts client | Unavailable | v1 data-plane client has no public stored procedure operations |

The vendored Universe-derived corpus covers SQL and bound parameter regression. Dedicated Go execution tests exercise the coordinator with deterministic pages. A live test is opt-in for a dedicated Cosmos fixture. The documented Go v2 capabilities are upstream evidence, and no Gosmos v2 binary or deployment is certified.

The optional corpus exporter's [`FixtureOutput.Complete`](../tools/UniverseCorpusExporter/FixtureOutput.cs) publishes the completed private staging directory in one move. Export writes stay in that staging directory so the exporter never opens individual files under the caller-supplied output path.
