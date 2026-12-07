# Caching, query statistics, and storage

[Documentation home](../README.md) · [Execution options](QUERY_EXECUTION.md) · [Transactions](BATCHES_AND_PATCH.md)

Document caching avoids repeated reads. Query statistics record the cost and outcome of executed queries. Both are opt-in repository options; neither changes the document schema.

## Document cache

```go
orders, err := gosmos.New[Order](client, "shop", "orders",
    gosmos.WithCache(500, 2*time.Minute))
if err != nil {
    return err
}
```

Both capacity and TTL must be positive. `WithCache` applies default serialized byte budgets of 1 MiB per entry and 32 MiB total. Use `WithCacheBudgets(maxEntries, ttl, maxEntryBytes, maxTotalBytes)` to configure custom positive byte budgets. Budgets measure serialized JSON entry bytes, not Go heap usage.

The cache belongs to that repository instance; constructing a second repository does not share its entries, even if it uses the same SDK client and container.

### What is cached

| Operation | Cached |
|---|---|
| Point `Galaxy.Get` | Yes |
| Single-result `Orbit.Get` / `GetAs` | Yes |
| `List` / `ListAs` | No |
| `Paged` / `PagedAs` | No |
| Any read with explicit consistency | No |

Entries contain serialized data. Cache reads deserialize independent values. Point-read cache hits retain the cached ETag and return zero RU. Query-based hits also return zero RU. Scatter-gather and alternate executors bypass the document cache, so their results and authorization contexts never share a cache entry with v1 reads.

Keys are hashes of operation inputs. Single-result query keys distinguish the normalized SQL, bindings, partition key, and result type; changing projection or parameter values does not reuse an unrelated result.

### TTL and eviction

The bound is first-in-first-out, not least-recently-used. Reading an entry does not refresh its TTL or promote it in the eviction order. Replacing an entry removes and reinserts it with a new expiry. Expired entries are treated as misses.

Entries larger than the per-entry or total serialized byte budget are skipped; an oversized replacement removes any previous entry for that key without leaving stale data cached. When adding an entry would exceed the entry count or total byte budget, the oldest entries are evicted until both limits hold. TTL does not arrange a background refresh; an expired read goes back to the service.

### Mutation invalidation

Create, replace, remove, patch, and batch execution evict only the affected point entries (by ID and partition key) while invalidating all cached single-result query entries in the same repository. Unrelated point entries survive writes. Failed or uncertain transport outcomes still evict the submitted keys, and `Atomic` and `Bulk` batches evict every submitted key, including on partial success. Advancing the cache version prevents concurrent in-flight reads from repopulating stale data after an invalidation.

This is process-local caching. A write through another repository, SDK client, or process does not notify this instance; the cached value can remain visible until expiry. Choose TTL to match your application's tolerance for external writes, or leave caching disabled.

### Consistency overrides bypass the cache

```go
level := azcosmos.ConsistencyLevelStrong
fresh, gravity, err := orders.Get(ctx, "order-1", []string{"tenant-1"},
    gosmos.ReadOptions{ConsistencyLevel: &level})
if err != nil {
    return err
}
_ = fresh
_ = gravity
```

Any explicit level bypasses lookup and population, whether supplied per call or through `WithConsistency` on the repository. It does not refresh or evict an existing cached read. A later default read can still retrieve the older entry until its TTL expires or a mutation invalidates it.

Invalid levels fail before cache access. An explicit consistency request never silently falls back to cached data.

## Record query executions

```go
statistics := tuner.NewMemory()
orders, err := gosmos.New[Order](client, "shop", "orders",
    gosmos.WithTuner(statistics))
if err != nil {
    return err
}
rows, gravity, err := orders.Query().InPartition("tenant-1").List(ctx)
if err != nil {
    return err
}
if gravity.StatisticsError != nil {
    // Handle an optional statistics-storage failure separately.
}
_ = rows
```

Automatic recording covers query execution paths, not CRUD or transaction requests. A single-result query served from the document cache does not record a database execution sample.

| Sample field | Meaning |
|---|---|
| `Hash` | SHA-256 of normalized SQL |
| `RU` | Query request charge |
| `Duration` | Elapsed query execution time |
| `Count` | Number of returned results |
| `Success` | Whether execution returned an error |
| `Timestamp` | Start time of the recorded execution |
| `Strategy` | Partition-scoped or gateway classification |
| `Hints` | Recorded execution configuration; automatic recording captures page-size hint |

SQL normalization removes generated parameter names from the hash while preserving quoted text. Parameter values are not included in the hash. Queries with the same structure but different values can therefore share a statistics group.

A statistics write failure is returned in `Gravity.StatisticsError`. It does not replace a successful database result or obscure the query's primary error. Recording has its own bounded context, so a cancelled query can still attempt to record its outcome.

## Recommend settings

```go
statement, err := orders.Query().
    Cluster(func(c *gosmos.ClusterBuilder) { c.Eq("status", "open") }).
    InPartition("tenant-1").GenerateQuery()
if err != nil {
    return err
}
normalized, _ := query.Normalize(statement.Text)
hash := fmt.Sprintf("%x", sha256.Sum256([]byte(normalized)))
recommendation, err := tuner.Recommend(ctx, statistics, hash, time.Now())
if err != nil {
    return err
}
_ = recommendation.Strategy
_ = recommendation.Hints
```

Recommendation rules:

| Rule | Threshold or selection |
|---|---|
| History window | Last 24 hours, excluding future timestamps |
| Overall minimum | 10 samples |
| Candidate hint configuration | At least 3 samples |
| Candidate strategy | At least 5 samples |
| Hint preference | Lower average RU, then higher success rate |
| Strategy preference | Higher success rate, then lower average RU |

Insufficient history returns an empty recommendation without an error. Recommendations are advisory by default. To opt in, configure `WithTuner(storage)` and `WithAutomaticTuning(maxPageSize)`. Gosmos applies only a measured page-size hint to a v1 `List` with no explicit hints. Candidates require ten successful samples on the same v1 strategy and three for the candidate size. The applied size is capped by `maxPageSize`. Automatically tuned runs use a separate statistics hash so they do not reinforce their own recommendations. The caller's scope and consistency still apply, and a tuning lookup error is reported through `Gravity.StatisticsError`.

Use the effective fields when constructing `gosmos.Hints` for a new query. Buffer/concurrency compatibility fields have no query-execution effect; a suggested single-partition strategy still requires a partition key.

### Shape-based defaults

```go
defaults := tuner.Defaults("aggregation")
_ = defaults.PageSize
_ = defaults.BufferSize
```

| Kind | Page size | Buffer size | Other recommendation |
|---|---|---|---|
| `vector`, `fulltext`, `hybrid` | 50 | 50 | — |
| `aggregation` | 500 | 1,000 | — |
| `complex` | Unset | Unset | Concurrency 1, continuation limit 1 KB |
| Other values | Unset | Unset | None |

Call `Defaults` explicitly with an application-chosen kind. Gosmos does not automatically classify a query and apply these settings. Buffer and concurrency recommendations remain advisory compatibility values in the Go execution layer.

## Choose statistics storage

| Storage | Setup | Retention | Suitable use |
|---|---|---|---|
| `tuner.NewMemory()` | No filesystem | Latest 1,000 records per store | Process-local observations |
| `tuner.NewFile(path)` | Existing protected directory on Unix or Windows | Latest 1,000 records, up to 4 MiB | Small persistent history, one process per file |
| `tuner/sqlite.Open(path)` | Separate module and driver | Latest 10,000 records per database (`sqlite.MaxSamples`) | SQLite-backed history |

All stores implement `Record(context.Context, Sample)` and `Samples(context.Context, hash, since)`.

### JSON file storage

The following uses an application-owned directory beneath the operating system's user-cache location. Do not derive statistics paths from request parameters.

```go
base, err := os.UserCacheDir()
if err != nil {
    return err
}
directory := filepath.Join(base, "gosmos")
if err = os.MkdirAll(directory, 0700); err != nil {
    return err
}
statistics, err := tuner.NewFile(filepath.Join(directory, "query-statistics.json"))
if err != nil {
    return err
}
_ = statistics
```

Paths must be absolute and already clean. On Unix, the resolved parent must exist, belong to the current user, and allow writes only by that user. Both stores check each configured directory entry and each symlink target. A sticky shared directory such as `/tmp` is accepted only for entries owned by the current user or root. On macOS, the stores also reject extended ACL grants that allow protected entries to be modified or statistics files to be read.

On Windows, use a drive-letter path through directories without junctions or other reparse points. The stores check the Windows ACLs along that path and on opened files. The current user, local administrators, SYSTEM, and Windows TrustedInstaller are trusted. A private folder under the user's cache directory is suitable when it inherits private permissions. Filesystems that cannot supply the required ownership or ACL checks can use the memory store.

The JSON store resolves permitted parent-directory symlinks once. [`File.lock`](../tuner/file.go) closes its lookup handle before waiting so each queued caller does not consume a directory descriptor. It reopens and verifies the resolved directory's identity after acquiring the lock. Reads reject symlink entries and verify the identity and access rules of the opened regular file. [The Unix read flags](../tuner/file_unix.go) use nonblocking open so a special file substituted before that verification cannot stall the reader.

Each record write reads the current history, keeps the newest 1,000 records, and replaces the file through a private temporary file and rename. The store rejects reads or writes over 4 MiB and preserves the existing history on that error. [`File.Record`](../tuner/file.go) omits `fsync` because the history is advisory, so a crash can leave a truncated file.

[`lockStatisticsFile`](../tuner/file.go) serializes callers within a process by file identity or case-insensitive path. Identity groups existing aliases such as hard links and filesystem normalization variants. Path matching also coordinates writes before the file exists. Entries are removed when the last holder or waiter leaves. A waiting caller stops when its context ends. Use one writer process per file.

If a file contains invalid JSON, storage moves it aside under `.gosmos-corrupt-*` and starts with empty history. Recovery preserves the old bytes for inspection instead of overwriting them; Gosmos never deletes these backups, so repeated corruption accumulates them and the application should prune them. Storage methods can return filesystem errors if backup or replacement fails.

### SQLite storage

SQLite is a nested module, `github.com/norarrsgd/gosmos/tuner/sqlite`, using the pure-Go driver `modernc.org/sqlite`. The core module does not import the driver.

For local development, replace both modules in the consuming application:

```sh
go mod edit -require=github.com/norarrsgd/gosmos/tuner/sqlite@v0.0.0
go mod edit -replace=github.com/norarrsgd/gosmos/tuner/sqlite=/absolute/path/to/gosmos/tuner/sqlite
go mod edit -replace=github.com/norarrsgd/gosmos=/absolute/path/to/gosmos
go mod tidy
```

Replace the absolute paths before running the commands. Import storage with an alias to distinguish it from other SQLite packages:

```go
import statisticsqlite "github.com/norarrsgd/gosmos/tuner/sqlite"
```

```go
statistics, err := statisticsqlite.Open(filepath.Join(directory, "query-statistics.db"))
if err != nil {
    return err
}
defer statistics.Close()
orders, err := gosmos.New[Order](client, "shop", "orders",
    gosmos.WithTuner(statistics))
if err != nil {
    return err
}
_ = orders
```

Close the store after the repositories using it have finished. It uses the same directory and file access rules as the JSON store. The database creates its sample table if needed and serializes access through one database connection.

Construction keeps the resolved directory and database file open, establishes the SQLite connection, and verifies the identity and access rules of SQLite's live main database before creating the schema. [`sqlite.Open`](../tuner/sqlite/storage.go) escapes the filename in a `file:` URI so the driver treats characters such as `#` and `%` as part of the filename. A replaceable directory entry, a final-component symlink, an ownership or permission mismatch, or a live database identity mismatch fails construction before schema statements run.

[`Storage.Record`](../tuner/sqlite/storage.go) inserts and prunes in one transaction so cancellation cannot leave an unpruned insert. The store deletes only the oldest rows, so its rowids increase with each append. It prunes through the latest inserted rowid minus the retention limit. There is no background batch queue or application-level retry loop.

### Access-check implementation

The Unix [`ResolveDirectory`](../internal/securepath/directory_unix.go) walks relative symlink targets in component order. Resolving links before processing `..` preserves filesystem traversal semantics.

The macOS [`checkACL`](../internal/securepath/acl_darwin.go) uses Darwin's extended-security attribute. After the response length and returned attribute set, an attribute reference points to an XNU `kauth_filesec` with a magic value, two UUIDs, an entry count, and flags. Each entry contains a UUID, flags, and rights. The syscall receives the exact size of a buffer that fits the kernel limit of 128 entries. The path form uses no-follow mode, and the file form checks the opened descriptor. The parser bounds-checks the reference and entry count before inspecting any entry. For private statistics files, the read mask covers both read-data and generic-read grants.

Windows [`checkDirectoryACL`](../internal/securepath/directory_windows.go) distinguishes permission to create a new sibling directory from permission to remove or replace an existing entry. It checks inherited file grants on the private storage directory as well. [`checkWindowsACL`](../internal/securepath/directory_windows.go) reads the trustee SID at the native `ACCESS_ALLOWED_ACE.SidStart` field. [`trustedWindowsSID`](../internal/securepath/directory_windows.go) recognizes the TrustedInstaller service SID because Windows Resource Protection uses it to own system paths.

Storage uses a `samples` table containing hash, timestamp, and JSON sample value, indexed by hash and timestamp. Storage keeps the newest `sqlite.MaxSamples` rows across all query hashes; the application owns the database lifecycle.

## Query recording is separate

`WithRecordQueries(true)` attaches SQL and bound values to `Gravity.Query`. `WithTuner` records execution statistics instead. You can use either option independently.

The default query-recording setting is off. Enable it only where the application deliberately handles the associated data; vectors, document IDs, search terms, and other parameters can be sensitive.

[Back to execution options →](QUERY_EXECUTION.md)
