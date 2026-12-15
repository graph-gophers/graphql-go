package graphql

import (
	"context"
	"errors"
	"maps"

	"github.com/graph-gophers/graphql-go/ast"
	qerrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/common"
	"github.com/graph-gophers/graphql-go/internal/exec"
	"github.com/graph-gophers/graphql-go/internal/exec/resolvable"
	"github.com/graph-gophers/graphql-go/internal/exec/selected"
	"github.com/graph-gophers/graphql-go/internal/query"
	"github.com/graph-gophers/graphql-go/internal/validation"
	"github.com/graph-gophers/graphql-go/introspection"
)

// Subscribe returns a response channel for the given subscription with the schema's
// resolver. It returns an error if the schema was created without a resolver.
// If the context gets cancelled, the response channel will be closed and no
// further resolvers will be called. The context error will be returned as soon
// as possible (not immediately).
func (s *Schema) Subscribe(ctx context.Context, queryString string, operationName string, variables map[string]any) (<-chan any, error) {
	if !s.res.SubscriptionResolver.IsValid() {
		return nil, errors.New("schema created without resolver, can not subscribe")
	}
	if _, ok := s.schema.RootOperationTypes["subscription"]; !ok {
		return nil, errors.New("no subscriptions are offered by the schema")
	}
	return s.subscribe(ctx, queryString, operationName, variables, s.res), nil
}

func (s *Schema) subscribe(ctx context.Context, queryString string, operationName string, variables map[string]any, res *resolvable.Schema) <-chan any {
	if err := s.validateMaxQueryLenght(queryString); err != nil {
		return sendAndReturnClosed(&Response{Errors: []*qerrors.QueryError{err}})
	}

	doc, qErr := query.Parse(queryString)
	if qErr != nil {
		return sendAndReturnClosed(&Response{Errors: []*qerrors.QueryError{qErr}})
	}

	validationFinish := s.validationTracer.TraceValidation(ctx)
	errs := validation.ValidateForOperation(s.schema, doc, variables, s.maxDepth, s.overlapPairLimit, s.validateDeprecated, operationName)
	validationFinish(errs)
	if len(errs) != 0 {
		return sendAndReturnClosed(&Response{Errors: errs})
	}

	op, err := getOperation(doc, operationName)
	if err != nil {
		return sendAndReturnClosed(&Response{Errors: []*qerrors.QueryError{qerrors.Errorf("%s", err)}})
	}

	// Fill in variables with the defaults from the operation.
	variables = withVariableDefaults(op, variables)

	r := &exec.Request{
		Request: selected.Request{
			Doc:           doc,
			Vars:          variables,
			Schema:        s.schema,
			MaxSelections: s.maxSelections,
		},
		Limiter:                  make(chan struct{}, s.maxParallelism),
		Tracer:                   s.tracer,
		Logger:                   s.logger,
		PanicHandler:             s.panicHandler,
		SubscribeResolverTimeout: s.subscribeResolverTimeout,
		DisableMemoryPooling:     s.disableMemoryPooling,
		MaxPooledBufferCapacity:  s.maxPooledBufferCapacity,
	}
	varTypes := make(map[string]*introspection.Type)
	for _, v := range op.Vars {
		t, err := common.ResolveType(v.Type, s.schema.Resolve)
		if err != nil {
			return sendAndReturnClosed(&Response{Errors: []*qerrors.QueryError{err}})
		}
		varTypes[v.Name.Name] = introspection.WrapType(t)
	}

	if op.Type == query.Query || op.Type == query.Mutation {
		data, errs := r.Execute(ctx, res, op)
		return sendAndReturnClosed(&Response{Data: data, Errors: errs})
	}

	responses := r.Subscribe(ctx, res, op)
	c := make(chan any)
	go func() {
	Loop:
		for resp := range responses {
			select {
			case c <- &Response{Data: resp.Data, Errors: resp.Errors}:
				continue

			case <-ctx.Done():
				break Loop
			}
		}
		close(c)
	}()

	return c
}

// withVariableDefaults returns variables with the defaults declared in op filled in for
// every variable the caller omitted. A variable which is present in variables is kept as
// is, even when its value is nil (an explicit null).
//
// The caller's map is never modified: it is copied before the first default is added, so
// that the same map can be reused for other operations, including concurrently. The copy
// is shallow, the values are shared with the caller's map.
func withVariableDefaults(op *ast.OperationDefinition, variables map[string]any) map[string]any {
	var filled map[string]any
	for _, v := range op.Vars {
		if v.Default == nil {
			continue
		}
		if _, ok := variables[v.Name.Name]; ok {
			continue
		}
		if filled == nil {
			filled = make(map[string]any, len(variables)+len(op.Vars))
			maps.Copy(filled, variables)
		}
		filled[v.Name.Name] = v.Default.Deserialize(nil)
	}
	if filled == nil {
		return variables
	}
	return filled
}

func sendAndReturnClosed(resp *Response) chan any {
	c := make(chan any, 1)
	c <- resp
	close(c)
	return c
}
