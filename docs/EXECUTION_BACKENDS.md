# Query execution backends

[Cross-partition policy](CROSS_PARTITION.md) · [Scatter-gather](SCATTER_GATHER.md) · [UniverseQuery parity](FEATURE_PARITY.md)

The core uses `azcosmos v1.5.0` and builds without cgo. Point operations, provisioning, and transactions always use the client supplied to `gosmos.New`. Ordinary queries use the existing v1 pager. Its tokens, hints, and error classification keep their existing contract.

`WithScatterGather` enables explicit sets of complete logical keys through that same v1 client. Gosmos chooses the combination and reduction from the query builder's structured inputs. Each partition request remains a parameterized, scoped v1 query.

## Configure an alternate query executor

Implement [the execution contract](../execution/execution.go) in an independent package or module. Bind the executor to the same account, database, container, and authorization context as the repository. Configure it with `gosmos.WithQueryExecutor(executor)`. Use `AcrossContainer()` or `InPartitionPrefix(...)` on each query that should use it. An explicit prefix must be nonempty and shorter than the known hierarchical key width. A complete key still uses `InPartition`.

The execution contract uses SDK-neutral statement, scope, options, and raw JSON page types. `Validate` tests the complete request without I/O. Implementations should reject unsupported combinations of shape, operation, consistency, and options through `execution.ErrUnsupported`. `Open` must honor the authorized scope, and `Close` must release its resources on early return. For `Paged`, validate incoming continuation state against the backend, query, bindings, and scope. Return an opaque resumable token for each nonterminal page. Gosmos never uses that token to choose a scope.

Alternate queries require a non-Session consistency override supplied explicitly through the repository or operation. The two clients have separate session state. Gosmos rejects an inherited account default or an explicit Session request on this path. Alternate queries bypass the repository cache. `WithCrossPartition(false)` still blocks both alternate scopes. A rejection or transport failure has no alternate routing fallback.

## Azure Cosmos DB Go SDK v2 assessment

Gosmos exposes the integration contract. It does not ship a v2 adapter. The reviewed Go v2 snapshot at `4556695` describes an unreleased API backed by native driver v0.3.0. The API and deployment contract are still provisional. Revisit a separate query-only Go module once a pinned SDK, driver, and target build can be validated end to end. Session compatibility requires a separate proof before allowing it in a mixed-backend repository. [Go SDK v2 documentation](https://pkg.go.dev/github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos/v2)

| Capability | Reviewed upstream evidence |
|---|---|
| Full-container and hierarchical prefix scopes | Documented scope constructors |
| ORDER BY and TOP | Ordered cross-partition checkpoint tests documented. Some buffered plans require finite TOP/LIMIT |
| Continuation | Driver checkpoint where supported. Some buffered plans cannot be checkpointed |
| Aggregates | Published v0.3.0 rejects cross-partition COUNT and SUM. [Rust issue](https://github.com/Azure/azure-sdk-for-rust/issues/4749) |
| DISTINCT, GROUP BY, vector, full-text and hybrid | No Gosmos verified capability |
| Concurrency and buffering | Initial fan-out cap is documented. It does not cap splits or resume, and buffered-window tuning is unavailable through the reviewed ABI |
| Cancellation, retries, and RU | Driver owns retries. Cancelling a Go wait can leave native work draining. RU is available when completion reports it |
| Authentication and consistency | Account-key and Microsoft Entra authentication are documented. Mixed-client session continuity is unverified |

The reviewed Go binding uses cgo on macOS ARM64 and glibc Linux AMD64. It uses an unavailable-driver stub with cgo disabled and on other targets. Native archives for more platforms appear in the distribution repository, including Linux ARM64 and musl, but that alone does not establish Go binding support. macOS AMD64, Windows, Linux ARM64, Alpine, and cross-compilation have no verified Gosmos adapter build. A container image for a future adapter needs the correct target and C toolchain for linking. The supported binding links its target-specific archive at build time, with no runtime download or sidecar. [Go build requirements](https://pkg.go.dev/github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos/v2#readme) · [Native distribution](https://github.com/Azure/azure-cosmos-driver)

The native distribution publishes checksums, provenance, an SBOM, and license and notice files. An adapter must pin the SDK and its archive modules, verify those artifacts, and review redistribution notices for built executables. The core has no dependency on these modules. [Native distribution metadata](https://github.com/Azure/azure-cosmos-driver)
