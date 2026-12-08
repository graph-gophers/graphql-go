package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/common"
	"github.com/graph-gophers/graphql-go/internal/exec"
	"github.com/graph-gophers/graphql-go/internal/exec/packer"
	"github.com/graph-gophers/graphql-go/internal/exec/resolvable"
	"github.com/graph-gophers/graphql-go/internal/exec/selected"
	"github.com/graph-gophers/graphql-go/internal/query"
	"github.com/graph-gophers/graphql-go/internal/schema"
	"github.com/graph-gophers/graphql-go/internal/validation"
	"github.com/graph-gophers/graphql-go/introspection"
	"github.com/graph-gophers/graphql-go/log"
	"github.com/graph-gophers/graphql-go/trace/noop"
	"github.com/graph-gophers/graphql-go/trace/tracer"
)

const defaultMaxPooledBufferCapacity = 16 << 10 // 16KB

// ParseSchema parses a GraphQL schema and attaches the given root resolver. It returns an error if
// the Go type signature of the resolvers does not match the schema. If nil is passed as the
// resolver, then the schema can not be executed, but it may be inspected (e.g. with [Schema.ToJSON] or [Schema.AST]).
func ParseSchema(schemaString string, resolver any, opts ...SchemaOpt) (*Schema, error) {
	s := &Schema{
		schema:                  schema.New(),
		maxParallelism:          10,
		tracer:                  noop.Tracer{},
		logger:                  &log.DefaultLogger{},
		panicHandler:            &errors.DefaultPanicHandler{},
		maxPooledBufferCapacity: defaultMaxPooledBufferCapacity,
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.optErr != nil {
		return nil, s.optErr
	}
	if !s.disableMemoryPooling && s.maxPooledBufferCapacity <= 0 {
		s.maxPooledBufferCapacity = defaultMaxPooledBufferCapacity
	}

	if s.validationTracer == nil {
		if t, ok := s.tracer.(tracer.ValidationTracer); ok {
			s.validationTracer = t
		} else {
			s.validationTracer = &validationBridgingTracer{tracer: tracer.LegacyNoopValidationTracer{}} //nolint:staticcheck
		}
	}

	if err := schema.Parse(s.schema, schemaString, s.useStringDescriptions); err != nil {
		return nil, err
	}
	if err := s.validateDirectiveVisitors(); err != nil {
		return nil, err
	}
	if err := s.validateSchema(); err != nil {
		return nil, err
	}
	s.buildDirectiveCaches()

	r, err := resolvable.ApplyResolver(s.schema, resolver, s.useFieldResolvers)
	if err != nil {
		return nil, err
	}
	s.res = r

	return s, nil
}

// MustParseSchema calls ParseSchema and panics on error.
func MustParseSchema(schemaString string, resolver any, opts ...SchemaOpt) *Schema {
	s, err := ParseSchema(schemaString, resolver, opts...)
	if err != nil {
		panic(err)
	}
	return s
}

// Clone creates a new Schema instance with the same AST but a different resolver.
// The new schema inherits configuration settings from the parent schema, which can be
// overridden using SchemaOpt functions. The original schema is not modified.
// It returns an error if the resolver type signature does not match the schema.
//
// Example: Create multiple schemas with the same GraphQL definition but different resolvers:
//
//	baseSchema := graphql.MustParseSchema(schemaDefinition, nil)
//	schema1, _ := baseSchema.Clone(resolver1)
//	schema2, _ := baseSchema.Clone(resolver2)
//
// Example: Create a clone with different configuration:
//
//	privateSchema := graphql.MustParseSchema(schema, resolver, graphql.MaxDepth(10))
//	publicSchema, _ := privateSchema.Clone(resolver, graphql.MaxDepth(3))
func (s *Schema) Clone(resolver any, opts ...SchemaOpt) (*Schema, error) {
	// Create new schema with shared AST and copied configuration
	clone := &Schema{
		schema:                   s.schema,
		maxParallelism:           s.maxParallelism,
		tracer:                   s.tracer,
		validationTracer:         s.validationTracer,
		logger:                   s.logger,
		panicHandler:             s.panicHandler,
		allowIntrospection:       s.allowIntrospection,
		maxQueryLength:           s.maxQueryLength,
		maxSelections:            s.maxSelections,
		maxPooledBufferCapacity:  s.maxPooledBufferCapacity,
		maxDepth:                 s.maxDepth,
		useStringDescriptions:    s.useStringDescriptions,
		subscribeResolverTimeout: s.subscribeResolverTimeout,
		useFieldResolvers:        s.useFieldResolvers,
		disableFieldSelections:   s.disableFieldSelections,
		disableMemoryPooling:     s.disableMemoryPooling,
		overlapPairLimit:         s.overlapPairLimit,
		validateDeprecated:       s.validateDeprecated,
		preExecHook:              s.preExecHook,
		directiveVisitors:        append([]DirectiveVisitor(nil), s.directiveVisitors...),
	}
	s.directiveArgsMu.RLock()
	if len(s.directiveArgsPackers) > 0 {
		clone.directiveArgsPackers = make(map[directiveArgsCacheKey]*packer.StructPacker, len(s.directiveArgsPackers))
		for k, v := range s.directiveArgsPackers {
			clone.directiveArgsPackers[k] = v
		}
	}
	s.directiveArgsMu.RUnlock()

	for _, opt := range opts {
		opt(clone)
	}
	if clone.optErr != nil {
		return nil, clone.optErr
	}
	if err := clone.validateDirectiveVisitors(); err != nil {
		return nil, err
	}

	res, err := resolvable.ApplyResolver(clone.schema, resolver, clone.useFieldResolvers)
	if err != nil {
		return nil, err
	}
	clone.res = res
	clone.buildDirectiveCaches()

	return clone, nil
}

// MustClone calls [Schema.Clone] and panics on error.
//
// Example: Clone a schema in initialization code:
//
//	publicSchema := baseSchema.MustClone(&resolver{}, graphql.MaxDepth(3))
func (s *Schema) MustClone(resolver any, opts ...SchemaOpt) *Schema {
	clone, err := s.Clone(resolver, opts...)
	if err != nil {
		panic(err)
	}
	return clone
}

// ApplyResolver attaches a resolver to a schema that was created without one.
// This enables deferred resolver binding for nil-resolver schemas. It can only be called once per schema.
// If the schema already has a resolver applied (either from [ParseSchema] or [ApplyResolver]), it returns an error.
//
// Example: Attach a resolver to an introspection-only schema:
//
//	schema, _ := graphql.ParseSchema(schemaString, nil)
//	// Schema can be introspected but not executed
//	_ = schema.ApplyResolver(resolver)
//	// Now schema can be executed
//
// Example: Share a parsed schema definition across multiple resolvers (deferred binding):
//
//	baseSchema, _ := graphql.ParseSchema(schemaString, nil)
//	// Create independent executable schemas from the same base
//	_ = baseSchema.Clone(resolver1)
//	_ = baseSchema.Clone(resolver2)
func (s *Schema) ApplyResolver(resolver any) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	// Check if resolver was already applied (either from ParseSchema or previous ApplyResolver call)
	if s.res.QueryResolver.IsValid() {
		return fmt.Errorf("resolver already applied to schema")
	}

	res, err := resolvable.ApplyResolver(s.schema, resolver, s.useFieldResolvers)
	if err != nil {
		return err
	}

	s.res = res
	return nil
}

// Schema represents a GraphQL schema with an optional resolver.
type Schema struct {
	schema *ast.Schema
	res    *resolvable.Schema
	mu     sync.Mutex

	allowIntrospection       func(ctx context.Context) bool
	maxQueryLength           int
	maxDepth                 int
	maxSelections            int
	maxParallelism           int
	tracer                   tracer.Tracer
	validationTracer         tracer.ValidationTracer
	logger                   log.Logger
	panicHandler             errors.PanicHandler
	useStringDescriptions    bool
	subscribeResolverTimeout time.Duration
	useFieldResolvers        bool
	disableFieldSelections   bool
	disableMemoryPooling     bool
	maxPooledBufferCapacity  int
	overlapPairLimit         int
	validateDeprecated       bool

	directiveVisitors       []DirectiveVisitor
	directiveVisitorsByName map[string]DirectiveVisitor
	preExecHook             PreExecHookFunc
	directiveArgsMu         sync.RWMutex
	directiveArgsPackers    map[directiveArgsCacheKey]*packer.StructPacker
	optErr                  error
}

// AST returns the abstract syntax tree of the GraphQL schema definition.
// It in turn can be used by other tools such as validators or generators.
func (s *Schema) AST() *ast.Schema {
	return s.schema
}

// ASTSchema returns the abstract syntax tree of the GraphQL schema definition.
//
// Deprecated: use [Schema.AST] instead.
func (s *Schema) ASTSchema() *ast.Schema {
	return s.schema
}

// SchemaOpt is an option to pass to [ParseSchema] or [MustParseSchema].
type SchemaOpt func(*Schema)

// UseStringDescriptions enables the usage of double quoted and triple quoted
// strings as descriptions as per the [June 2018 spec]. When this is not enabled,
// comments are parsed as descriptions instead.
//
// [June 2018 spec]: https://facebook.github.io/graphql/June2018/
func UseStringDescriptions() SchemaOpt {
	return func(s *Schema) {
		s.useStringDescriptions = true
	}
}

// UseFieldResolvers specifies whether to use struct fields as resolvers.
func UseFieldResolvers() SchemaOpt {
	return func(s *Schema) {
		s.useFieldResolvers = true
	}
}

// DisableFieldSelections disables capturing child field selections for the
// SelectedFieldNames / HasSelectedField helpers. When disabled, those helpers
// will always return an empty result / false (i.e. zero-value) and no per-resolver
// selection context is stored. This is an opt-out for applications that never intend
// to use the feature and want to avoid even its small lazy overhead.
func DisableFieldSelections() SchemaOpt {
	return func(s *Schema) { s.disableFieldSelections = true }
}

// DisableMemoryPooling disables internal memory pooling in the execution path.
// Pooling is enabled by default and this option is intended for diagnostics and
// benchmark comparison against non-pooled execution behavior.
func DisableMemoryPooling() SchemaOpt {
	return func(s *Schema) { s.disableMemoryPooling = true }
}

// MaxPooledBufferCap sets the maximum buffer capacity (in bytes) that can
// be returned to the internal memory pool. Buffers larger than this limit are
// discarded instead of pooled. The default is 16KB.
func MaxPooledBufferCap(n int) SchemaOpt {
	return func(s *Schema) {
		s.maxPooledBufferCapacity = n
	}
}

// ErrTooManySelections is wrapped by the query error returned when an operation expands
// to more selections than allowed by MaxSelections. Use errors.Is to detect it.
var ErrTooManySelections = selected.ErrTooManySelections

// MaxSelections specifies the maximum number of selections an operation may expand to
// after fragment spreads are resolved. This protects against documents with chains of
// fragments that expand exponentially. The default is 100000. Unlike MaxDepth and MaxQueryLength,
// zero and negative values do not disable the check; they select the default. Use a very large
// value such as math.MaxInt for effectively no limit.
func MaxSelections(n int) SchemaOpt {
	if n <= 0 {
		n = 0
	}
	return func(s *Schema) {
		s.maxSelections = n
	}
}

// MaxDepth specifies the maximum field nesting depth in a query. The default is 0 which disables max depth checking.
func MaxDepth(n int) SchemaOpt {
	return func(s *Schema) {
		s.maxDepth = n
	}
}

// MaxParallelism specifies the maximum number of resolvers per request allowed to run in parallel. The default is 10.
func MaxParallelism(n int) SchemaOpt {
	return func(s *Schema) {
		s.maxParallelism = n
	}
}

// MaxQueryLength specifies the maximum allowed query length in bytes. The default is 0 which disables max length checking.
func MaxQueryLength(n int) SchemaOpt {
	return func(s *Schema) {
		s.maxQueryLength = n
	}
}

// OverlapValidationLimit caps the number of overlapping selection pair comparisons during
// validation of an entire document, including fragments and repeated comparisons. The default
// is 100000. Zero and negative values select the default; use a very large value such as
// math.MaxInt for effectively no limit. When the limit is exceeded, validation aborts with
// an OverlapValidationLimitExceeded error to protect against excessive memory and CPU use.
func OverlapValidationLimit(n int) SchemaOpt {
	return func(s *Schema) { s.overlapPairLimit = n }
}

// ValidateDeprecated enables validation errors when a query uses deprecated fields, arguments,
// enum values, or input fields (rule: NoDeprecatedCustomRule). By default, querying deprecated
// schema elements is allowed and produces no errors, matching the behaviour of the graphql-js
// reference implementation where NoDeprecatedCustomRule is an opt-in custom rule.
func ValidateDeprecated() SchemaOpt {
	return func(s *Schema) { s.validateDeprecated = true }
}

// Tracer is used to trace queries and fields. It defaults to [noop.Tracer].
func Tracer(t tracer.Tracer) SchemaOpt {
	return func(s *Schema) {
		s.tracer = t
	}
}

// ValidationTracer is used to trace validation errors. It defaults to [tracer.LegacyNoopValidationTracer].
// Deprecated: context is needed to support tracing correctly. Use a tracer which implements [tracer.ValidationTracer].
func ValidationTracer(tracer tracer.LegacyValidationTracer) SchemaOpt { //nolint:staticcheck
	return func(s *Schema) {
		s.validationTracer = &validationBridgingTracer{tracer: tracer}
	}
}

// Logger is used to log panics during query execution. It defaults to [log.DefaultLogger].
func Logger(logger log.Logger) SchemaOpt {
	return func(s *Schema) {
		s.logger = logger
	}
}

// PanicHandler is used to customize the panic errors during query execution.
// It defaults to [errors.DefaultPanicHandler].
func PanicHandler(panicHandler errors.PanicHandler) SchemaOpt {
	return func(s *Schema) {
		s.panicHandler = panicHandler
	}
}

// RestrictIntrospection accepts a filter func. If this function returns false the introspection is disabled, otherwise it is enabled.
// If this option is not provided the introspection is enabled by default. This option is useful for allowing introspection only to admin users, for example:
//
//	filter := func(ctx context.Context) bool {
//		u, ok := user.FromContext(ctx)
//		return ok && u.IsAdmin()
//	}
//
// Do not use it together with [DisableIntrospection], otherwise the option added last takes precedence.
func RestrictIntrospection(fn func(ctx context.Context) bool) SchemaOpt {
	return func(s *Schema) {
		s.allowIntrospection = fn
	}
}

// DisableIntrospection disables introspection queries. This function is left for backwards compatibility reasons and is just a shorthand for:
//
//	filter := func(context.Context) bool {
//	   return false
//	}
//	graphql.RestrictIntrospection(filter)
//
// Deprecated: use [RestrictIntrospection] filter instead. Do not use it together with [RestrictIntrospection], otherwise the option added last takes precedence.
func DisableIntrospection() SchemaOpt {
	return func(s *Schema) {
		s.allowIntrospection = func(context.Context) bool { return false }
	}
}

// SubscribeResolverTimeout is an option to control the amount of time
// we allow for a single subscribe message resolver to complete it's job
// before it times out and returns an error to the subscriber.
func SubscribeResolverTimeout(timeout time.Duration) SchemaOpt {
	return func(s *Schema) {
		s.subscribeResolverTimeout = timeout
	}
}

// Response represents a typical response of a GraphQL server. It may be encoded to JSON directly or
// it may be further processed to a custom response type, for example to include custom error data.
// Errors are intentionally serialized first based on the advice in the [spec].
//
// [spec]: https://github.com/facebook/graphql/commit/7b40390d48680b15cb93e02d46ac5eb249689876#diff-757cea6edf0288677a9eea4cfc801d87R107
type Response struct {
	Errors     []*errors.QueryError `json:"errors,omitempty"`
	Data       json.RawMessage      `json:"data,omitempty"`
	Extensions map[string]any       `json:"extensions,omitempty"`
}

// Validate validates the given query with the schema.
func (s *Schema) Validate(queryString string) []*errors.QueryError {
	return s.ValidateWithVariables(queryString, nil)
}

// ValidateWithVariables validates the given query with the schema and the input variables.
func (s *Schema) ValidateWithVariables(queryString string, variables map[string]any) []*errors.QueryError {
	if err := s.validateMaxQueryLenght(queryString); err != nil {
		return []*errors.QueryError{err}
	}

	doc, qErr := query.Parse(queryString)
	if qErr != nil {
		return []*errors.QueryError{qErr}
	}

	if len(doc.Operations) == 0 {
		return []*errors.QueryError{errors.Errorf("executable document must contain at least one operation")}
	}

	return validation.Validate(s.schema, doc, variables, s.maxDepth, s.overlapPairLimit, s.validateDeprecated)
}

// Exec executes the given query with the schema's resolver. It panics if the schema was created
// without a resolver. If the context get cancelled, no further resolvers will be called and a
// the context error will be returned as soon as possible (not immediately).
func (s *Schema) Exec(ctx context.Context, queryString string, operationName string, variables map[string]any) *Response {
	if !s.res.QueryResolver.IsValid() {
		panic("schema created without resolver, can not exec")
	}
	return s.exec(ctx, queryString, operationName, variables, s.res)
}

func (s *Schema) exec(ctx context.Context, queryString string, operationName string, variables map[string]any, res *resolvable.Schema) *Response {
	if err := s.validateMaxQueryLenght(queryString); err != nil {
		return &Response{Errors: []*errors.QueryError{err}}
	}
	doc, qErr := query.Parse(queryString)
	if qErr != nil {
		return &Response{Errors: []*errors.QueryError{qErr}}
	}

	validationFinish := s.validationTracer.TraceValidation(ctx)
	errs := validation.ValidateForOperation(s.schema, doc, variables, s.maxDepth, s.overlapPairLimit, s.validateDeprecated, operationName)
	validationFinish(errs)
	if len(errs) != 0 {
		return &Response{Errors: errs}
	}

	op, err := getOperation(doc, operationName)
	if err != nil {
		return &Response{Errors: []*errors.QueryError{errors.Errorf("%s", err)}}
	}

	// If the optional "operationName" POST parameter is not provided then
	// use the query's operation name for improved tracing.
	if operationName == "" {
		operationName = op.Name.Name
	}

	// Subscriptions are not valid in Exec. Use schema.Subscribe() instead.
	if op.Type == query.Subscription {
		return &Response{Errors: []*errors.QueryError{{Message: "graphql-ws protocol header is missing"}}}
	}
	if op.Type == query.Mutation {
		if _, ok := s.schema.RootOperationTypes["mutation"]; !ok {
			return &Response{Errors: []*errors.QueryError{{Message: "no mutations are offered by the schema"}}}
		}
	}

	// Fill in variables with the defaults from the operation
	if variables == nil {
		variables = make(map[string]any, len(op.Vars))
	}
	for _, v := range op.Vars {
		if _, ok := variables[v.Name.Name]; !ok && v.Default != nil {
			variables[v.Name.Name] = v.Default.Deserialize(nil)
		}
	}

	r := &exec.Request{
		Request: selected.Request{
			Doc:                doc,
			Vars:               variables,
			Schema:             s.schema,
			MaxSelections:      s.maxSelections,
			AllowIntrospection: s.allowIntrospection == nil || s.allowIntrospection(ctx), // allow introspection by default, i.e. when allowIntrospection is nil
		},
		Limiter:                 make(chan struct{}, s.maxParallelism),
		Tracer:                  s.tracer,
		Logger:                  s.logger,
		PanicHandler:            s.panicHandler,
		DisableFieldSelections:  s.disableFieldSelections,
		DisableMemoryPooling:    s.disableMemoryPooling,
		MaxPooledBufferCapacity: s.maxPooledBufferCapacity,
		PreExec:                 s.preExec(doc, op, variables),
	}
	varTypes := make(map[string]*introspection.Type)
	for _, v := range op.Vars {
		t, err := common.ResolveType(v.Type, s.schema.Resolve)
		if err != nil {
			return &Response{Errors: []*errors.QueryError{err}}
		}
		varTypes[v.Name.Name] = introspection.WrapType(t)
	}
	traceCtx, finish := s.tracer.TraceQuery(ctx, queryString, operationName, variables, varTypes)
	data, errs := r.Execute(traceCtx, res, op)
	finish(errs)

	return &Response{
		Data:   data,
		Errors: errs,
	}
}

func (s *Schema) validateMaxQueryLenght(queryString string) *errors.QueryError {
	if s.maxQueryLength > 0 && len(queryString) > s.maxQueryLength {
		return errors.Errorf("query length %d exceeds the maximum allowed query length of %d bytes", len(queryString), s.maxQueryLength)
	}
	return nil
}

func (s *Schema) validateSchema() error {
	// https://graphql.github.io/graphql-spec/June2018/#sec-Root-Operation-Types
	// > The query root operation type must be provided and must be an Object type.
	if err := validateRootOp(s.schema, "query", true); err != nil {
		return err
	}
	// > The mutation root operation type is optional; if it is not provided, the service does not support mutations.
	// > If it is provided, it must be an Object type.
	if err := validateRootOp(s.schema, "mutation", false); err != nil {
		return err
	}
	// > Similarly, the subscription root operation type is also optional; if it is not provided, the service does not
	// > support subscriptions. If it is provided, it must be an Object type.
	if err := validateRootOp(s.schema, "subscription", false); err != nil {
		return err
	}

	rootOps := []struct {
		name string
		typ  ast.NamedType
	}{
		{name: "query", typ: s.schema.RootOperationTypes["query"]},
		{name: "mutation", typ: s.schema.RootOperationTypes["mutation"]},
		{name: "subscription", typ: s.schema.RootOperationTypes["subscription"]},
	}
	operationsByType := make(map[string][]string, len(rootOps))
	var duplicateType string
	for _, op := range rootOps {
		if op.typ == nil {
			continue
		}
		typeName := op.typ.TypeName()
		operationsByType[typeName] = append(operationsByType[typeName], op.name)
		if len(operationsByType[typeName]) == 2 {
			duplicateType = typeName
		}
	}
	if duplicateType != "" {
		operations := operationsByType[duplicateType]
		if len(operations) == 3 {
			return fmt.Errorf("query, mutation, and subscription root types must all be different types if provided, all are set to %q", duplicateType)
		}
		return fmt.Errorf("root operation types %s and %s must be different, both are set to %q", operations[0], operations[1], duplicateType)
	}
	return nil
}

type validationBridgingTracer struct {
	tracer tracer.LegacyValidationTracer //nolint:staticcheck
}

func (t *validationBridgingTracer) TraceValidation(context.Context) func([]*errors.QueryError) {
	return t.tracer.TraceValidation()
}

func validateRootOp(s *ast.Schema, name string, mandatory bool) error {
	t, ok := s.RootOperationTypes[name]
	if !ok {
		if mandatory {
			return fmt.Errorf("root operation %q must be defined", name)
		}
		return nil
	}
	if t.Kind() != "OBJECT" {
		return fmt.Errorf("root operation %q must be an OBJECT", name)
	}
	return nil
}

func getOperation(document *ast.ExecutableDefinition, operationName string) (*ast.OperationDefinition, error) {
	if len(document.Operations) == 0 {
		return nil, fmt.Errorf("no operations in query document")
	}

	if operationName == "" {
		if len(document.Operations) > 1 {
			return nil, fmt.Errorf("more than one operation in query document and no operation name given")
		}
		for _, op := range document.Operations {
			return op, nil // return the one and only operation
		}
	}

	op := document.Operations.Get(operationName)
	if op == nil {
		return nil, fmt.Errorf("no operation with name %q", operationName)
	}
	return op, nil
}
