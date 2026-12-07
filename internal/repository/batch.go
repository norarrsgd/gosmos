package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
)

const (
	batchMaxOperations  = 100
	batchMaxBytes       = 2 * 1024 * 1024
	bulkMaxOperations   = 10_000
	bulkMaxBytes        = 64 * 1024 * 1024
	bulkRoutingOverhead = 64 // Estimated bookkeeping per operation, in addition to the key bytes.
)

// BatchItemResult preserves the original operation order and separates service outcomes from local decoding.
type BatchItemResult[T Entity] struct {
	Index  int
	Item   T
	Status int
	ETag   string
	// Committed reports that the service confirmed both the transaction and this operation.
	Committed bool
	// DecodeError reports a local failure to decode a committed operation's returned resource body.
	DecodeError error
	Err         error
}

type BatchResult[T Entity] struct {
	Items   []BatchItemResult[T]
	Gravity Gravity
}

func (r BatchResult[T]) rejected(err error) (BatchResult[T], error) {
	for i := range r.Items {
		r.Items[i].Err = err
	}
	return r, err
}

type batchOperation[T Entity] struct {
	kind, id string
	key      azcosmos.PartitionKey
	pkValues []string
	groupKey partitionComponents
	body     []byte
	patch    azcosmos.PatchOperations
	etag     *azcore.ETag
	item     T
	size     int
}

type batchContainer interface {
	NewTransactionalBatch(azcosmos.PartitionKey) azcosmos.TransactionalBatch
	ExecuteTransactionalBatch(context.Context, azcosmos.TransactionalBatch, *azcosmos.TransactionalBatchOptions) (azcosmos.TransactionalBatchResponse, error)
}

type batchBuilder[T Entity] struct {
	galaxy         *Galaxy[T]
	operations     []batchOperation[T]
	key            *azcosmos.PartitionKey
	pkValues       []string
	operationLimit int
	byteLimit      int
	estimatedBytes int
	err            error
}

func (b *batchBuilder[T]) model(kind string, item T, options []WriteOption) {
	if !b.canPrepare() {
		return
	}
	copy, v, err := entityCopy(item)
	if err != nil {
		b.err = err
		return
	}
	mutable := capability(v)
	if strings.TrimSpace(copy.GetID()) == "" {
		if kind == "replace" {
			b.err = validation("replace requires document ID")
			return
		}
		setter, ok := mutable.(IDSetter)
		if !ok {
			b.err = validation("blank ID requires IDSetter")
			return
		}
		id, err := newUUIDv7()
		if err != nil {
			b.err = err
			return
		}
		setter.SetID(id)
	}
	if stamper, ok := mutable.(Stamper); ok {
		if kind == "create" {
			stamper.StampCreate(time.Now().UTC())
		} else {
			stamper.StampModify(time.Now().UTC())
		}
	}
	if v.Type() == reflect.TypeFor[T]() {
		copy = v.Interface().(T)
	}
	keyValues, err := b.galaxy.metadata.keyValues(v)
	if err != nil {
		b.err = err
		return
	}
	key, err := stringKey(keyValues, b.galaxy.metadata.componentCount)
	if err != nil {
		b.err = err
		return
	}
	operation := batchOperation[T]{kind: kind, key: key, pkValues: append([]string(nil), keyValues...), item: copy}
	if b.key == nil {
		operation.groupKey = partitionIdentity(keyValues)
	}
	body, id, err := marshalEntity(copy)
	if err != nil {
		b.err = err
		return
	}
	operation.body, operation.id = body, id
	b.add(operation, options)
}

func (b *batchBuilder[T]) add(operation batchOperation[T], options []WriteOption) {
	if !b.canPrepare() {
		return
	}
	if err := validateDocumentID(operation.id); err != nil {
		b.err = err
		return
	}
	if strings.ContainsAny(operation.id, "\"\\/\t\r\n?#") {
		b.err = validation("invalid batch document ID")
		return
	}
	for _, character := range operation.id {
		if character < 32 {
			b.err = validation("batch document ID contains a control character")
			return
		}
	}
	if b.key != nil && !reflect.DeepEqual(operation.key, *b.key) {
		b.err = validation("atomic operations must use the same partition key")
		return
	}
	o, err := writeOptions(options)
	if err != nil {
		b.err = err
		return
	}
	if (operation.kind == "create" || operation.kind == "read") && o.IfMatchEtag != nil {
		b.err = validation("ETag is unsupported for batch %s", operation.kind)
		return
	}
	operation.etag = o.IfMatchEtag
	envelope := map[string]any{"operationType": strings.ToUpper(operation.kind[:1]) + operation.kind[1:]}
	if operation.kind != "create" && operation.kind != "upsert" {
		envelope["id"] = operation.id
	}
	if operation.etag != nil {
		envelope["ifMatch"] = operation.etag
	}
	if len(operation.body) > 0 {
		envelope["resourceBody"] = json.RawMessage(operation.body)
	}
	if operation.kind == "patch" {
		envelope["resourceBody"] = operation.patch
	}
	encoded, err := json.Marshal(envelope)
	if err != nil {
		b.err = err
		return
	}
	operation.size = len(encoded) + 1
	if operation.size+1 > batchMaxBytes {
		b.err = validation("batch operation exceeds 2 MiB")
		return
	}
	admissionSize := operation.size
	if b.key == nil {
		admissionSize += bulkRoutingOverhead
		for _, value := range operation.groupKey.values {
			admissionSize += len(value)
		}
	}
	if 1+b.estimatedBytes+admissionSize > b.byteLimit {
		b.err = b.limitError()
		return
	}
	b.estimatedBytes += admissionSize
	b.operations = append(b.operations, operation)
}

func (b *batchBuilder[T]) point(kind, id string, pk []string, patch func(*Patch[T]), options []WriteOption) {
	if !b.canPrepare() {
		return
	}
	var key azcosmos.PartitionKey
	var err error
	if b.key != nil {
		key = *b.key
	} else {
		key, err = b.galaxy.metadata.explicitKey(pk)
		if err != nil {
			b.err = err
			return
		}
	}
	operation := batchOperation[T]{kind: kind, id: id, key: key}
	if b.key == nil {
		operation.pkValues = append([]string(nil), pk...)
		operation.groupKey = partitionIdentity(pk)
	} else {
		operation.pkValues = b.pkValues
	}
	if kind == "patch" {
		if patch == nil {
			b.err = validation("patch callback is required")
			return
		}
		p := &Patch[T]{}
		patch(p)
		operation.patch, err = p.Build()
		if err != nil {
			b.err = err
			return
		}
	}
	b.add(operation, options)
}

func (b *batchBuilder[T]) canPrepare() bool {
	if b.err != nil {
		return false
	}
	if len(b.operations) >= b.operationLimit || 1+b.estimatedBytes >= b.byteLimit {
		b.err = b.limitError()
		return false
	}
	return true
}

func (b *batchBuilder[T]) limitError() error {
	if b.key != nil {
		return validation("atomic batch exceeds 100 operations or 2 MiB")
	}
	return validation("bulk batch exceeds %d operations or %d estimated bytes", b.operationLimit, b.byteLimit)
}

func (b *batchBuilder[T]) initial() (BatchResult[T], error) {
	result := BatchResult[T]{Items: make([]BatchItemResult[T], len(b.operations))}
	for i, operation := range b.operations {
		result.Items[i] = BatchItemResult[T]{Index: i, Item: operation.item}
	}
	if b.err != nil {
		return result.rejected(b.galaxy.failure("batch", b.err))
	}
	if len(b.operations) == 0 {
		return result, b.galaxy.failure("batch", validation("batch is empty"))
	}
	return result, nil
}

func (b *batchBuilder[T]) executeChunk(ctx context.Context, indexes []int, result *BatchResult[T]) (float64, error) {
	fail := func(err error) (float64, error) {
		for _, index := range indexes {
			result.Items[index].Err = err
		}
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	container, ok := b.galaxy.container.(batchContainer)
	if !ok {
		return fail(b.galaxy.failure("batch", validation("container does not support batches")))
	}
	batch := container.NewTransactionalBatch(b.operations[indexes[0]].key)
	for _, index := range indexes {
		operation := b.operations[index]
		options := &azcosmos.TransactionalBatchItemOptions{IfMatchETag: operation.etag}
		switch operation.kind {
		case "create":
			batch.CreateItem(operation.body, options)
		case "replace":
			batch.ReplaceItem(operation.id, operation.body, options)
		case "upsert":
			batch.UpsertItem(operation.body, options)
		case "delete":
			batch.DeleteItem(operation.id, options)
		case "read":
			batch.ReadItem(operation.id, options)
		case "patch":
			batch.PatchItem(operation.id, operation.patch, options)
		}
	}
	response, err := container.ExecuteTransactionalBatch(ctx, batch, &azcosmos.TransactionalBatchOptions{})
	if b.galaxy.options.cache != nil {
		keys := make([]string, 0, len(indexes))
		for _, index := range indexes {
			operation := b.operations[index]
			if operation.kind != "read" {
				keys = append(keys, pointCacheKey(operation.id, operation.pkValues))
			}
		}
		if len(keys) > 0 {
			b.galaxy.options.cache.Invalidate(keys...)
		}
	}
	if err != nil {
		_, wrapped := fail(b.galaxy.failure("batch", err))
		return float64(response.RequestCharge), wrapped
	}
	if len(response.OperationResults) != len(indexes) {
		return fail(b.galaxy.failure("batch", fmt.Errorf("batch returned %d results for %d operations", len(response.OperationResults), len(indexes))))
	}
	var all []error
	for i, index := range indexes {
		item := &result.Items[index]
		sdk := response.OperationResults[i]
		item.Status = int(sdk.StatusCode)
		item.ETag = string(sdk.ETag)
		if sdk.StatusCode < 200 || sdk.StatusCode >= 300 {
			item.Err = b.galaxy.failure("batch", &azcore.ResponseError{StatusCode: int(sdk.StatusCode)})
		} else if !response.Success {
			item.Err = b.galaxy.failure("batch", fmt.Errorf("transaction was rolled back"))
		} else {
			item.Committed = true
			if len(sdk.ResourceBody) > 0 {
				var decoded T
				if err := json.Unmarshal(sdk.ResourceBody, &decoded); err != nil {
					item.DecodeError = err
				} else {
					item.Item = decoded
				}
			}
		}
		if item.Err != nil {
			all = append(all, item.Err)
		}
	}
	return float64(response.RequestCharge), errors.Join(all...)
}
