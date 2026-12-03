package repository

import (
	"math"
	"time"
	"unicode/utf8"
)

const defaultScatterPartitions = 100

// ScatterGatherOptions caps work for each explicit multi-partition query.
// Zero fields use bounded defaults, except MaxRU, which is optional.
type ScatterGatherOptions struct {
	MaxPartitions    int
	MaxConcurrency   int
	MaxBufferedItems int
	MaxBufferedBytes int
	MaxResults       int
	MaxPages         int
	MaxTokenBytes    int
	Timeout          time.Duration
	MaxRU            float64
	// Observe receives redacted diagnostics for completed or failed executions.
	// Calls run synchronously and may be concurrent across queries.
	Observe func(ScatterGatherDiagnostics)
}

type ScatterGatherDiagnostics struct {
	RequestedPartitions int
	ExhaustedPartitions int
	Pages               int
	RU                  float64
	Duration            time.Duration
	Cancelled           bool
	BudgetExceeded      bool
}

func WithScatterGather(options ScatterGatherOptions) Option {
	return func(o *galaxyOptions) error {
		config := options
		for _, limit := range []struct {
			value   *int
			def     int
			maximum int
		}{
			{&config.MaxPartitions, defaultScatterPartitions, 1000},
			{&config.MaxConcurrency, 4, 64},
			{&config.MaxBufferedItems, 10000, 100000},
			{&config.MaxBufferedBytes, 16 << 20, 256 << 20},
			{&config.MaxResults, 10000, 100000},
			{&config.MaxPages, 1000, 10000},
			{&config.MaxTokenBytes, 16 << 10, 128 << 10},
		} {
			if *limit.value < 0 || *limit.value > limit.maximum {
				return validation("invalid scatter-gather limit")
			}
			if *limit.value == 0 {
				*limit.value = limit.def
			}
		}
		if config.Timeout == 0 {
			config.Timeout = 30 * time.Second
		}
		if config.Timeout < 0 || config.Timeout > 10*time.Minute || config.MaxRU < 0 || math.IsNaN(config.MaxRU) || math.IsInf(config.MaxRU, 0) {
			return validation("invalid scatter-gather timeout or RU budget")
		}
		o.scatter = &config
		return nil
	}
}

func (m entityMetadata) validateScatterKey(key []string) error {
	if _, err := m.explicitKey(key); err != nil {
		return err
	}
	return validateScopedComponents(key)
}

func validateScopedComponents(key []string) error {
	for _, component := range key {
		if len(component) > 2048 || !utf8.ValidString(component) {
			return validation("partition key must contain valid UTF-8 components of at most 2048 bytes")
		}
	}
	return nil
}
