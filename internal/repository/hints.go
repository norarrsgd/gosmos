package repository

type Strategy string

const (
	Auto            Strategy = ""
	SinglePartition Strategy = "SinglePartition"
	Gateway         Strategy = "Gateway"
)

// Hints configures query execution options.
type Hints struct {
	Strategy                             Strategy
	MaxItemCount                         int32
	ResponseContinuationTokenLimitInKB   int32
	MaxConcurrency, MaxBufferedItemCount int
	EnableOptimisticDirectExecution      bool
}
