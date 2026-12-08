package graphql

import (
	"context"
	"fmt"
	"reflect"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/exec"
	"github.com/graph-gophers/graphql-go/internal/exec/packer"
	"github.com/graph-gophers/graphql-go/internal/exec/selected"
)

// DirectiveVisitor inspects a directive that was applied to a field definition
// in the schema. Visitors run once per selected field and per directive, after
// the operation has been validated and before any resolver is called.
//
// A visitor can reject the operation by returning an error: the error is
// reported for the field's response path and no resolver is executed.
//
// Implementations must be safe for concurrent use, since a single schema
// serves requests concurrently.
type DirectiveVisitor interface {
	// Name returns the name of the directive handled by this visitor. The
	// directive must be defined in the schema, and names must be unique per
	// schema.
	Name() string

	// Visit is called for every selected field that carries the directive.
	// Use [DirectiveContext.DecodeArgs] to decode the directive arguments and
	// [DirectiveContext.FieldArg] to read the arguments of the field itself.
	Visit(ctx context.Context, d DirectiveContext) error
}

// DirectiveVisitors registers the given directive visitors with the schema.
// Registering two visitors for the same directive is an error.
//
// Directives are only inspected, they do not change how a field is resolved.
func DirectiveVisitors(visitors ...DirectiveVisitor) SchemaOpt {
	return func(s *Schema) {
		for _, v := range visitors {
			if isNilInterface(v) {
				s.optErr = fmt.Errorf("directive visitor is nil")
				return
			}
			if v.Name() == "" {
				s.optErr = fmt.Errorf("directive visitor must have a non-empty name")
				return
			}
			s.directiveVisitors = append(s.directiveVisitors, v)
		}
	}
}

// PreExecHookFunc is called after validation and after all directive visitors
// have run, but before the first resolver is invoked. Returning an error aborts
// the operation; a [*errors.QueryError] is passed through as is.
type PreExecHookFunc func(ctx context.Context, doc *ast.ExecutableDefinition, op *ast.OperationDefinition, variables map[string]any) error

// PreExecHook registers a callback that runs once per operation, after
// validation and directive checks but before resolver execution. Returning an
// error aborts the operation. It is useful for operation-wide work such as cost
// budgets that need to be checked against the whole selection set.
func PreExecHook(hook PreExecHookFunc) SchemaOpt {
	return func(s *Schema) {
		s.preExecHook = hook
	}
}

// DirectiveContext gives a [DirectiveVisitor] access to the directive being
// visited and to the field it was applied to.
type DirectiveContext struct {
	owner       *Schema
	schema      *ast.Schema
	directive   *ast.Directive
	args        map[string]any
	fieldArgs   map[string]any
	decodedArgs map[reflect.Type]reflect.Value
}

// Name returns the name of the directive being visited.
func (c DirectiveContext) Name() string {
	if c.directive == nil {
		return ""
	}
	return c.directive.Name.Name
}

// DecodeArgs decodes the directive arguments into dst, which must be a non-nil
// pointer to a struct. Decoded values are cached for the duration of a single
// visit.
func (c DirectiveContext) DecodeArgs(dst any) error {
	if c.schema == nil || c.directive == nil {
		return fmt.Errorf("directive context is missing schema metadata")
	}
	def := c.schema.Directives[c.directive.Name.Name]
	if def == nil {
		return fmt.Errorf("directive %q is not defined in the schema", c.directive.Name.Name)
	}
	typ, rv, err := structPtr(dst)
	if err != nil {
		return err
	}

	var sp *packer.StructPacker
	if c.owner != nil {
		sp, err = c.owner.directiveArgsPacker(def, typ)
	} else {
		b := packer.NewBuilder()
		sp, err = b.MakeStructPacker(def.Arguments, typ)
		if err != nil {
			return err
		}
		err = b.Finish()
	}
	if err != nil {
		return err
	}

	if c.decodedArgs != nil {
		if packed, ok := c.decodedArgs[typ]; ok {
			rv.Elem().Set(packed.Elem())
			return nil
		}
	}

	packed, err := sp.Pack(c.args)
	if err != nil {
		return err
	}
	if c.decodedArgs != nil {
		c.decodedArgs[typ] = packed
	}
	rv.Elem().Set(packed.Elem())
	return nil
}

// FieldArg decodes the argument with the given name of the field the directive
// was applied to into dst, which must be a non-nil pointer. Arguments that the
// query omitted fall back to their default value, if the schema defines one.
func (c DirectiveContext) FieldArg(name string, dst any) error {
	typ, rv, err := structPtr(dst)
	if err != nil {
		return err
	}

	value, ok := c.fieldArgs[name]
	if !ok {
		return fmt.Errorf("field argument %q not found", name)
	}

	packed, err := (&packer.ValuePacker{ValueType: typ.Elem()}).Pack(value)
	if err != nil {
		return err
	}
	rv.Elem().Set(packed)
	return nil
}

func structPtr(dst any) (reflect.Type, reflect.Value, error) {
	if dst == nil {
		return nil, reflect.Value{}, fmt.Errorf("destination must be a non-nil pointer")
	}
	typ := reflect.TypeOf(dst)
	if typ.Kind() != reflect.Pointer {
		return nil, reflect.Value{}, fmt.Errorf("destination must be a pointer, got %s", typ)
	}
	rv := reflect.ValueOf(dst)
	if rv.IsNil() {
		return nil, reflect.Value{}, fmt.Errorf("destination must be a non-nil pointer")
	}
	return typ, rv, nil
}

func isNilInterface(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

// validateDirectiveVisitors checks the registered visitors against the parsed
// schema and is called once a schema string has been parsed.
func (s *Schema) validateDirectiveVisitors() error {
	seen := make(map[string]struct{}, len(s.directiveVisitors))
	for _, v := range s.directiveVisitors {
		name := v.Name()
		if s.schema.Directives[name] == nil {
			return fmt.Errorf("directive %q is not defined in the schema", name)
		}
		if _, ok := seen[name]; ok {
			return fmt.Errorf("directive visitor %q is already registered", name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// buildDirectiveCaches prepares the per-schema lookup tables used during
// execution. It must be called before the schema is used.
func (s *Schema) buildDirectiveCaches() {
	if len(s.directiveVisitors) == 0 {
		return
	}
	s.directiveVisitorsByName = make(map[string]DirectiveVisitor, len(s.directiveVisitors))
	for _, v := range s.directiveVisitors {
		s.directiveVisitorsByName[v.Name()] = v
	}
}

// preExec returns the hook that runs directive visitors and the pre-exec hook
// for a single operation, or nil when neither is configured.
func (s *Schema) preExec(doc *ast.ExecutableDefinition, op *ast.OperationDefinition, vars map[string]any) exec.PreExecFunc {
	if len(s.directiveVisitorsByName) == 0 && s.preExecHook == nil {
		return nil
	}
	return func(ctx context.Context, sels []selected.Selection) []*errors.QueryError {
		if errs := s.runDirectiveVisitors(ctx, vars, sels); len(errs) != 0 {
			return errs
		}
		if s.preExecHook == nil {
			return nil
		}
		if err := s.preExecHook(ctx, doc, op, vars); err != nil {
			if qErr, ok := err.(*errors.QueryError); ok {
				return []*errors.QueryError{qErr}
			}
			return []*errors.QueryError{{Message: err.Error()}}
		}
		return nil
	}
}

func (s *Schema) runDirectiveVisitors(ctx context.Context, vars map[string]any, sels []selected.Selection) []*errors.QueryError {
	if len(s.directiveVisitorsByName) == 0 {
		return nil
	}

	var errs []*errors.QueryError

	path := make([]any, 0, 8)
	var walk func([]selected.Selection)
	walk = func(selections []selected.Selection) {
		for _, sel := range selections {
			switch sel := sel.(type) {
			case *selected.SchemaField:
				path = append(path, sel.Alias)
				for _, d := range sel.Directives {
					visitor, ok := s.directiveVisitorsByName[d.Name.Name]
					if !ok {
						continue
					}
					args, err := directiveArgs(s.schema, d, vars)
					if err != nil {
						errs = append(errs, &errors.QueryError{Message: err.Error(), Path: copyPath(path)})
						continue
					}
					dctx := DirectiveContext{
						owner:       s,
						schema:      s.schema,
						directive:   d,
						args:        args,
						fieldArgs:   fieldArgsWithDefaults(sel),
						decodedArgs: make(map[reflect.Type]reflect.Value, 1),
					}
					if err := visitor.Visit(ctx, dctx); err != nil {
						errs = append(errs, directiveError(err, copyPath(path)))
					}
				}
				walk(sel.Sels)
				path = path[:len(path)-1]
			case *selected.TypeAssertion:
				walk(sel.Sels)
			}
		}
	}

	walk(sels)
	return errs
}

func copyPath(path []any) []any {
	return append([]any(nil), path...)
}

// directiveError converts a visitor error into a query error at the given path.
// A *errors.QueryError returned by the visitor keeps its fields (extensions,
// locations, underlying error) instead of being flattened into a message.
func directiveError(err error, path []any) *errors.QueryError {
	if qErr, ok := err.(*errors.QueryError); ok {
		cp := *qErr
		cp.Path = path
		return &cp
	}
	return &errors.QueryError{Message: err.Error(), Path: path}
}

// fieldArgsWithDefaults returns the arguments of the field for the current
// request, filling in the default values of the arguments the query omitted.
func fieldArgsWithDefaults(sel *selected.SchemaField) map[string]any {
	defs := sel.Field.Arguments
	if len(defs) == 0 {
		return nil
	}
	args := make(map[string]any, len(defs))
	for _, def := range defs {
		if v, ok := sel.Args[def.Name.Name]; ok {
			args[def.Name.Name] = v
			continue
		}
		if def.Default != nil {
			args[def.Name.Name] = def.Default.Deserialize(nil)
		}
	}
	return args
}

// directiveArgs resolves the arguments of a directive application, applying the
// defaults declared by the directive definition.
func directiveArgs(schema *ast.Schema, d *ast.Directive, vars map[string]any) (map[string]any, error) {
	if d == nil {
		return nil, fmt.Errorf("directive is nil")
	}
	def := schema.Directives[d.Name.Name]
	if def == nil {
		return nil, fmt.Errorf("directive %q is not defined in the schema", d.Name.Name)
	}
	args := make(map[string]any, len(def.Arguments))
	for _, arg := range def.Arguments {
		if v, ok := d.Arguments.Get(arg.Name.Name); ok && !isNilValue(v) {
			args[arg.Name.Name] = v.Deserialize(vars)
			continue
		}
		if arg.Default != nil {
			args[arg.Name.Name] = arg.Default.Deserialize(nil)
			continue
		}
		args[arg.Name.Name] = nil
	}
	return args, nil
}

func isNilValue(v ast.Value) bool {
	if v == nil {
		return true
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return rv.IsNil()
	default:
		return false
	}
}

// directiveArgsPacker returns a cached struct packer for the arguments of the
// given directive definition. The cache is shared by all requests using this
// schema.
func (s *Schema) directiveArgsPacker(def *ast.DirectiveDefinition, typ reflect.Type) (*packer.StructPacker, error) {
	if def == nil {
		return nil, fmt.Errorf("directive definition is nil")
	}
	key := directiveArgsCacheKey{def: def, typ: typ}

	s.directiveArgsMu.RLock()
	sp := s.directiveArgsPackers[key]
	s.directiveArgsMu.RUnlock()
	if sp != nil {
		return sp, nil
	}

	b := packer.NewBuilder()
	sp, err := b.MakeStructPacker(def.Arguments, typ)
	if err != nil {
		return nil, err
	}
	if err := b.Finish(); err != nil {
		return nil, err
	}

	s.directiveArgsMu.Lock()
	defer s.directiveArgsMu.Unlock()
	if s.directiveArgsPackers == nil {
		s.directiveArgsPackers = make(map[directiveArgsCacheKey]*packer.StructPacker)
	}
	if cached := s.directiveArgsPackers[key]; cached != nil {
		return cached, nil
	}
	s.directiveArgsPackers[key] = sp
	return sp, nil
}

type directiveArgsCacheKey struct {
	def *ast.DirectiveDefinition
	typ reflect.Type
}
