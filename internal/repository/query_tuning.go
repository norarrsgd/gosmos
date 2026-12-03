package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/norarrsgd/gosmos/query"
	"github.com/norarrsgd/gosmos/tuner"
)

func queryStatisticsHash(sql string, automaticallyTuned bool) string {
	normalized, _ := query.Normalize(sql)
	if automaticallyTuned {
		normalized = "automatically-tuned\x00" + normalized
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(normalized)))
}

type successfulQuerySamples struct {
	tuner.Storage
	strategy string
}

func (s successfulQuerySamples) Samples(ctx context.Context, hash string, since time.Time) ([]tuner.Sample, error) {
	samples, err := s.Storage.Samples(ctx, hash, since)
	if err != nil {
		return nil, err
	}
	var eligible []tuner.Sample
	for _, sample := range samples {
		if sample.Success && sample.Strategy == s.strategy && sample.Hints.PageSize > 0 && sample.Hints.PageSize <= 1000 {
			sample.Hints = tuner.Hints{PageSize: sample.Hints.PageSize}
			eligible = append(eligible, sample)
		}
	}
	return eligible, nil
}
