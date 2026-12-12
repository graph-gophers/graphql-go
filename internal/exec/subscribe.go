package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/exec/resolvable"
	"github.com/graph-gophers/graphql-go/internal/exec/selected"
)

type Response struct {
	Data   json.RawMessage
	Errors []*errors.QueryError
}

func (r *Request) Subscribe(ctx context.Context, s *resolvable.Schema, op *ast.OperationDefinition) <-chan *Response {
	var result reflect.Value
	var f *fieldToExec
	var err *errors.QueryError
	func() {
		defer r.handlePanic(ctx)

		sels, applyErr := selected.ApplyOperation(&r.Request, s, op)
		if applyErr != nil {
			err = applyErr
			return
		}
		var fields []*fieldToExec
		collectFieldsToResolve(sels, s, s.SubscriptionResolver, &fields, make(map[string]*fieldToExec))
		f = fields[0]

		var in []reflect.Value
		if f.field.HasContext {
			in = append(in, reflect.ValueOf(ctx))
		}
		if f.field.ArgsPacker != nil {
			in = append(in, f.field.PackedArgs)
		}
		callOut := f.resolver.Method(f.field.MethodIndex).Call(in)
		result = callOut[0]

		if f.field.HasError && !callOut[1].IsNil() {
			switch resolverErr := callOut[1].Interface().(type) {
			case *errors.QueryError:
				switch {
				case resolverErr == nil:
					// The error interface is non-nil but holds a nil *QueryError. There is
					// nothing to read from it, so handle it like any other error.
					err = fieldError(resolverErr, f.field.Alias)
				case len(resolverErr.Path) > 0:
					// The resolver located the error itself, keep its path.
					err = resolverErr
				default:
					// Add the path to a copy: the resolver's error may be shared and
					// must not be modified.
					e := *resolverErr
					e.Path = []any{f.field.Alias}
					err = &e
				}
			case error:
				err = fieldError(resolverErr, f.field.Alias)
			default:
				panic(fmt.Errorf("can only deal with *QueryError and error types, got %T", resolverErr))
			}
		}
	}()

	// Handles the case where the locally executed func above panicked
	if len(r.Errs) > 0 {
		return sendAndReturnClosed(&Response{Errors: r.Errs})
	}

	if f == nil {
		return sendAndReturnClosed(&Response{Errors: []*errors.QueryError{err}})
	}

	if err != nil {
		if _, nonNullChild := f.field.Type.(*ast.NonNull); nonNullChild {
			return sendAndReturnClosed(&Response{Errors: []*errors.QueryError{err}})
		}
		return sendAndReturnClosed(&Response{Data: fmt.Appendf(nil, `{"%s":null}`, f.field.Alias), Errors: []*errors.QueryError{err}})
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return sendAndReturnClosed(&Response{Errors: []*errors.QueryError{errors.Errorf("%s", ctxErr)}})
	}

	c := make(chan *Response)
	// TODO: handle resolver nil channel better?
	if result.IsZero() {
		close(c)
		return c
	}

	go func() {
		for {
			// Check subscription context
			chosen, resp, ok := reflect.Select([]reflect.SelectCase{
				{
					Dir:  reflect.SelectRecv,
					Chan: reflect.ValueOf(ctx.Done()),
				},
				{
					Dir:  reflect.SelectRecv,
					Chan: result,
				},
			})
			switch chosen {
			// subscription context done
			case 0:
				close(c)
				return
			// upstream received
			case 1:
				// upstream closed
				if !ok {
					close(c)
					return
				}

				subR := &Request{
					Request: selected.Request{
						Doc:           r.Doc,
						Vars:          r.Vars,
						Schema:        r.Schema,
						MaxSelections: r.MaxSelections,
					},
					Limiter:                 r.Limiter,
					Tracer:                  r.Tracer,
					Logger:                  r.Logger,
					DisableMemoryPooling:    r.DisableMemoryPooling,
					MaxPooledBufferCapacity: r.MaxPooledBufferCapacity,
					PanicHandler:            r.PanicHandler,
				}
				var out output
				func() {
					timeout := r.SubscribeResolverTimeout
					if timeout == 0 {
						timeout = time.Second
					}

					subCtx, cancel := context.WithTimeout(ctx, timeout)
					defer cancel()

					// resolve response
					func() {
						defer subR.handlePanic(subCtx)

						buf := subR.acquireBuffer()
						defer subR.releaseBuffer(buf)
						subR.execSelectionSet(subCtx, f.sels, f.field.Type, &pathSegment{value: f.field.Alias, loc: f.field.Loc}, s, resp, buf)

						propagateChildError := false
						if _, nonNullChild := f.field.Type.(*ast.NonNull); nonNullChild && resolvedToNull(buf) {
							propagateChildError = true
						}

						if !propagateChildError {
							fmt.Fprintf(&out, `{"%s":`, f.field.Alias)
							out.writeOutput(buf)
							out.WriteString(`}`)
						}
					}()

					if err := subCtx.Err(); err != nil {
						select {
						case c <- &Response{Errors: []*errors.QueryError{errors.Errorf("%s", err)}}:
						case <-ctx.Done():
						}
						return
					}

					// Send response within timeout
					// TODO: maybe block until sent?
					select {
					case <-subCtx.Done():
					case c <- &Response{Data: out.bytes(), Errors: subR.Errs}:
					}
				}()
			}
		}
	}()

	return c
}

// fieldError builds the error raised when the root subscription field resolver fails.
// Such an error is located at the response path of the field, which for the root field
// is the single-element list containing its response key (the alias, or else the name).
func fieldError(resolverErr error, responseKey string) *errors.QueryError {
	err := errors.Errorf("%s", resolverErr)
	err.ResolverError = resolverErr
	err.Path = []any{responseKey}
	return err
}

func sendAndReturnClosed(resp *Response) chan *Response {
	c := make(chan *Response, 1)
	c <- resp
	close(c)
	return c
}
