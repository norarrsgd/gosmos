package repository

import (
	"container/heap"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/norarrsgd/gosmos/execution"
)

const maxExactQueryInteger = 1<<53 - 1

func exactQueryInteger(value json.RawMessage) (int64, error) {
	integer, err := strconv.ParseInt(string(value), 10, 64)
	if err != nil || integer < -maxExactQueryInteger || integer > maxExactQueryInteger {
		return 0, fmt.Errorf("%w: expected an integer in the exact JSON number range", ErrUnsupportedCrossPartition)
	}
	return integer, nil
}

type orderedPartition struct {
	pager execution.Pager
	page  [][]byte
	item  []byte
	value int64
	index int
}

func (s *scatterRun) advance(ctx context.Context, stream *orderedPartition) error {
	stream.item = nil
	for len(stream.page) == 0 {
		if !stream.pager.More() {
			s.markExhausted()
			return nil
		}
		page, err := s.fetch(ctx, stream.pager)
		if err != nil {
			return err
		}
		stream.page = page.Items
	}
	item := stream.page[0]
	stream.page[0] = nil
	stream.page = stream.page[1:]
	value := json.RawMessage(item)
	for _, segment := range s.plan.sortPath {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(value, &fields); err != nil {
			return fmt.Errorf("%w: missing or malformed sort field", ErrUnsupportedCrossPartition)
		}
		value = fields[segment]
	}
	number, err := exactQueryInteger(value)
	if err != nil {
		return err
	}
	stream.item, stream.value = item, number
	return nil
}

type orderedHeap struct {
	streams []*orderedPartition
	desc    bool
}

func (h orderedHeap) Len() int      { return len(h.streams) }
func (h orderedHeap) Swap(i, j int) { h.streams[i], h.streams[j] = h.streams[j], h.streams[i] }
func (h orderedHeap) Less(i, j int) bool {
	a, b := h.streams[i], h.streams[j]
	if a.value == b.value {
		return a.index < b.index
	}
	if h.desc {
		return a.value > b.value
	}
	return a.value < b.value
}
func (h *orderedHeap) Push(x any) { h.streams = append(h.streams, x.(*orderedPartition)) }
func (h *orderedHeap) Pop() any {
	last := len(h.streams) - 1
	x := h.streams[last]
	h.streams[last] = nil
	h.streams = h.streams[:last]
	return x
}

func (s *scatterRun) ordered(ctx context.Context) ([][]byte, error) {
	streams := make([]orderedPartition, len(s.keys))
	defer func() {
		for i := range streams {
			if streams[i].pager != nil {
				streams[i].pager.Close()
			}
		}
	}()
	err := s.parallel(ctx, func(ctx context.Context, i int) error {
		pager, err := s.open(ctx, i)
		if err != nil {
			return err
		}
		streams[i] = orderedPartition{pager: pager, index: i}
		return s.advance(ctx, &streams[i])
	})
	if err != nil {
		return nil, err
	}
	h := orderedHeap{desc: s.plan.desc}
	for i := range streams {
		if streams[i].item != nil {
			h.streams = append(h.streams, &streams[i])
		}
	}
	heap.Init(&h)
	rows := [][]byte{}
	for h.Len() > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(rows) >= s.options.MaxResults {
			return nil, fmt.Errorf("%w: returned results", ErrQueryBudget)
		}
		stream := h.streams[0]
		rows = append(rows, stream.item)
		if len(rows) == s.plan.top {
			break
		}
		if err := s.advance(ctx, stream); err != nil {
			return nil, scatterPartitionError{index: stream.index, err: err}
		}
		if stream.item == nil {
			heap.Pop(&h)
		} else {
			heap.Fix(&h, 0)
		}
	}
	return rows, ctx.Err()
}
