package repository

import (
	"context"
	"errors"
	"math"
	"strconv"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/runtime"
	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
	"github.com/norarrsgd/gosmos/execution"
	policy "github.com/norarrsgd/gosmos/internal/exec"
)

type queryContainer interface {
	NewQueryItemsPager(string, azcosmos.PartitionKey, *azcosmos.QueryOptions) *runtime.Pager[azcosmos.QueryItemsResponse]
}

type gatewayExecutor struct {
	container queryContainer
}

func (g gatewayExecutor) Validate(r execution.Request) error {
	if r.Scope != execution.Partition && r.Scope != execution.Container {
		return execution.ErrUnsupported
	}
	return policy.Guard(r.Statement.Shape, r.Scope == execution.Partition, true)
}

func (g gatewayExecutor) Open(_ context.Context, r execution.Request) (execution.Pager, error) {
	key, err := stringKey(r.Key, len(r.Key))
	if r.Scope == execution.Container {
		key, err = azcosmos.NewPartitionKey(), nil
	}
	if err != nil {
		return nil, err
	}
	opts := &azcosmos.QueryOptions{
		PageSizeHint:                       int32(r.PageSizeHint),
		ResponseContinuationTokenLimitInKB: int32(r.ContinuationKB),
	}
	if r.Consistency != "" {
		level := azcosmos.ConsistencyLevel(r.Consistency)
		opts.ConsistencyLevel = &level
	}
	if r.ContinuationToken != "" {
		opts.ContinuationToken = &r.ContinuationToken
	}
	for _, p := range r.Statement.Params {
		opts.QueryParameters = append(opts.QueryParameters, azcosmos.QueryParameter{Name: p.Name, Value: p.Value})
	}
	return gatewayPager{g.container.NewQueryItemsPager(r.Statement.Text, key, opts)}, nil
}

type gatewayPager struct {
	*runtime.Pager[azcosmos.QueryItemsResponse]
}

func (p gatewayPager) Close() {}

func (p gatewayPager) NextPage(ctx context.Context) (execution.ResultPage, error) {
	response, err := p.Pager.NextPage(ctx)
	page := execution.ResultPage{Items: response.Items, RU: float64(response.RequestCharge)}
	if response.ContinuationToken != nil {
		page.ContinuationToken = *response.ContinuationToken
	}
	var responseErr *azcore.ResponseError
	if err != nil && errors.As(err, &responseErr) && responseErr.RawResponse != nil {
		ru, parseErr := strconv.ParseFloat(responseErr.RawResponse.Header.Get("x-ms-request-charge"), 64)
		if parseErr == nil && ru >= 0 && !math.IsInf(ru, 0) {
			page.RU = ru
		}
	}
	return page, err
}
