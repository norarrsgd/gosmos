// Package execution defines the contract for optional Gosmos query backends.
package execution

import (
	"context"
	"errors"

	"github.com/norarrsgd/gosmos/query"
)

// ErrUnsupported identifies a request the backend cannot execute as specified.
var ErrUnsupported = errors.New("query backend does not support the request")

type Scope string

const (
	Partition       Scope = "partition"
	Partitions      Scope = "partitions"
	PartitionPrefix Scope = "partition-prefix"
	Container       Scope = "container"
)

type Mode string

const (
	List Mode = "list"
	Get  Mode = "get"
	Page Mode = "page"
)

// Request contains a validated statement and an explicit routing scope.
// Key is used for Partition and PartitionPrefix. Keys is used for Partitions.
// Consistency is a Cosmos consistency level, or empty for the backend default.
type Request struct {
	Statement                 query.Statement
	Scope                     Scope
	Key                       []string
	Keys                      [][]string
	Mode                      Mode
	Consistency               string
	PageSizeHint              int
	ContinuationToken         string
	ContinuationKB            int
	MaxConcurrentRequests     int
	MaxBufferedItems          int
	OptimisticDirectExecution bool
}

type ResultPage struct {
	Items             [][]byte
	RU                float64
	ContinuationToken string
}

// Pager is scoped to one execution and used sequentially. A page may be
// empty while More is true. On error, report any known charge in ResultPage.
type Pager interface {
	More() bool
	NextPage(context.Context) (ResultPage, error)
	Close()
}

// Executor must be safe for concurrent use and bound to the same account and
// container as the repository. Validate describes support for the complete
// request without network I/O, including explicit hints and continuation tokens.
// Open must honor that scope without fallback. A continuation token must never
// override the validated statement or scope. Paged requests require the pager
// to provide a resumable token whenever it has more results.
type Executor interface {
	Validate(Request) error
	Open(context.Context, Request) (Pager, error)
}
