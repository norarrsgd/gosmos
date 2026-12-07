package repository

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Azure/azure-sdk-for-go/sdk/data/azcosmos"
)

// Patch builds at most ten operations using JSON property paths of T.
// It is a mutable request builder and must not be shared between goroutines.
type Patch[T Entity] struct {
	operations   azcosmos.PatchOperations
	count        int
	hasCondition bool
	err          error
}

func (p *Patch[T]) append(path string, apply func(string)) *Patch[T] {
	if p.err != nil {
		return p
	}
	if p.count == 10 {
		p.err = validation("patch supports at most 10 operations")
		return p
	}
	normalized, err := patchPath(reflect.TypeFor[T](), path)
	if err != nil {
		p.err = err
		return p
	}
	apply(normalized)
	p.count++
	return p
}
func (p *Patch[T]) Set(path string, value any) *Patch[T] {
	return p.append(path, func(path string) { p.operations.AppendSet(path, patchValue(value)) })
}
func (p *Patch[T]) Add(path string, value any) *Patch[T] {
	return p.append(path, func(path string) { p.operations.AppendAdd(path, patchValue(value)) })
}
func (p *Patch[T]) Replace(path string, value any) *Patch[T] {
	return p.append(path, func(path string) { p.operations.AppendReplace(path, patchValue(value)) })
}
func (p *Patch[T]) Remove(path string) *Patch[T] {
	return p.append(path, func(path string) { p.operations.AppendRemove(path) })
}
func (p *Patch[T]) Increment(path string, value int64) *Patch[T] {
	return p.append(path, func(path string) { p.operations.AppendIncrement(path, value) })
}

// Condition attaches a typed conditional predicate to the patch request.
func (p *Patch[T]) Condition(build func(*PatchCondition[T])) *Patch[T] {
	if p.err != nil {
		return p
	}
	if p.hasCondition {
		p.err = validation("patch condition already set")
		return p
	}
	if build == nil {
		p.err = validation("patch condition callback is required")
		return p
	}
	c := &PatchCondition[T]{}
	build(c)
	sqlCondition, err := c.build()
	if err != nil {
		p.err = err
		return p
	}
	// azcosmos v1.5.0 interpolates condition with raw %s in MarshalJSON,
	// so pre-escape as a JSON string body to preserve valid wire JSON.
	encoded, err := json.Marshal(sqlCondition)
	if err != nil {
		p.err = validation("invalid patch condition: %v", err)
		return p
	}
	p.operations.SetCondition(string(encoded[1 : len(encoded)-1]))
	p.hasCondition = true
	return p
}

// PatchCondition builds a conditional patch predicate over JSON properties of T.
// It is a mutable request builder and must not be shared between goroutines.
type PatchCondition[T Entity] struct {
	expr      strings.Builder
	hasTerm   bool
	pendingOp string
	err       error
}

func (c *PatchCondition[T]) And() *PatchCondition[T] { return c.connector("AND") }
func (c *PatchCondition[T]) Or() *PatchCondition[T]  { return c.connector("OR") }

func (c *PatchCondition[T]) Eq(path string, value any) *PatchCondition[T] {
	return c.compare(path, "=", value)
}
func (c *PatchCondition[T]) NotEq(path string, value any) *PatchCondition[T] {
	return c.compare(path, "!=", value)
}
func (c *PatchCondition[T]) Gt(path string, value any) *PatchCondition[T] {
	return c.compare(path, ">", value)
}
func (c *PatchCondition[T]) Gte(path string, value any) *PatchCondition[T] {
	return c.compare(path, ">=", value)
}
func (c *PatchCondition[T]) Lt(path string, value any) *PatchCondition[T] {
	return c.compare(path, "<", value)
}
func (c *PatchCondition[T]) Lte(path string, value any) *PatchCondition[T] {
	return c.compare(path, "<=", value)
}

func (c *PatchCondition[T]) connector(op string) *PatchCondition[T] {
	if c.err != nil {
		return c
	}
	if !c.hasTerm {
		c.err = validation("patch condition cannot start with %s", op)
		return c
	}
	if c.pendingOp != "" {
		c.err = validation("patch condition cannot have consecutive connectors")
		return c
	}
	c.pendingOp = op
	return c
}

func (c *PatchCondition[T]) compare(path, op string, value any) *PatchCondition[T] {
	if c.err != nil {
		return c
	}
	if c.hasTerm && c.pendingOp == "" {
		c.err = validation("patch condition requires And or Or between predicates")
		return c
	}
	formattedPath, err := patchConditionPath(reflect.TypeFor[T](), path)
	if err != nil {
		c.err = err
		return c
	}
	formattedValue, err := patchConditionScalar(value)
	if err != nil {
		c.err = err
		return c
	}
	if c.pendingOp != "" {
		c.expr.WriteByte(' ')
		c.expr.WriteString(c.pendingOp)
		c.expr.WriteByte(' ')
		c.pendingOp = ""
	}
	c.expr.WriteString(formattedPath)
	c.expr.WriteByte(' ')
	c.expr.WriteString(op)
	c.expr.WriteByte(' ')
	c.expr.WriteString(formattedValue)
	c.hasTerm = true
	return c
}

func (c *PatchCondition[T]) build() (string, error) {
	if c.err != nil {
		return "", c.err
	}
	if !c.hasTerm {
		return "", validation("patch condition requires a predicate")
	}
	if c.pendingOp != "" {
		return "", validation("patch condition cannot end with %s", c.pendingOp)
	}
	return "from c where " + c.expr.String(), nil
}
func (p *Patch[T]) Build() (azcosmos.PatchOperations, error) {
	if p.err != nil {
		return azcosmos.PatchOperations{}, p.err
	}
	if p.count == 0 {
		return azcosmos.PatchOperations{}, validation("patch requires an operation")
	}
	if _, err := json.Marshal(p.operations); err != nil {
		return azcosmos.PatchOperations{}, validation("invalid patch value: %v", err)
	}
	return p.operations, nil
}

func patchValue(value any) any {
	if value == nil {
		return json.RawMessage("null")
	}
	return value
}

type patchPathPart struct {
	name  string
	index bool
}

func patchPath(t reflect.Type, path string) (string, error) {
	parts, err := patchPathParts(t, path)
	if err != nil {
		return "", err
	}
	escaped := make([]string, len(parts))
	for i, part := range parts {
		escaped[i] = strings.ReplaceAll(strings.ReplaceAll(part.name, "~", "~0"), "/", "~1")
	}
	return "/" + strings.Join(escaped, "/"), nil
}

func patchConditionPath(t reflect.Type, path string) (string, error) {
	parts, err := patchPathParts(t, path)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteByte('c')
	for _, part := range parts {
		if part.index {
			if part.name == "-" {
				return "", validation("patch condition cannot use array append marker")
			}
			b.WriteByte('[')
			b.WriteString(part.name)
			b.WriteByte(']')
			continue
		}
		quoted, err := json.Marshal(part.name)
		if err != nil {
			return "", validation("invalid patch condition path component: %v", err)
		}
		b.WriteByte('[')
		b.Write(quoted)
		b.WriteByte(']')
	}
	return b.String(), nil
}

func patchConditionScalar(value any) (string, error) {
	if value == nil {
		return "null", nil
	}
	rv := reflect.ValueOf(value)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "null", nil
		}
		rv = rv.Elem()
	}
	switch v := rv.Interface().(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(v), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return "", validation("patch condition number must be finite")
		}
		return string(v), nil
	case string:
		if !utf8.ValidString(v) {
			return "", validation("patch condition string must be valid UTF-8")
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			return "", validation("invalid patch condition string: %v", err)
		}
		return string(encoded), nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.FormatInt(int64(v), 10), nil
	case int8:
		return strconv.FormatInt(int64(v), 10), nil
	case int16:
		return strconv.FormatInt(int64(v), 10), nil
	case int32:
		return strconv.FormatInt(int64(v), 10), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case uint:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint8:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint16:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint32:
		return strconv.FormatUint(uint64(v), 10), nil
	case uint64:
		return strconv.FormatUint(v, 10), nil
	case float32:
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			return "", validation("patch condition number must be finite")
		}
		return strconv.FormatFloat(float64(v), 'g', -1, 32), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", validation("patch condition number must be finite")
		}
		return strconv.FormatFloat(v, 'g', -1, 64), nil
	default:
		return "", validation("patch condition value must be a JSON scalar")
	}
}

func patchPathParts(t reflect.Type, path string) ([]patchPathPart, error) {
	if path == "" {
		return nil, validation("patch path is empty")
	}
	var rawParts []string
	if strings.HasPrefix(path, "/") {
		rawParts = strings.Split(path[1:], "/")
		for i, s := range rawParts {
			for j := 0; j < len(s); j++ {
				if s[j] == '~' {
					if j+1 >= len(s) || (s[j+1] != '0' && s[j+1] != '1') {
						return nil, validation("invalid JSON pointer escape")
					}
					j++
				}
			}
			rawParts[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
		}
	} else {
		rawParts = strings.Split(path, ".")
	}
	if rawParts[0] == "id" || strings.HasPrefix(rawParts[0], "_") {
		return nil, validation("patch cannot modify identity or system properties")
	}
	parts := make([]patchPathPart, len(rawParts))
	for i, part := range rawParts {
		if part == "" {
			return nil, validation("empty patch path component")
		}
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		switch t.Kind() {
		case reflect.Struct:
			field, ok := jsonField(t, part)
			if !ok {
				return nil, validation("unknown JSON property %q", part)
			}
			parts[i] = patchPathPart{name: part}
			t = field.Type
		case reflect.Map:
			if t.Key().Kind() != reflect.String {
				return nil, validation("patch map keys must be strings")
			}
			parts[i] = patchPathPart{name: part}
			t = t.Elem()
		case reflect.Array, reflect.Slice:
			if part == "-" && i != len(rawParts)-1 {
				return nil, validation("array append marker must be the final path component")
			}
			if part != "-" {
				n, err := strconv.Atoi(part)
				if err != nil || n < 0 || strconv.Itoa(n) != part {
					return nil, validation("invalid array index %q", part)
				}
			}
			parts[i] = patchPathPart{name: part, index: true}
			t = t.Elem()
		default:
			return nil, validation("patch path traverses a scalar")
		}
	}
	return parts, nil
}
func jsonField(t reflect.Type, name string) (reflect.StructField, bool) {
	return findJSONField(t, name, make(map[reflect.Type]bool))
}
func findJSONField(t reflect.Type, name string, visited map[reflect.Type]bool) (reflect.StructField, bool) {
	if visited[t] {
		return reflect.StructField{}, false
	}
	visited[t] = true
	defer delete(visited, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if f.PkgPath != "" {
			continue
		}
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if tag == "-" {
			continue
		}
		if tag == name || (tag == "" && f.Name == name) {
			return f, true
		}
		if f.Anonymous && tag == "" {
			embedded := f.Type
			for embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				if found, ok := findJSONField(embedded, name, visited); ok {
					return found, true
				}
			}
		}
	}
	return reflect.StructField{}, false
}

type patchContainer interface {
	PatchItem(context.Context, azcosmos.PartitionKey, string, azcosmos.PatchOperations, *azcosmos.ItemOptions) (azcosmos.ItemResponse, error)
}

// Patch updates one document with validated paths and optional ETag protection.
func (g *Galaxy[T]) Patch(ctx context.Context, id string, pk []string, build func(*Patch[T]), options ...WriteOption) (Gravity, error) {
	if err := ctx.Err(); err != nil {
		return Gravity{}, g.failure("patch", err)
	}
	if err := validateDocumentID(id); err != nil {
		return Gravity{}, g.failure("patch", err)
	}
	if build == nil {
		return Gravity{}, g.failure("patch", validation("patch callback is required"))
	}
	key, err := g.metadata.explicitKey(pk)
	if err != nil {
		return Gravity{}, g.failure("patch", err)
	}
	p := &Patch[T]{}
	build(p)
	operations, err := p.Build()
	if err != nil {
		return Gravity{}, g.failure("patch", err)
	}
	o, err := writeOptions(options)
	if err != nil {
		return Gravity{}, g.failure("patch", err)
	}
	container, ok := g.container.(patchContainer)
	if !ok {
		return Gravity{}, g.failure("patch", validation("container does not support patch"))
	}
	response, err := container.PatchItem(ctx, key, id, operations, o)
	if g.options.cache != nil {
		g.options.cache.Invalidate(pointCacheKey(id, pk))
	}
	return gravity(response), g.failure("patch", err)
}
