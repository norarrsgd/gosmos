package tuner

import (
	"context"
	"sync"
	"time"
)

const memoryCapacity = 1000

type Memory struct {
	mu      sync.Mutex
	samples []Sample
	next    int // Oldest sample once the buffer is full.
}

func NewMemory() *Memory { return &Memory{} }

func (m *Memory) Record(ctx context.Context, s Sample) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validate(s); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.samples) < memoryCapacity {
		m.samples = append(m.samples, s)
	} else {
		m.samples[m.next] = s
		m.next = (m.next + 1) % memoryCapacity
	}
	return nil
}

func (m *Memory) Samples(ctx context.Context, hash string, since time.Time) ([]Sample, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := appendFiltered([]Sample{}, m.samples[m.next:], hash, since)
	return appendFiltered(out, m.samples[:m.next], hash, since), nil
}
