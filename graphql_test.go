package graphql_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/example/social"
	"github.com/graph-gophers/graphql-go/example/starwars"
	"github.com/graph-gophers/graphql-go/gqltesting"
	"github.com/graph-gophers/graphql-go/introspection"
	"github.com/graph-gophers/graphql-go/trace/tracer"
)

type helloWorldResolver1 struct{}

func (r *helloWorldResolver1) Hello() string {
	return "Hello world!"
}

type helloWorldResolver2 struct{}

func (r *helloWorldResolver2) Hello(ctx context.Context) (string, error) {
	return "Hello world!", nil
}

type helloSnakeResolver1 struct{}

func (r *helloSnakeResolver1) HelloHTML() string {
	return "Hello snake!"
}

func (r *helloSnakeResolver1) SayHello(args struct{ FullName string }) string {
	return "Hello " + args.FullName + "!"
}

type helloSnakeResolver2 struct{}

func (r *helloSnakeResolver2) HelloHTML(ctx context.Context) (string, error) {
	return "Hello snake!", nil
}

func (r *helloSnakeResolver2) SayHello(ctx context.Context, args struct{ FullName string }) (string, error) {
	return "Hello " + args.FullName + "!", nil
}

type structFieldResolver struct {
	Hello string
}

type theNumberResolver struct {
	number int32
}

func (r *theNumberResolver) TheNumber() int32 {
	return r.number
}

func (r *theNumberResolver) ChangeTheNumber(args struct{ NewNumber int32 }) *theNumberResolver {
	r.number = args.NewNumber
	return r
}

type timeResolver struct{}

func (r *timeResolver) AddHour(args struct{ Time graphql.Time }) graphql.Time {
	return graphql.Time{Time: args.Time.Add(time.Hour)}
}

type echoResolver struct{}

func (r *echoResolver) Echo(args struct{ Value *string }) *string {
	return args.Value
}

type numericLiteralScalar struct{}

func (*numericLiteralScalar) ImplementsGraphQLType(name string) bool {
	return name == "NumericLiteralScalar"
}
func (*numericLiteralScalar) UnmarshalGraphQL(any) error { return nil }

type numericLiteralResolver struct{}

func (*numericLiteralResolver) Plain(args struct{ N int32 }) string { return "ok" }
func (*numericLiteralResolver) Custom(args struct{ N numericLiteralScalar }) string {
	return "ok"
}
func (*numericLiteralResolver) Tick(args struct{ N int32 }) <-chan int32 { return nil }

func TestInvalidNumericLiteralsReturnErrors(t *testing.T) {
	schema := graphql.MustParseSchema(`
		scalar NumericLiteralScalar
		type Query {
			plain(n: Int!): String!
			custom(n: NumericLiteralScalar!): String!
		}
		type Subscription { tick(n: Int!): Int! }
	`, &numericLiteralResolver{})

	for _, literal := range []string{"0x10", "0b11", "0o17", "1_0", "99999999999999999999", "1e999", "-true"} {
		for _, query := range []string{
			`{ custom(n: ` + literal + `) }`,
			`query($n: NumericLiteralScalar = ` + literal + `) { custom(n: $n) }`,
			`{ a: plain(n: ` + literal + `) ... on Query { a: plain(n: ` + literal + `) } }`,
			`{ a: custom(n: ` + literal + `) ... on Query { a: custom(n: ` + literal + `) } }`,
		} {
			t.Run(query, func(t *testing.T) {
				if errs := schema.Validate(query); len(errs) == 0 {
					t.Fatal("expected validation error")
				}
				if resp := schema.Exec(context.Background(), query, "", nil); len(resp.Errors) == 0 {
					t.Fatal("expected execution error")
				}
			})
		}
	}

	if resp := schema.Exec(context.Background(), `{ plain(n: 1) custom(n: -1.5e2) }`, "", nil); len(resp.Errors) != 0 {
		t.Fatalf("valid literals rejected: %v", resp.Errors)
	}

	responses, err := schema.Subscribe(context.Background(), `subscription {
		a: tick(n: 0x10) ... on Subscription { a: tick(n: 0x10) }
	}`, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, ok := (<-responses).(*graphql.Response); !ok || len(resp.Errors) == 0 {
		t.Fatalf("expected subscription error, got %#v", resp)
	}

	if _, err := graphql.ParseSchema(`scalar NumericLiteralScalar
		type Query { custom(n: NumericLiteralScalar = 0x10): String! }`, &numericLiteralResolver{}); err == nil {
		t.Fatal("expected invalid schema default to be rejected")
	}
}

var starwarsSchema = graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})

type ResolverError interface {
	error
	Extensions() map[string]any
}

type resolverNotFoundError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e resolverNotFoundError) Error() string {
	return fmt.Sprintf("Error [%s]: %s", e.Code, e.Message)
}

func (e resolverNotFoundError) Extensions() map[string]any {
	return map[string]any{
		"code":    e.Code,
		"message": e.Message,
	}
}

var (
	droidNotFoundError = resolverNotFoundError{
		Code:    "NotFound",
		Message: "This is not the droid you are looking for",
	}
	errQuote = errors.New("bleep bloop")

	r2d2          = &droidResolver{name: "R2-D2"}
	c3po          = &droidResolver{name: "C-3PO"}
	notFoundDroid = &droidResolver{err: droidNotFoundError}
)

type findDroidsResolver struct{}

func (r *findDroidsResolver) FindDroids(ctx context.Context) []*droidResolver {
	return []*droidResolver{r2d2, notFoundDroid, c3po}
}

func (r *findDroidsResolver) FindNilDroids(ctx context.Context) *[]*droidResolver {
	return &[]*droidResolver{r2d2, nil, c3po}
}

type findDroidOrHumanResolver struct{}

func (r *findDroidOrHumanResolver) FindHuman(ctx context.Context) (*string, error) {
	human := "human"
	return &human, nil
}

func (r *findDroidOrHumanResolver) FindDroid(ctx context.Context) (*droidResolver, error) {
	return nil, notFoundDroid.err
}

type droidResolver struct {
	name string
	err  error
}

func (d *droidResolver) Name() (string, error) {
	if d.err != nil {
		return "", d.err
	}
	return d.name, nil
}

func (d *droidResolver) Quotes() ([]string, error) {
	switch d.name {
	case r2d2.name:
		return nil, errQuote
	case c3po.name:
		return []string{"We're doomed!", "R2-D2, where are you?"}, nil
	}
	return nil, nil
}

type discussPlanResolver struct{}

func (r *discussPlanResolver) DismissVader(ctx context.Context) (string, error) {
	return "", errors.New("I find your lack of faith disturbing")
}

func TestHelloWorld(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hello: String!
				}
			`, &helloWorldResolver1{}),
			Query: `
				{
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello world!"
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hello: String!
				}
			`, &helloWorldResolver2{}),
			Query: `
				{
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello world!"
				}
			`,
		},
	})
}

func TestHelloWorldStructFieldResolver(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hello: String!
				}
			`,
				&structFieldResolver{Hello: "Hello world!"},
				graphql.UseFieldResolvers()),
			Query: `
				{
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello world!"
				}
			`,
		},
	})
}

func TestHelloSnake(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hello_html: String!
				}
			`, &helloSnakeResolver1{}),
			Query: `
				{
					hello_html
				}
			`,
			ExpectedResult: `
				{
					"hello_html": "Hello snake!"
				}
			`,
		},

		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hello_html: String!
				}
			`, &helloSnakeResolver2{}),
			Query: `
				{
					hello_html
				}
			`,
			ExpectedResult: `
				{
					"hello_html": "Hello snake!"
				}
			`,
		},
	})
}

func TestHelloSnakeArguments(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					say_hello(full_name: String!): String!
				}
			`, &helloSnakeResolver1{}),
			Query: `
				{
					say_hello(full_name: "Rob Pike")
				}
			`,
			ExpectedResult: `
				{
					"say_hello": "Hello Rob Pike!"
				}
			`,
		},

		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					say_hello(full_name: String!): String!
				}
			`, &helloSnakeResolver2{}),
			Query: `
				{
					say_hello(full_name: "Rob Pike")
				}
			`,
			ExpectedResult: `
				{
					"say_hello": "Hello Rob Pike!"
				}
			`,
		},
	})
}

func TestRootOperations_invalidSchema(t *testing.T) {
	type args struct {
		Schema string
	}
	type want struct {
		Error string
	}
	testTable := map[string]struct {
		Args args
		Want want
	}{
		"Empty schema": {
			Want: want{Error: `root operation "query" must be defined`},
		},
		"Query declared by schema, but type not present": {
			Args: args{
				Schema: `
					schema {
						query: Query
					}
				`,
			},
			Want: want{Error: `graphql: type "Query" not found`},
		},
		"Query as incorrect type": {
			Args: args{
				Schema: `
					schema {
						query: String
					}
				`,
			},
			Want: want{Error: `root operation "query" must be an OBJECT`},
		},
		"Query with custom name, schema omitted": {
			Args: args{
				Schema: `
					type QueryType {
						hello: String!
					}
				`,
			},
			Want: want{Error: `root operation "query" must be defined`},
		},
		"Mutation as incorrect type": {
			Args: args{
				Schema: `
					schema {
						query: Query
						mutation: String
					}
					type Query {
						thing: String
					}
				`,
			},
			Want: want{Error: `root operation "mutation" must be an OBJECT`},
		},
		"Mutation declared by schema, but type not present": {
			Args: args{
				Schema: `
					schema {
						query: Query
						mutation: Mutation
					}
					type Query {
						hello: String!
					}
				`,
			},
			Want: want{Error: `graphql: type "Mutation" not found`},
		},
	}

	for name, tt := range testTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := graphql.ParseSchema(tt.Args.Schema, nil)
			if err == nil || err.Error() != tt.Want.Error {
				t.Logf("got:  %v", err)
				t.Logf("want: %s", tt.Want.Error)
				t.Fail()
			}
		})
	}
}

func TestDuplicateEnumValues(t *testing.T) {
	for _, tt := range []struct {
		name      string
		sdl       string
		wantError string
	}{
		{
			name:      "duplicate in enum definition",
			sdl:       `enum SomeEnum { FOO BAR FOO }`,
			wantError: `enum value "FOO" already declared in "SomeEnum"`,
		},
		{
			name:      "duplicate in enum extension",
			sdl:       `enum SomeEnum { FOO } extend enum SomeEnum { BAR BAR }`,
			wantError: `enum value "BAR" already declared in "SomeEnum"`,
		},
		{
			name:      "extension repeats original value",
			sdl:       `enum SomeEnum { FOO } extend enum SomeEnum { FOO }`,
			wantError: `enum value "FOO" already declared in "SomeEnum"`,
		},
		{
			name:      "extensions repeat a value",
			sdl:       `enum SomeEnum { FOO } extend enum SomeEnum { BAR } extend enum SomeEnum { BAR }`,
			wantError: `enum value "BAR" already declared in "SomeEnum"`,
		},
		{
			name: "same value in different enums",
			sdl:  `enum SomeEnum { FOO } enum OtherEnum { FOO } extend enum OtherEnum { BAR } extend enum SomeEnum { BAR }`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := graphql.ParseSchema(`type Query { e: SomeEnum } `+tt.sdl, nil)
			if tt.wantError == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("got error %v, want error containing %q", err, tt.wantError)
			}
		})
	}
}

func TestRootOperations_validSchema(t *testing.T) {
	type resolver struct {
		helloSaidResolver
		helloWorldResolver1
		theNumberResolver
	}
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			// Query only, default name with `schema` omitted
			Schema: graphql.MustParseSchema(`
				type Query {
					hello: String!
				}
			`, &resolver{}),
			Query:          `{ hello }`,
			ExpectedResult: `{"hello": "Hello world!"}`,
		},
		{
			// Query only, default name with `schema` present
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}
				type Query {
					hello: String!
				}
			`, &resolver{}),
			Query:          `{ hello }`,
			ExpectedResult: `{"hello": "Hello world!"}`,
		},
		{
			// Query only, custom name
			Schema: graphql.MustParseSchema(`
				schema {
					query: QueryType
				}
				type QueryType {
					hello: String!
				}
			`, &resolver{}),
			Query:          `{ hello }`,
			ExpectedResult: `{"hello": "Hello world!"}`,
		},
		{
			// Query+Mutation, default names with `schema` omitted
			Schema: graphql.MustParseSchema(`
				type Query {
					hello: String!
				}
				type Mutation {
					changeTheNumber(newNumber: Int!): ChangedNumber!
				}
				type ChangedNumber {
					theNumber: Int!
				}
			`, &resolver{}),
			Query: `
				mutation {
					changeTheNumber(newNumber: 1) {
						theNumber
					}
				}
			`,
			ExpectedResult: `{"changeTheNumber": {"theNumber": 1}}`,
		},
		{
			// Query+Mutation, custom names
			Schema: graphql.MustParseSchema(`
				schema {
					query: QueryType
					mutation: MutationType
				}
				type QueryType {
					hello: String!
				}
				type MutationType {
					changeTheNumber(newNumber: Int!): ChangedNumber!
				}
				type ChangedNumber {
					theNumber: Int!
				}
			`, &resolver{}),
			Query: `
				mutation {
					changeTheNumber(newNumber: 1) {
						theNumber
					}
				}
			`,
			ExpectedResult: `{"changeTheNumber": {"theNumber": 1}}`,
		},
		{
			// Mutation with custom name, schema omitted
			Schema: graphql.MustParseSchema(`
				type Query {
					hello: String!
				}
				type MutationType {
					changeTheNumber(newNumber: Int!): ChangedNumber!
				}
				type ChangedNumber {
					theNumber: Int!
				}
			`, &resolver{}),
			Query: `
				mutation {
					changeTheNumber(newNumber: 1) {
						theNumber
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{{Message: "no mutations are offered by the schema"}},
		},
		{
			// Explicit schema without mutation field
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}
				type Query {
					hello: String!
				}
				type Mutation {
					changeTheNumber(newNumber: Int!): ChangedNumber!
				}
				type ChangedNumber {
					theNumber: Int!
				}
			`, &resolver{}),
			Query: `
				mutation {
					changeTheNumber(newNumber: 1) {
						theNumber
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{{Message: "no mutations are offered by the schema"}},
		},
	})
}

func TestBasic(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					hero {
						id
						name
						friends {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"id": "2001",
						"name": "R2-D2",
						"friends": [
							{
								"name": "Luke Skywalker"
							},
							{
								"name": "Han Solo"
							},
							{
								"name": "Leia Organa"
							}
						]
					}
				}
			`,
		},
	})
}

type testEmbeddedStructResolver struct{}

func (*testEmbeddedStructResolver) Course() courseResolver {
	return courseResolver{
		CourseMeta: CourseMeta{
			Name:       "Biology",
			Timestamps: Timestamps{CreatedAt: "yesterday", UpdatedAt: "today"},
		},
		Instructor: Instructor{Name: "Socrates"},
	}
}

type courseResolver struct {
	CourseMeta
	Instructor Instructor
}

type CourseMeta struct {
	Name string
	Timestamps
}

type Instructor struct {
	Name string
}

type Timestamps struct {
	CreatedAt string
	UpdatedAt string
}

func TestEmbeddedStruct(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					course: Course!
				}

				type Course {
					name: String!
					createdAt: String!
					updatedAt: String!
					instructor: Instructor!
				}

				type Instructor {
					name: String!
				}
			`, &testEmbeddedStructResolver{}, graphql.UseFieldResolvers()),
			Query: `
				{
					course{
						name
						createdAt
						updatedAt
						instructor {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"course": {
						"name": "Biology",
						"createdAt": "yesterday",
						"updatedAt": "today",
						"instructor": {
							"name":"Socrates"
						}
					}
				}
			`,
		},
	})
}

type testNilInterfaceResolver struct{}

func (r *testNilInterfaceResolver) A() interface{ Z() int32 } {
	return nil
}

func (r *testNilInterfaceResolver) B() (interface{ Z() int32 }, error) {
	return nil, errors.New("x")
}

func (r *testNilInterfaceResolver) C() (interface{ Z() int32 }, error) {
	return nil, nil
}

func TestNilInterface(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					a: T
					b: T
					c: T
				}

				type T {
					z: Int!
				}
			`, &testNilInterfaceResolver{}),
			Query: `
				{
					a { z }
					b { z }
					c { z }
				}
			`,
			ExpectedResult: `
				{
					"a": null,
					"b": null,
					"c": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       "x",
					Path:          []any{"b"},
					ResolverError: errors.New("x"),
				},
			},
		},
	})
}

func TestErrorPropagationInLists(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findDroids: [Droid!]!
				}
				type Droid {
					name: String!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findDroids {
						name
					}
				}
			`,
			ExpectedResult: `
				null
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       droidNotFoundError.Error(),
					Path:          []any{"findDroids", 1, "name"},
					ResolverError: droidNotFoundError,
					Extensions:    map[string]any{"code": droidNotFoundError.Code, "message": droidNotFoundError.Message},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findDroids: [Droid]!
				}
				type Droid {
					name: String!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findDroids {
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"findDroids": [
						{
							"name": "R2-D2"
						},
						null,
						{
							"name": "C-3PO"
						}
					]
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       droidNotFoundError.Error(),
					Path:          []any{"findDroids", 1, "name"},
					ResolverError: droidNotFoundError,
					Extensions:    map[string]any{"code": droidNotFoundError.Code, "message": droidNotFoundError.Message},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findNilDroids: [Droid!]
				}
				type Droid {
					name: String!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findNilDroids {
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"findNilDroids": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `graphql: got nil for non-null "Droid"`,
					Path:    []any{"findNilDroids", 1},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findNilDroids: [Droid]
				}
				type Droid {
					name: String!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findNilDroids {
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"findNilDroids": [
						{
							"name": "R2-D2"
						},
						null,
						{
							"name": "C-3PO"
						}
					]
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findDroids: [Droid]!
				}
				type Droid {
					quotes: [String!]!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findDroids {
						quotes
					}
				}
			`,
			ExpectedResult: `
				{
					"findDroids": [
						null,
						{
							"quotes": []
						},
						{
							"quotes": [
								"We're doomed!",
								"R2-D2, where are you?"
							]
						}
					]
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errQuote.Error(),
					ResolverError: errQuote,
					Path:          []any{"findDroids", 0, "quotes"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					findNilDroids: [Droid!]
				}
				type Droid {
					name: String!
					quotes: [String!]!
				}
			`, &findDroidsResolver{}),
			Query: `
				{
					findNilDroids {
						name
						quotes
					}
				}
			`,
			ExpectedResult: `
				{
					"findNilDroids": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errQuote.Error(),
					ResolverError: errQuote,
					Path:          []any{"findNilDroids", 0, "quotes"},
				},
				{
					Message: `graphql: got nil for non-null "Droid"`,
					Path:    []any{"findNilDroids", 1},
				},
			},
		},
	})
}

func TestErrorWithExtensions(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					FindDroid: Droid!
					FindHuman: String
				}
				type Droid {
					Name: String!
				}
			`, &findDroidOrHumanResolver{}),
			Query: `
				{
					FindDroid {
						Name
					}
					FindHuman
				}
			`,
			ExpectedResult: `
				null
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       droidNotFoundError.Error(),
					Path:          []any{"FindDroid"},
					ResolverError: droidNotFoundError,
					Extensions:    map[string]any{"code": droidNotFoundError.Code, "message": droidNotFoundError.Message},
				},
			},
		},
	})
}

func TestErrorWithNoExtensions(t *testing.T) {
	t.Parallel()

	err := errors.New("I find your lack of faith disturbing")

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					DismissVader: String!
				}
			`, &discussPlanResolver{}),
			Query: `
				{
					DismissVader
				}
			`,
			ExpectedResult: `
				null
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       err.Error(),
					Path:          []any{"DismissVader"},
					ResolverError: err,
					Extensions:    nil,
				},
			},
		},
	})
}

func TestArguments(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					human(id: "1000") {
						name
						height
					}
				}
			`,
			ExpectedResult: `
				{
					"human": {
						"name": "Luke Skywalker",
						"height": 1.72
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					human(id: "1000") {
						name
						height(unit: FOOT)
					}
				}
			`,
			ExpectedResult: `
				{
					"human": {
						"name": "Luke Skywalker",
						"height": 5.6430448
					}
				}
			`,
		},
	})
}

func TestAliases(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					empireHero: hero(episode: EMPIRE) {
						name
					}
					jediHero: hero(episode: JEDI) {
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"empireHero": {
						"name": "Luke Skywalker"
					},
					"jediHero": {
						"name": "R2-D2"
					}
				}
			`,
		},
	})
}

func TestFragments(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					leftComparison: hero(episode: EMPIRE) {
						...comparisonFields
						...height
					}
					rightComparison: hero(episode: JEDI) {
						...comparisonFields
						...height
					}
				}

				fragment comparisonFields on Character {
					name
					appearsIn
					friends {
						name
					}
				}

				fragment height on Human {
					height
				}
			`,
			ExpectedResult: `
				{
					"leftComparison": {
						"name": "Luke Skywalker",
						"appearsIn": [
							"NEWHOPE",
							"EMPIRE",
							"JEDI"
						],
						"friends": [
							{
								"name": "Han Solo"
							},
							{
								"name": "Leia Organa"
							},
							{
								"name": "C-3PO"
							},
							{
								"name": "R2-D2"
							}
						],
						"height": 1.72
					},
					"rightComparison": {
						"name": "R2-D2",
						"appearsIn": [
							"NEWHOPE",
							"EMPIRE",
							"JEDI"
						],
						"friends": [
							{
								"name": "Luke Skywalker"
							},
							{
								"name": "Han Solo"
							},
							{
								"name": "Leia Organa"
							}
						]
					}
				}
			`,
		},
		{
			Schema: starwarsSchema,
			Query: `
				query {
					human(id: "1000") {
						id
						mass
						...characterInfo
					}
				}
				fragment characterInfo on Character {
					name
					...on Droid {
						primaryFunction
					}
					...on Human {
						height
					}
				}
			`,
			ExpectedResult: `
				{
					"human": {
						"id": "1000",
						"mass": 77,
						"name": "Luke Skywalker",
						"height": 1.72
					}
				}
			`,
		},
	})
}

func TestVariables(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				query HeroNameAndFriends($episode: Episode) {
					hero(episode: $episode) {
						name
					}
				}
			`,
			Variables: map[string]any{
				"episode": "JEDI",
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query HeroNameAndFriends($episode: Episode) {
					hero(episode: $episode) {
						name
					}
				}
			`,
			Variables: map[string]any{
				"episode": "EMPIRE",
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "Luke Skywalker"
					}
				}
			`,
		},

		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					echo(value: String): String
				}
			`, &echoResolver{}),
			Query: `
				query Echo($value:String = "default"){
					echo(value:$value)
				}
			`,
			ExpectedResult: `
				{
					"echo": "default"
				}
			`,
		},
	})
}

func TestNonNullVariableWithDefault(t *testing.T) {
	schema := graphql.MustParseSchema(`
		type Query {
			echo(value: String): String
		}
	`, &echoResolver{})
	query := `query Echo($value: String! = "default") { echo(value: $value) }`

	gqltesting.RunTests(t, []*gqltesting.Test{{
		Schema:         schema,
		Query:          query,
		ExpectedResult: `{"echo":"default"}`,
	}, {
		Schema:    schema,
		Query:     query,
		Variables: map[string]any{"value": nil},
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Variable \"value\" has invalid value null.\nExpected type \"String!\", found null.",
			Locations: []gqlerrors.Location{{Line: 1, Column: 12}},
			Rule:      "VariablesOfCorrectType",
		}},
	}, {
		Schema: schema,
		Query:  `query Echo($value: String!) { echo(value: $value) }`,
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Variable \"value\" has invalid value null.\nExpected type \"String!\", found null.",
			Locations: []gqlerrors.Location{{Line: 1, Column: 12}},
			Rule:      "VariablesOfCorrectType",
		}},
	}})
}

type nonNullArgErrorResolver struct{}

func (r *nonNullArgErrorResolver) MyField(args struct{ Foo string }) string {
	return args.Foo
}

func TestNonNullArgCoercedNullErrorMessage(t *testing.T) {
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: graphql.MustParseSchema(`
			schema {
				query: Query
			}
			type Query {
				myField(foo: String!): String!
			}
		`, &nonNullArgErrorResolver{}),
		Query: `
			query ($v: String = "hello") {
				myField(foo: $v)
			}
		`,
		Variables:      map[string]any{"v": nil},
		ExpectedResult: `{}`,
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message: `"foo" of type "String!": got null for non-null`,
		}},
	})
}

func TestSkipDirective(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				query Hero($episode: Episode, $withoutFriends: Boolean!) {
					hero(episode: $episode) {
						name
						friends @skip(if: $withoutFriends) {
							name
						}
					}
				}
			`,
			Variables: map[string]any{
				"episode":        "JEDI",
				"withoutFriends": true,
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query Hero($episode: Episode, $withoutFriends: Boolean!) {
					hero(episode: $episode) {
						name
						friends @skip(if: $withoutFriends) {
							name
						}
					}
				}
			`,
			Variables: map[string]any{
				"episode":        "JEDI",
				"withoutFriends": false,
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"friends": [
							{
								"name": "Luke Skywalker"
							},
							{
								"name": "Han Solo"
							},
							{
								"name": "Leia Organa"
							}
						]
					}
				}
			`,
		},
	})
}

func TestIncludeDirective(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				query Hero($episode: Episode, $withFriends: Boolean!) {
					hero(episode: $episode) {
						name
						...friendsFragment @include(if: $withFriends)
					}
				}

				fragment friendsFragment on Character {
					friends {
						name
					}
				}
			`,
			Variables: map[string]any{
				"episode":     "JEDI",
				"withFriends": false,
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query Hero($episode: Episode, $withFriends: Boolean!) {
					hero(episode: $episode) {
						name
						...friendsFragment @include(if: $withFriends)
					}
				}

				fragment friendsFragment on Character {
					friends {
						name
					}
				}
			`,
			Variables: map[string]any{
				"episode":     "JEDI",
				"withFriends": true,
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"friends": [
							{
								"name": "Luke Skywalker"
							},
							{
								"name": "Han Solo"
							},
							{
								"name": "Leia Organa"
							}
						]
					}
				}
			`,
		},
	})
}

type testDeprecatedDirectiveResolver struct{}

func (r *testDeprecatedDirectiveResolver) A() int32 {
	return 0
}

func (r *testDeprecatedDirectiveResolver) B() int32 {
	return 0
}

func (r *testDeprecatedDirectiveResolver) C() int32 {
	return 0
}

func (r *testDeprecatedDirectiveResolver) Name() string {
	return "test"
}

func TestDeprecatedDirective(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					a: Int!
					b: Int! @deprecated
					c: Int! @deprecated(reason: "We don't like it")
				}
			`, &testDeprecatedDirectiveResolver{}),
			Query: `
				{
					__type(name: "Query") {
						fields {
							name
						}
						allFields: fields(includeDeprecated: true) {
							name
							isDeprecated
							deprecationReason
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__type": {
						"fields": [
							{ "name": "a" }
						],
						"allFields": [
							{ "name": "a", "isDeprecated": false, "deprecationReason": null },
							{ "name": "b", "isDeprecated": true, "deprecationReason": "No longer supported" },
							{ "name": "c", "isDeprecated": true, "deprecationReason": "We don't like it" }
						]
					}
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					name: String!
				}

				enum Test {
					A
					B @deprecated
					C @deprecated(reason: "We don't like it")
				}
			`, &testDeprecatedDirectiveResolver{}),
			Query: `
				{
					__type(name: "Test") {
						enumValues {
							name
						}
						allEnumValues: enumValues(includeDeprecated: true) {
							name
							isDeprecated
							deprecationReason
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__type": {
						"enumValues": [
							{ "name": "A" }
						],
						"allEnumValues": [
							{ "name": "A", "isDeprecated": false, "deprecationReason": null },
							{ "name": "B", "isDeprecated": true, "deprecationReason": "No longer supported" },
							{ "name": "C", "isDeprecated": true, "deprecationReason": "We don't like it" }
						]
					}
				}
			`,
		},
	})
}

func TestSpecifiedByDirective(t *testing.T) {
	type nameResolver struct {
		Name string
	}
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
			schema {
				query: Query
			}
			type Query {
			    name: String!
			}
			scalar UUID @specifiedBy(
				url: "https://tools.ietf.org/html/rfc4122"
			)
			`, &nameResolver{Name: "Pavel"}, graphql.UseFieldResolvers()),
			Query: `
				query {
					__type(name: "UUID") {
						name
						specifiedByURL
					}
				}
			`,
			Variables: map[string]any{},
			ExpectedResult: `
				{
					"__type": {
						"name": "UUID",
						"specifiedByURL": "https://tools.ietf.org/html/rfc4122"
					}
				}
			`,
		},
	})
}

type testBadEnumResolver struct{}

func (r *testBadEnumResolver) Hero() *testBadEnumCharacterResolver {
	return &testBadEnumCharacterResolver{}
}

type testBadEnumCharacterResolver struct{}

func (r *testBadEnumCharacterResolver) Name() string {
	return "Spock"
}

func (r *testBadEnumCharacterResolver) AppearsIn() []string {
	return []string{"STAR_TREK"}
}

func TestUnknownType(t *testing.T) {
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: starwarsSchema,
		Query: `
			query TypeInfo {
				__type(name: "unknown-type") {
					name
				}
			}
		`,
		ExpectedResult: `
			{
				"__type": null
			}
		`,
	})
}

func TestEnums(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		// Valid input enum supplied in query text
		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode {
					hero(episode: EMPIRE) {
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"name": "Luke Skywalker"
					}
				}
			`,
		},
		// Invalid input enum supplied in query text
		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode {
					hero(episode: WRATH_OF_KHAN) {
						name
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:   "Value \"WRATH_OF_KHAN\" does not exist in \"Episode\" enum.",
					Locations: []gqlerrors.Location{{Column: 20, Line: 3}},
					Rule:      "ValuesOfCorrectTypeRule",
				},
			},
		},
		// Valid input enum supplied in variables
		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode($episode: Episode!) {
					hero(episode: $episode) {
						name
					}
				}
			`,
			Variables: map[string]any{"episode": "JEDI"},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2"
					}
				}
			`,
		},
		// Invalid input enum supplied in variables
		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode($episode: Episode!) {
					hero(episode: $episode) {
						name
					}
				}
			`,
			Variables: map[string]any{"episode": "FINAL_FRONTIER"},
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:   "Variable \"episode\" has invalid value FINAL_FRONTIER.\nExpected type \"Episode\", found FINAL_FRONTIER.",
					Locations: []gqlerrors.Location{{Column: 26, Line: 2}},
					Rule:      "VariablesOfCorrectType",
				},
			},
		},
		// Valid enum value in response
		{
			Schema: starwarsSchema,
			Query: `
				query Hero {
					hero {
						name
						appearsIn
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"appearsIn": ["NEWHOPE","EMPIRE","JEDI"]
					}
				}
			`,
		},
		// Invalid enum value in response
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					hero: Character
				}

				enum Episode {
					NEWHOPE
					EMPIRE
					JEDI
				}

				type Character {
					name: String!
					appearsIn: [Episode!]!
				}
			`, &testBadEnumResolver{}),
			Query: `
				query Hero {
					hero {
						name
						appearsIn
					}
				}
			`,
			ExpectedResult: `{
				"hero": null
			}`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: "Invalid value STAR_TREK.\nExpected type Episode, found STAR_TREK.",
					Locations: []gqlerrors.Location{
						{Line: 5, Column: 7},
					},
					Path: []any{"hero", "appearsIn", 0},
				},
			},
		},
	})
}

type testDeprecatedArgsResolver struct{}

func (r *testDeprecatedArgsResolver) A(args struct{ B *string }) int32 {
	return 0
}

func TestDeprecatedArgs(t *testing.T) {
	graphql.MustParseSchema(`
		schema {
			query: Query
		}
		type Query {
			a(b: String @deprecated): Int!
		}
	`, &testDeprecatedArgsResolver{})
}

func TestInlineFragments(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode($episode: Episode!) {
					hero(episode: $episode) {
						name
						... on Droid {
							primaryFunction
						}
						... on Human {
							height
						}
					}
				}
			`,
			Variables: map[string]any{
				"episode": "JEDI",
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"primaryFunction": "Astromech"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query HeroForEpisode($episode: Episode!) {
					hero(episode: $episode) {
						name
						... on Droid {
							primaryFunction
						}
						... on Human {
							height
						}
					}
				}
			`,
			Variables: map[string]any{
				"episode": "EMPIRE",
			},
			ExpectedResult: `
				{
					"hero": {
						"name": "Luke Skywalker",
						"height": 1.72
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query CharacterSearch {
					search(text: "C-3PO") {
						... on Character {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"search": [
						{
							"name": "C-3PO"
						}
					]
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				query CharacterSearch {
					hero {
						... on Character {
							... on Human {
								name
							}
							... on Droid {
								name
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2"
					}
				}
			`,
		},

		{
			Schema: graphql.MustParseSchema(social.Schema, &social.Resolver{}, graphql.UseFieldResolvers()),
			Query: `
				query {
					admin(id: "0x01") {
						... on User {
							email
						}
						... on Person {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"admin": {
						"email": "Albus@hogwarts.com",
						"name": "Albus Dumbledore"
					}
				}
			`,
		},
	})
}

func TestTypeName(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					search(text: "an") {
						__typename
						... on Human {
							name
						}
						... on Droid {
							name
						}
						... on Starship {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"search": [
						{
							"__typename": "Human",
							"name": "Han Solo"
						},
						{
							"__typename": "Human",
							"name": "Leia Organa"
						},
						{
							"__typename": "Starship",
							"name": "TIE Advanced x1"
						}
					]
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					human(id: "1000") {
						__typename
						name
					}
				}
			`,
			ExpectedResult: `
				{
					"human": {
						"__typename": "Human",
						"name": "Luke Skywalker"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					hero {
						__typename
						name
						... on Character {
							...Droid
							name
							__typename
						}
					}
				}

				fragment Droid on Droid {
					name
					__typename
				}
			`,
			RawResponse:    true,
			ExpectedResult: `{"hero":{"__typename":"Droid","name":"R2-D2"}}`,
		},
	})
}

func TestConnections(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					hero {
						name
						friendsConnection {
							totalCount
							pageInfo {
								startCursor
								endCursor
								hasNextPage
							}
							edges {
								cursor
								node {
									name
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"friendsConnection": {
							"totalCount": 3,
							"pageInfo": {
								"startCursor": "Y3Vyc29yMQ==",
								"endCursor": "Y3Vyc29yMw==",
								"hasNextPage": false
							},
							"edges": [
								{
									"cursor": "Y3Vyc29yMQ==",
									"node": {
										"name": "Luke Skywalker"
									}
								},
								{
									"cursor": "Y3Vyc29yMg==",
									"node": {
										"name": "Han Solo"
									}
								},
								{
									"cursor": "Y3Vyc29yMw==",
									"node": {
										"name": "Leia Organa"
									}
								}
							]
						}
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					hero {
						name
						friendsConnection(first: 1, after: "Y3Vyc29yMQ==") {
							totalCount
							pageInfo {
								startCursor
								endCursor
								hasNextPage
							}
							edges {
								cursor
								node {
									name
								}
							}
						}
					},
					moreFriends: hero {
						name
						friendsConnection(first: 1, after: "Y3Vyc29yMg==") {
							totalCount
							pageInfo {
								startCursor
								endCursor
								hasNextPage
							}
							edges {
								cursor
								node {
									name
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"hero": {
						"name": "R2-D2",
						"friendsConnection": {
							"totalCount": 3,
							"pageInfo": {
								"startCursor": "Y3Vyc29yMg==",
								"endCursor": "Y3Vyc29yMg==",
								"hasNextPage": true
							},
							"edges": [
								{
									"cursor": "Y3Vyc29yMg==",
									"node": {
										"name": "Han Solo"
									}
								}
							]
						}
					},
					"moreFriends": {
						"name": "R2-D2",
						"friendsConnection": {
							"totalCount": 3,
							"pageInfo": {
								"startCursor": "Y3Vyc29yMw==",
								"endCursor": "Y3Vyc29yMw==",
								"hasNextPage": false
							},
							"edges": [
							{
								"cursor": "Y3Vyc29yMw==",
								"node": {
									"name": "Leia Organa"
								}
							}
							]
						}
					}
				}
			`,
		},
	})
}

func TestMutation(t *testing.T) {
	starwars.ResetReviews()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					reviews(episode: JEDI) {
						stars
						commentary
					}
				}
			`,
			ExpectedResult: `
				{
					"reviews": []
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				mutation CreateReviewForEpisode($ep: Episode!, $review: ReviewInput!) {
					createReview(episode: $ep, review: $review) {
						stars
						commentary
					}
				}
			`,
			Variables: map[string]any{
				"ep": "JEDI",
				"review": map[string]any{
					"stars":      5,
					"commentary": "This is a great movie!",
				},
			},
			ExpectedResult: `
				{
					"createReview": {
						"stars": 5,
						"commentary": "This is a great movie!"
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				mutation CreateReviewForEpisode($ep: Episode!, $review: ReviewInput!) {
					createReview(episode: $ep, review: $review) {
						stars
						commentary
					}
				}
			`,
			Variables: map[string]any{
				"ep": "EMPIRE",
				"review": map[string]any{
					"stars": float64(4),
				},
			},
			ExpectedResult: `
				{
					"createReview": {
						"stars": 4,
						"commentary": null
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					reviews(episode: JEDI) {
						stars
						commentary
					}
				}
			`,
			ExpectedResult: `
				{
					"reviews": [{
						"stars": 5,
						"commentary": "This is a great movie!"
					}]
				}
			`,
		},
	})
}

func TestIntrospection(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					__schema {
						types {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__schema": {
						"types": [
							{ "name": "Boolean" },
							{ "name": "Character" },
							{ "name": "Droid" },
							{ "name": "Episode" },
							{ "name": "Float" },
							{ "name": "FriendsConnection" },
							{ "name": "FriendsEdge" },
							{ "name": "Human" },
							{ "name": "ID" },
							{ "name": "Int" },
							{ "name": "LengthUnit" },
							{ "name": "Mutation" },
							{ "name": "PageInfo" },
							{ "name": "Query" },
							{ "name": "Review" },
							{ "name": "ReviewInput" },
							{ "name": "SearchResult" },
							{ "name": "Starship" },
							{ "name": "String" },
							{ "name": "__Directive" },
							{ "name": "__DirectiveLocation" },
							{ "name": "__EnumValue" },
							{ "name": "__Field" },
							{ "name": "__InputValue" },
							{ "name": "__Schema" },
							{ "name": "__Type" },
							{ "name": "__TypeKind" }
						]
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					__schema {
						queryType {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__schema": {
						"queryType": {
							"name": "Query"
						}
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					a: __type(name: "Droid") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					},
					b: __type(name: "Character") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					}
					c: __type(name: "SearchResult") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"a": {
						"name": "Droid",
						"kind": "OBJECT",
						"interfaces": [
							{
								"name": "Character"
							}
						],
						"possibleTypes": null
					},
					"b": {
						"name": "Character",
						"kind": "INTERFACE",
						"interfaces": [],
						"possibleTypes": [
							{
								"name": "Human"
							},
							{
								"name": "Droid"
							}
						]
					},
					"c": {
						"name": "SearchResult",
						"kind": "UNION",
						"interfaces": null,
						"possibleTypes": [
							{
								"name": "Human"
							},
							{
								"name": "Droid"
							},
							{
								"name": "Starship"
							}
						]
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					__type(name: "Droid") {
						name
						fields {
							name
							args {
								name
								type {
									name
								}
								defaultValue
							}
							type {
								name
								kind
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__type": {
						"name": "Droid",
						"fields": [
							{
								"name": "id",
								"args": [],
								"type": {
									"name": null,
									"kind": "NON_NULL"
								}
							},
							{
								"name": "name",
								"args": [],
								"type": {
									"name": null,
									"kind": "NON_NULL"
								}
							},
							{
								"name": "friends",
								"args": [],
								"type": {
									"name": null,
									"kind": "LIST"
								}
							},
							{
								"name": "friendsConnection",
								"args": [
									{
										"name": "first",
										"type": {
											"name": "Int"
										},
										"defaultValue": null
									},
									{
										"name": "after",
										"type": {
											"name": "ID"
										},
										"defaultValue": null
									}
								],
								"type": {
									"name": null,
									"kind": "NON_NULL"
								}
							},
							{
								"name": "appearsIn",
								"args": [],
								"type": {
									"name": null,
									"kind": "NON_NULL"
								}
							},
							{
								"name": "primaryFunction",
								"args": [],
								"type": {
									"name": "String",
									"kind": "SCALAR"
								}
							}
						]
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					__type(name: "Episode") {
						enumValues {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__type": {
						"enumValues": [
							{
								"name": "NEWHOPE"
							},
							{
								"name": "EMPIRE"
							},
							{
								"name": "JEDI"
							}
						]
					}
				}
			`,
		},

		{
			Schema: starwarsSchema,
			Query: `
				{
					__schema {
						directives {
							name
							description
							locations
							args {
								name
								description
								type {
									kind
									ofType {
										kind
										name
									}
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
						"__schema": {
							"directives": [
								{
									"name": "deprecated",
									"description": "Marks an element of a GraphQL schema as no longer supported.",
									"locations": [
										"FIELD_DEFINITION",
										"ENUM_VALUE",
										"ARGUMENT_DEFINITION",
										"INPUT_FIELD_DEFINITION"
									],
									"args": [
										{
											"name": "reason",
											"description": "Explains why this element was deprecated, usually also including a suggestion\nfor how to access supported similar data. Formatted in\n[Markdown](https://daringfireball.net/projects/markdown/).",
											"type": {
												"kind": "NON_NULL",
												"ofType": {
													"kind": "SCALAR",
													"name": "String"
												}
											}
										}
									]
								},
								{
									"name": "include",
									"description": "Directs the executor to include this field or fragment only when the ` + "`" + `if` + "`" + ` argument is true.",
									"locations": [
										"FIELD",
										"FRAGMENT_SPREAD",
										"INLINE_FRAGMENT"
									],
									"args": [
										{
											"name": "if",
											"description": "Included when true.",
											"type": {
												"kind": "NON_NULL",
												"ofType": {
													"kind": "SCALAR",
													"name": "Boolean"
												}
											}
										}
									]
								},
								{
									"name": "oneOf",
									"description": "Marks an input object type as requiring exactly one of its fields to be provided.",
									"locations": [
										"INPUT_OBJECT"
									],
									"args": []
								},
								{
									"name": "skip",
									"description": "Directs the executor to skip this field or fragment when the ` + "`" + `if` + "`" + ` argument is true.",
									"locations": [
										"FIELD",
										"FRAGMENT_SPREAD",
										"INLINE_FRAGMENT"
									],
									"args": [
										{
											"name": "if",
											"description": "Skipped when true.",
											"type": {
												"kind": "NON_NULL",
												"ofType": {
													"kind": "SCALAR",
													"name": "Boolean"
												}
											}
										}
									]
								},
								{
									"name": "specifiedBy",
									"description": "Provides a scalar specification URL for specifying the behavior of custom scalar types.",
									"locations": [
										"SCALAR"
									],
									"args": [
										{
											"name": "url",
											"description": "The URL should point to a human-readable specification of the data format, serialization, and coercion rules.",
											"type": {
												"kind": "NON_NULL",
												"ofType": {
													"kind": "SCALAR",
													"name": "String"
												}
											}
										}
									]
								}
							]
						}
					}
			`,
		},
	})
}

var starwarsSchemaNoIntrospection = graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, []graphql.SchemaOpt{graphql.DisableIntrospection()}...)

func TestIntrospectionDisableIntrospection(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					__schema {
						types {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					__schema {
						queryType {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					a: __type(name: "Droid") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					},
					b: __type(name: "Character") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					}
					c: __type(name: "SearchResult") {
						name
						kind
						interfaces {
							name
						}
						possibleTypes {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					__type(name: "Droid") {
						name
						fields {
							name
							args {
								name
								type {
									name
								}
								defaultValue
							}
							type {
								name
								kind
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					__type(name: "Episode") {
						enumValues {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					__schema {
						directives {
							name
							description
							locations
							args {
								name
								description
								type {
									kind
									ofType {
										kind
										name
									}
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
				}
			`,
		},

		{
			Schema: starwarsSchemaNoIntrospection,
			Query: `
				{
					search(text: "an") {
						__typename
						... on Human {
							name
						}
						... on Droid {
							name
						}
						... on Starship {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"search": [
						{
							"__typename": "Human",
							"name": "Han Solo"
						},
						{
							"__typename": "Human",
							"name": "Leia Organa"
						},
						{
							"__typename": "Starship",
							"name": "TIE Advanced x1"
						}
					]
				}
			`,
		},
	})
}

func TestMutationOrder(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
					mutation: Mutation
				}

				type Query {
					theNumber: Int!
				}

				type Mutation {
					changeTheNumber(newNumber: Int!): Query
				}
			`, &theNumberResolver{}),
			Query: `
				mutation {
					first: changeTheNumber(newNumber: 1) {
						theNumber
					}
					second: changeTheNumber(newNumber: 3) {
						theNumber
					}
					third: changeTheNumber(newNumber: 2) {
						theNumber
					}
				}
			`,
			ExpectedResult: `
				{
					"first": {
						"theNumber": 1
					},
					"second": {
						"theNumber": 3
					},
					"third": {
						"theNumber": 2
					}
				}
			`,
		},
	})
}

func TestTime(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					addHour(time: Time = "2001-02-03T04:05:06Z"): Time!
				}

				scalar Time
			`, &timeResolver{}),
			Query: `
				query($t: Time!) {
					a: addHour(time: $t)
					b: addHour
				}
			`,
			Variables: map[string]any{
				"t": time.Date(2000, 2, 3, 4, 5, 6, 0, time.UTC),
			},
			ExpectedResult: `
				{
					"a": "2000-02-03T05:05:06Z",
					"b": "2001-02-03T05:05:06Z"
				}
			`,
		},
	})
}

type resolverWithUnexportedMethod struct{}

//nolint:unused // Method is intentionally left unused to test unexported methods.
func (r *resolverWithUnexportedMethod) changeTheNumber(args struct{ NewNumber int32 }) int32 {
	return args.NewNumber
}

func TestUnexportedMethod(t *testing.T) {
	t.Parallel()

	_, err := graphql.ParseSchema(`
		schema {
			mutation: Mutation
		}

		type Mutation {
			changeTheNumber(newNumber: Int!): Int!
		}
	`, &resolverWithUnexportedMethod{})
	if err == nil {
		t.Error("error expected")
	}
}

type resolverWithUnexportedField struct{}

func (r *resolverWithUnexportedField) ChangeTheNumber(args struct{ newNumber int32 }) int32 {
	return args.newNumber
}

func TestUnexportedField(t *testing.T) {
	t.Parallel()

	_, err := graphql.ParseSchema(`
		schema {
			mutation: Mutation
		}

		type Mutation {
			changeTheNumber(newNumber: Int!): Int!
		}
	`, &resolverWithUnexportedField{})
	if err == nil {
		t.Error("error expected")
	}
}

type StringEnum string

const (
	EnumOption1 StringEnum = "Option1"
	EnumOption2 StringEnum = "Option2"
)

type IntEnum int

const (
	IntEnum0 IntEnum = iota
	IntEnum1
)

func (e IntEnum) String() string {
	switch int(e) {
	case 0:
		return "Int0"
	case 1:
		return "Int1"
	default:
		return "IntN"
	}
}

func (IntEnum) ImplementsGraphQLType(name string) bool {
	return name == "IntEnum"
}

func (e *IntEnum) UnmarshalGraphQL(input any) error {
	if str, ok := input.(string); ok {
		switch str {
		case "Int0":
			*e = IntEnum(0)
		case "Int1":
			*e = IntEnum(1)
		default:
			*e = IntEnum(-1)
		}
		return nil
	}
	return fmt.Errorf("wrong type for IntEnum: %T", input)
}

type inputResolver struct{}

func (r *inputResolver) Int(args struct{ Value int32 }) int32 {
	return args.Value
}

func (r *inputResolver) Float(args struct{ Value float64 }) float64 {
	return args.Value
}

func (r *inputResolver) String(args struct{ Value string }) string {
	return args.Value
}

func (r *inputResolver) Boolean(args struct{ Value bool }) bool {
	return args.Value
}

func (r *inputResolver) Nullable(args struct{ Value *int32 }) *int32 {
	return args.Value
}

func (r *inputResolver) List(args struct{ Value []*struct{ V int32 } }) []int32 {
	l := make([]int32, len(args.Value))
	for i, entry := range args.Value {
		l[i] = entry.V
	}
	return l
}

func (r *inputResolver) NullableList(args struct{ Value *[]*struct{ V int32 } }) *[]*int32 {
	if args.Value == nil {
		return nil
	}
	l := make([]*int32, len(*args.Value))
	for i, entry := range *args.Value {
		if entry != nil {
			l[i] = &entry.V
		}
	}
	return &l
}

func (r *inputResolver) StringEnumValue(args struct{ Value string }) string {
	return args.Value
}

func (r *inputResolver) NullableStringEnumValue(args struct{ Value *string }) *string {
	return args.Value
}

func (r *inputResolver) StringEnum(args struct{ Value StringEnum }) StringEnum {
	return args.Value
}

func (r *inputResolver) NullableStringEnum(args struct{ Value *StringEnum }) *StringEnum {
	return args.Value
}

func (r *inputResolver) IntEnumValue(args struct{ Value string }) string {
	return args.Value
}

func (r *inputResolver) NullableIntEnumValue(args struct{ Value *string }) *string {
	return args.Value
}

func (r *inputResolver) IntEnum(args struct{ Value IntEnum }) IntEnum {
	return args.Value
}

func (r *inputResolver) NullableIntEnum(args struct{ Value *IntEnum }) *IntEnum {
	return args.Value
}

type recursive struct {
	Next *recursive
}

func (r *inputResolver) Recursive(args struct{ Value *recursive }) int32 {
	var n int32
	v := args.Value
	for v != nil {
		v = v.Next
		n++
	}
	return n
}

func (r *inputResolver) ID(args struct{ Value graphql.ID }) graphql.ID {
	return args.Value
}

func TestInput(t *testing.T) {
	t.Parallel()

	coercionSchema := graphql.MustParseSchema(`
		schema {
			query: Query
		}

		type Query {
			int(value: Int!): Int!
			float(value: Float!): Float!
			string(value: String!): String!
			boolean(value: Boolean!): Boolean!
			nullable(value: Int): Int
			list(value: [Input!]!): [Int!]!
			nullableList(value: [Input]): [Int]
			stringEnumValue(value: StringEnum!): StringEnum!
			nullableStringEnumValue(value: StringEnum): StringEnum
			stringEnum(value: StringEnum!): StringEnum!
			nullableStringEnum(value: StringEnum): StringEnum
			intEnumValue(value: IntEnum!): IntEnum!
			nullableIntEnumValue(value: IntEnum): IntEnum
			intEnum(value: IntEnum!): IntEnum!
			nullableIntEnum(value: IntEnum): IntEnum
			recursive(value: RecursiveInput): Int!
			id(value: ID!): ID!
		}

		input Input {
			v: Int!
		}

		input RecursiveInput {
			next: RecursiveInput
		}

		enum StringEnum {
			Option1
			Option2
		}

		enum IntEnum {
			Int0
			Int1
		}
	`, &inputResolver{})
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: coercionSchema,
			Query: `
				{
					int(value: 42)
					float1: float(value: 42)
					float2: float(value: 42.5)
					string(value: "foo")
					boolean(value: true)
					nullable1: nullable(value: 42)
					nullable2: nullable(value: null)
					list1: list(value: [{v: 41}, {v: 42}, {v: 43}])
					list2: list(value: {v: 42})
					nullableList1: nullableList(value: [{v: 41}, null, {v: 43}])
					nullableList2: nullableList(value: null)
					stringEnumValue(value: Option1)
					nullableStringEnumValue1: nullableStringEnum(value: Option1)
					nullableStringEnumValue2: nullableStringEnum(value: null)
					stringEnum(value: Option2)
					nullableStringEnum1: nullableStringEnum(value: Option2)
					nullableStringEnum2: nullableStringEnum(value: null)
					intEnumValue(value: Int1)
					nullableIntEnumValue1: nullableIntEnumValue(value: Int1)
					nullableIntEnumValue2: nullableIntEnumValue(value: null)
					intEnum(value: Int1)
					nullableIntEnum1: nullableIntEnum(value: Int1)
					nullableIntEnum2: nullableIntEnum(value: null)
					recursive(value: {next: {next: {}}})
					intID: id(value: 1234)
					strID: id(value: "1234")
				}
			`,
			ExpectedResult: `
				{
					"int": 42,
					"float1": 42,
					"float2": 42.5,
					"string": "foo",
					"boolean": true,
					"nullable1": 42,
					"nullable2": null,
					"list1": [41, 42, 43],
					"list2": [42],
					"nullableList1": [41, null, 43],
					"nullableList2": null,
					"stringEnumValue": "Option1",
					"nullableStringEnumValue1": "Option1",
					"nullableStringEnumValue2": null,
					"stringEnum": "Option2",
					"nullableStringEnum1": "Option2",
					"nullableStringEnum2": null,
					"intEnumValue": "Int1",
					"nullableIntEnumValue1": "Int1",
					"nullableIntEnumValue2": null,
					"intEnum": "Int1",
					"nullableIntEnum1": "Int1",
					"nullableIntEnum2": null,
					"recursive": 3,
					"intID": "1234",
					"strID": "1234"
				}
			`,
		},
	})
}

type inputArgumentsHello struct{}

type inputArgumentsScalarMismatch1 struct{}

type inputArgumentsScalarMismatch2 struct{}

type inputArgumentsObjectMismatch1 struct{}

type inputArgumentsObjectMismatch2 struct{}

type inputArgumentsObjectMismatch3 struct{}

type fieldNameMismatch struct{}

type helloInput struct {
	Name string
}

type helloOutput struct {
	Name string
}

func (*fieldNameMismatch) Hello() helloOutput {
	return helloOutput{}
}

type helloInputMismatch struct {
	World string
}

func (r *inputArgumentsHello) Hello(args struct{ Input *helloInput }) string {
	return "Hello " + args.Input.Name + "!"
}

func (r *inputArgumentsScalarMismatch1) Hello(name string) string {
	return "Hello " + name + "!"
}

func (r *inputArgumentsScalarMismatch2) Hello(args struct{ World string }) string {
	return "Hello " + args.World + "!"
}

func (r *inputArgumentsObjectMismatch1) Hello(in helloInput) string {
	return "Hello " + in.Name + "!"
}

func (r *inputArgumentsObjectMismatch2) Hello(args struct{ Input *helloInputMismatch }) string {
	return "Hello " + args.Input.World + "!"
}

func (r *inputArgumentsObjectMismatch3) Hello(args struct{ Input *struct{ Thing string } }) string {
	return "Hello " + args.Input.Thing + "!"
}

func TestInputArguments_failSchemaParsing(t *testing.T) {
	type args struct {
		Resolver any
		Schema   string
		Opts     []graphql.SchemaOpt
	}
	type want struct {
		Error string
	}
	testTable := map[string]struct {
		Args args
		Want want
	}{
		"Non-input type used with field arguments": {
			Args: args{
				Resolver: &inputArgumentsHello{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(input: HelloInput): String!
					}
					type HelloInput {
						name: String
					}
				`,
			},
			Want: want{Error: "graphql: input value \"input\": type \"HelloInput\" is not an input type"},
		},
		"Missing Args Wrapper for scalar input": {
			Args: args{
				Resolver: &inputArgumentsScalarMismatch1{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(name: String): String!
					}
					input HelloInput {
						name: String
					}
				`,
			},
			Want: want{Error: "expected struct or pointer to struct, got string (hint: missing `args struct { ... }` wrapper for field arguments?)\n\tused by (*graphql_test.inputArgumentsScalarMismatch1).Hello"},
		},
		"Mismatching field name for scalar input": {
			Args: args{
				Resolver: &inputArgumentsScalarMismatch2{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(name: String): String!
					}
				`,
			},
			Want: want{Error: "struct { World string } does not define field \"name\" (hint: missing `args struct { ... }` wrapper for field arguments, or missing field on input struct)\n\tused by (*graphql_test.inputArgumentsScalarMismatch2).Hello"},
		},
		"Missing Args Wrapper for Input type": {
			Args: args{
				Resolver: &inputArgumentsObjectMismatch1{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(input: HelloInput): String!
					}
					input HelloInput {
						name: String
					}
				`,
			},
			Want: want{Error: "graphql_test.helloInput does not define field \"input\" (hint: missing `args struct { ... }` wrapper for field arguments, or missing field on input struct)\n\tused by (*graphql_test.inputArgumentsObjectMismatch1).Hello"},
		},
		"Input struct missing field": {
			Args: args{
				Resolver: &inputArgumentsObjectMismatch2{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(input: HelloInput): String!
					}
					input HelloInput {
						name: String
					}
				`,
			},
			Want: want{Error: "field \"Input\": *graphql_test.helloInputMismatch does not define field \"name\" (hint: missing `args struct { ... }` wrapper for field arguments, or missing field on input struct)\n\tused by (*graphql_test.inputArgumentsObjectMismatch2).Hello"},
		},
		"Inline Input struct missing field": {
			Args: args{
				Resolver: &inputArgumentsObjectMismatch3{},
				Schema: `
					schema {
						query: Query
					}
					type Query {
						hello(input: HelloInput): String!
					}
					input HelloInput {
						name: String
					}
				`,
			},
			Want: want{Error: "field \"Input\": *struct { Thing string } does not define field \"name\" (hint: missing `args struct { ... }` wrapper for field arguments, or missing field on input struct)\n\tused by (*graphql_test.inputArgumentsObjectMismatch3).Hello"},
		},
		"Struct field name inclusion": {
			Args: args{
				Resolver: &fieldNameMismatch{},
				Opts:     []graphql.SchemaOpt{graphql.UseFieldResolvers()},
				Schema: `
					type Query {
						hello(): HelloOutput!
					}
					type HelloOutput {
						name: Int
					}
				`,
			},
			Want: want{Error: "string is not a pointer\n\tused by (graphql_test.helloOutput).Name\n\tused by (*graphql_test.fieldNameMismatch).Hello"},
		},
	}

	for name, tt := range testTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := graphql.ParseSchema(tt.Args.Schema, tt.Args.Resolver, tt.Args.Opts...)
			if err == nil || err.Error() != tt.Want.Error {
				t.Log("Schema parsing error mismatch")
				t.Logf("got: %s", err)
				t.Logf("exp: %s", tt.Want.Error)
				t.Fail()
			}
		})
	}
}

func TestComposedFragments(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: starwarsSchema,
			Query: `
				{
					composed: hero(episode: EMPIRE) {
						name
						...friendsNames
						...friendsIds
					}
				}

				fragment friendsNames on Character {
					name
					friends {
						name
					}
				}

				fragment friendsIds on Character {
					name
					friends {
						id
					}
				}
			`,
			ExpectedResult: `
				{
					"composed": {
						"name": "Luke Skywalker",
						"friends": [
							{
								"id": "1002",
								"name": "Han Solo"
							},
							{
								"id": "1003",
								"name": "Leia Organa"
							},
							{
								"id": "2000",
								"name": "C-3PO"
							},
							{
								"id": "2001",
								"name": "R2-D2"
							}
						]
					}
				}
			`,
		},
	})
}

var (
	errExample = fmt.Errorf("this is an error")

	nilChildErrorString = `graphql: got nil for non-null "Child"`
)

type childResolver struct{}

func (r *childResolver) TriggerError() (string, error) {
	return "This will never be returned to the client", errExample
}

func (r *childResolver) NoError() string {
	return "no error"
}

func (r *childResolver) Child() *childResolver {
	return &childResolver{}
}

func (r *childResolver) NilChild() *childResolver {
	return nil
}

func TestErrorPropagation(t *testing.T) {
	t.Parallel()

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					triggerError: String!
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					triggerError
				}
			`,
			ExpectedResult: `
				null
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errExample.Error(),
					ResolverError: errExample,
					Path:          []any{"triggerError"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					child: Child
				}

				type Child {
					noError: String!
					triggerError: String!
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					child {
						noError
						triggerError
					}
				}
			`,
			ExpectedResult: `
				{
					"noError": "no error",
					"child": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errExample.Error(),
					ResolverError: errExample,
					Path:          []any{"child", "triggerError"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					child: Child
				}

				type Child {
					noError: String!
					triggerError: String!
					child: Child!
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					child {
						noError
						child {
							noError
							triggerError
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"noError": "no error",
					"child": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errExample.Error(),
					ResolverError: errExample,
					Path:          []any{"child", "child", "triggerError"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					child: Child
				}

				type Child {
					noError: String!
					triggerError: String!
					child: Child
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					child {
						noError
						child {
							noError
							triggerError
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"noError": "no error",
					"child": {
						"noError": "no error",
						"child": null
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message:       errExample.Error(),
					ResolverError: errExample,
					Path:          []any{"child", "child", "triggerError"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					child: Child!
				}

				type Child {
					noError: String!
					nilChild: Child!
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					child {
						nilChild {
							noError
						}
					}
				}
			`,
			ExpectedResult: `
				null
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: nilChildErrorString,
					Path:    []any{"child", "nilChild"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					noError: String!
					child: Child
				}

				type Child {
					noError: String!
					nilChild: Child!
				}
			`, &childResolver{}),
			Query: `
				{
					noError
					child {
						noError
						nilChild {
							noError
						}
					}
				}
			`,
			ExpectedResult: `
			{
				"noError": "no error",
				"child": null
			}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: nilChildErrorString,
					Path:    []any{"child", "nilChild"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					child: Child
				}

				type Child {
					triggerError: String!
					child: Child
					nilChild: Child!
				}
			`, &childResolver{}),
			Query: `
				{
					child {
						child {
							triggerError
							child {
								nilChild {
									triggerError
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
			{
				"child": {
					"child": null
				}
			}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: nilChildErrorString,
					Path:    []any{"child", "child", "child", "nilChild"},
				},
				{
					Message:       errExample.Error(),
					ResolverError: errExample,
					Path:          []any{"child", "child", "triggerError"},
				},
			},
		},
		{
			Schema: graphql.MustParseSchema(`
				schema {
					query: Query
				}

				type Query {
					child: Child
				}

				type Child {
					noError: String!
					child: Child!
					nilChild: Child!
				}
			`, &childResolver{}),
			Query: `
				{
					child {
						child {
							nilChild {
								noError
							}
						}
					}
				}
			`,
			ExpectedResult: `
			{
				"child": null
			}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: nilChildErrorString,
					Path:    []any{"child", "child", "nilChild"},
				},
			},
		},
	})
}

// largeText is above the size from which the executor keeps values out of line,
// and contains every kind of character that encoding/json escapes.
var largeText = strings.Repeat("<a href=\"x\">&amp;</a>\t\\\b\f\r\n\x00\x7f\u2028\u2029 日本 \xff\xe2\x80 ", 4<<10)

type largeJSON json.RawMessage

func (largeJSON) ImplementsGraphQLType(name string) bool { return name == "JSON" }

func (*largeJSON) UnmarshalGraphQL(input any) error { return errors.New("unsupported") }

func (j largeJSON) MarshalJSON() ([]byte, error) { return j, nil }

type largeScalarsResolver struct{ fail bool }

func (r *largeScalarsResolver) Node(ctx context.Context) *largeScalarsResolver { return r }
func (r *largeScalarsResolver) Nodes() *[]*largeScalarsResolver {
	return &[]*largeScalarsResolver{{}, {fail: true}}
}
func (r *largeScalarsResolver) Text(ctx context.Context) string { return largeText }
func (r *largeScalarsResolver) JSON() largeJSON {
	b, err := json.MarshalIndent(map[string]string{"text": largeText}, "", "  ")
	if err != nil {
		panic(err)
	}
	return b
}

func (r *largeScalarsResolver) Failing() (string, error) {
	if r.fail {
		return "", errExample
	}
	return largeText, nil
}

func TestLargeScalars(t *testing.T) {
	t.Parallel()

	const schemaString = `
		scalar JSON
		type Query {
			node: Node!
			nodes: [Node!]
		}
		type Node {
			node: Node!
			text: String!
			json: JSON!
			failing: String!
		}
	`
	schemas := map[string]*graphql.Schema{
		"pooled":   graphql.MustParseSchema(schemaString, &largeScalarsResolver{}),
		"unpooled": graphql.MustParseSchema(schemaString, &largeScalarsResolver{}, graphql.DisableMemoryPooling()),
		// Pools even the buffers that large values were written to.
		"pooled large buffers": graphql.MustParseSchema(schemaString, &largeScalarsResolver{}, graphql.MaxPooledBufferCap(1<<30)),
	}

	text, err := json.Marshal(largeText)
	if err != nil {
		t.Fatal(err)
	}
	jsonValue, err := json.Marshal((&largeScalarsResolver{}).JSON())
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		query   string
		data    string
		errPath []any
	}{
		{
			query: `{ node { node { text json t: text } } }`,
			data:  fmt.Sprintf(`{"node":{"node":{"text":%s,"json":%s,"t":%s}}}`, text, jsonValue, text),
		},
		{
			// The first node resolves to large values before the second one
			// resolves to null and nulls the whole list.
			query:   `{ node { text } nodes { text json failing } }`,
			data:    fmt.Sprintf(`{"node":{"text":%s},"nodes":null}`, text),
			errPath: []any{"nodes", 1, "failing"},
		},
	} {
		for name, schema := range schemas {
			// Execute concurrently, so that pooled buffers get reused while
			// other responses are still being assembled.
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() {
					for range 4 {
						// Compare the raw bytes, as gqltesting normalizes the escaping.
						res := schema.Exec(context.Background(), tt.query, "", nil)
						if string(res.Data) != tt.data {
							t.Errorf("%s: %s: got data that differs from json.Marshal", name, tt.query)
						}
						if tt.errPath == nil && len(res.Errors) != 0 || tt.errPath != nil && (len(res.Errors) != 1 || fmt.Sprint(res.Errors[0].Path) != fmt.Sprint(tt.errPath)) {
							t.Errorf("%s: %s: got errors %v, want path %v", name, tt.query, res.Errors, tt.errPath)
						}
					}
				})
			}
			wg.Wait()
		}
	}
}

type assertionResolver struct{}

func (r *assertionResolver) ToHuman() (*struct{ Name string }, bool) {
	return &struct{ Name string }{Name: "Luke Skywalker"}, true
}

type assertionQueryResolver struct{}

func (*assertionQueryResolver) Character() *assertionResolver {
	return &assertionResolver{}
}

type badAssertionResolver struct{}

func (r *badAssertionResolver) ToHuman(ctx context.Context) (*struct{ Name string }, bool) {
	return &struct{ Name string }{Name: "Luke Skywalker"}, true
}

type badAssertionQueryResolver struct{}

func (*badAssertionQueryResolver) Character() *badAssertionResolver {
	return &badAssertionResolver{}
}

func TestTypeAssertions(t *testing.T) {
	assertionSchema := `
		schema {
			query: Query
		}

		type Query {
			character: Character!
		}

		type Human {
			name: String!
		}

		union Character = Human
	`
	query := `
		query {
			character {
				... on Human {
					name
				}
			}
		}
	`

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(assertionSchema, &assertionQueryResolver{}, graphql.UseFieldResolvers()),
			Query:  query,
			ExpectedResult: `
				{
					"character": {
						"name": "Luke Skywalker"
					}
				}
			`,
		},
	})
}

type unionCycleQueryResolver struct{}

func (*unionCycleQueryResolver) Wrapper() *unionCycleWrapperResolver {
	return &unionCycleWrapperResolver{}
}

type unionCycleWrapperResolver struct{}

func (*unionCycleWrapperResolver) Item() *unionCycleItemResolver {
	return &unionCycleItemResolver{}
}

type unionCycleItemResolver struct{}

func (*unionCycleItemResolver) ToHuman() (*unionCycleHumanResolver, bool) {
	return &unionCycleHumanResolver{}, true
}

type unionCycleHumanResolver struct{}

func (*unionCycleHumanResolver) Name() string {
	return "Luke Skywalker"
}

func (*unionCycleHumanResolver) Friend() *unionCycleFriendResolver {
	return &unionCycleFriendResolver{}
}

type unionCycleFriendResolver struct{}

func (*unionCycleFriendResolver) Item() *unionCycleItemResolver {
	return &unionCycleItemResolver{}
}

func TestUnionTypeAssertionResolverCycles(t *testing.T) {
	schema, err := graphql.ParseSchema(`
		schema {
			query: Query
		}

		type Query {
			wrapper: Wrapper!
		}

		type Wrapper {
			item: Item!
		}

		union Item = Human

		type Human {
			name: String!
			friend: Friend!
		}

		type Friend {
			item: Item!
		}
	`, &unionCycleQueryResolver{})
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema,
			Query: `
				query {
					wrapper {
						item {
							... on Human {
								name
								friend {
									item {
										... on Human {
											name
										}
									}
								}
							}
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"wrapper": {
						"item": {
							"name": "Luke Skywalker",
							"friend": {
								"item": {
									"name": "Luke Skywalker"
								}
							}
						}
					}
				}
			`,
		},
	})
}

type issue749QueryResolver struct{}

func (*issue749QueryResolver) Item() *issue749ItemResolver {
	return &issue749ItemResolver{}
}

type issue749ItemResolver struct{}

func (*issue749ItemResolver) ToFoo() (*issue749FooResolver, bool) {
	return &issue749FooResolver{}, true
}

func (*issue749ItemResolver) Next() *issue749ItemResolver {
	return &issue749ItemResolver{}
}

type issue749FooResolver struct{}

func (*issue749FooResolver) Next() *issue749ItemResolver {
	return &issue749ItemResolver{}
}

// TestIssue749RecursiveInterfaceCyclePanic verifies that ParseSchema does not panic
// with a nil pointer dereference when the schema contains a recursive non-null interface
// type.
func TestIssue749RecursiveInterfaceCyclePanic(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ParseSchema panicked with: %v", r)
		}
	}()

	sdl := `
		type Query { item: Item }
		interface Item { next: Item! }
		type Foo implements Item { next: Item! }
	`
	_, err := graphql.ParseSchema(sdl, &issue749QueryResolver{})
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}
}

func TestPanicTypeAssertionArguments(t *testing.T) {
	panicMessage := `*graphql_test.badAssertionResolver does not resolve "Character": method "ToHuman" shouldn't have any arguments
	used by (*graphql_test.badAssertionQueryResolver).Character`

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected schema parse to panic")
		}

		if r.(error).Error() != panicMessage {
			t.Logf("got:  %s", r)
			t.Logf("want: %s", panicMessage)
			t.Fail()
		}
	}()

	schema := `
		schema {
			query: Query
		}

		type Query {
			character: Character!
		}

		type Human {
			name: String!
		}

		union Character = Human
	`
	graphql.MustParseSchema(schema, &badAssertionQueryResolver{}, graphql.UseFieldResolvers())
}

type ambiguousResolver struct {
	Name string // ambiguous
	University
}

type University struct {
	Name string // ambiguous
}

func TestPanicAmbiguity(t *testing.T) {
	panicMessage := `*graphql_test.ambiguousResolver does not resolve "Query": ambiguous field "name"`

	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected schema parse to panic")
		}

		if r.(error).Error() != panicMessage {
			t.Logf("got:  %s", r)
			t.Logf("want: %s", panicMessage)
			t.Fail()
		}
	}()

	schema := `
		schema {
			query: Query
		}

		type Query {
			name: String!
			university: University!
		}

		type University {
			name: String!
		}
	`
	graphql.MustParseSchema(schema, &ambiguousResolver{}, graphql.UseFieldResolvers())
}

func TestSchema_Exec_without_resolver(t *testing.T) {
	t.Parallel()

	type args struct {
		Query  string
		Schema string
	}
	type want struct {
		Panic any
	}
	testTable := []struct {
		Name string
		Args args
		Want want
	}{
		{
			Name: "schema_without_resolver_errors",
			Args: args{
				Query: `
					query {
						hero {
							id
							name
							friends {
								name
							}
						}
					}
				`,
				Schema: starwars.Schema,
			},
			Want: want{Panic: "schema created without resolver, can not exec"},
		},
	}

	for _, tt := range testTable {
		t.Run(tt.Name, func(t *testing.T) {
			s := graphql.MustParseSchema(tt.Args.Schema, nil)

			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected query to panic")
				}
				if r != tt.Want.Panic {
					t.Logf("got:  %s", r)
					t.Logf("want: %s", tt.Want.Panic)
					t.Fail()
				}
			}()
			_ = s.Exec(context.Background(), tt.Args.Query, "", map[string]any{})
		})
	}
}

type subscriptionsInExecResolver struct{}

func (r *subscriptionsInExecResolver) AppUpdated() <-chan string {
	return make(chan string)
}

func TestSubscriptions_In_Exec(t *testing.T) {
	r := &struct {
		*helloResolver
		*subscriptionsInExecResolver
	}{
		helloResolver:               &helloResolver{},
		subscriptionsInExecResolver: &subscriptionsInExecResolver{},
	}
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: graphql.MustParseSchema(`
			type Query {
				hello: String!
			}
			type Subscription {
				appUpdated : String!
			}
		`, r),
		Query: `
			subscription {
				appUpdated
		  	}
		`,
		ExpectedErrors: []*gqlerrors.QueryError{
			{
				Message: "graphql-ws protocol header is missing",
			},
		},
	})
}

type nilPointerReturnValue struct{}

func (r *nilPointerReturnValue) Value() *string {
	return nil
}

type nilPointerReturnResolver struct{}

func (r *nilPointerReturnResolver) PointerReturn() *nilPointerReturnValue {
	return &nilPointerReturnValue{}
}

func TestPointerReturnForNonNull(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
			type Query {
				pointerReturn: PointerReturnValue
			}

			type PointerReturnValue {
				value: Hello!
			}
			enum Hello {
				WORLD
			}
		`, &nilPointerReturnResolver{}),
			Query: `
				query {
					pointerReturn {
						value
					}
				}
			`,
			ExpectedResult: `
				{
					"pointerReturn": null
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `graphql: got nil for non-null "Hello"`,
					Path:    []any{"pointerReturn", "value"},
				},
			},
		},
	})
}

type nullableInput struct {
	String graphql.NullString
	Int    graphql.NullInt
	Bool   graphql.NullBool
	Time   graphql.NullTime
	Float  graphql.NullFloat
}

type nullableResult struct {
	String string
	Int    string
	Bool   string
	Time   string
	Float  string
}

type nullableResolver struct{}

func (r *nullableResolver) TestNullables(args struct {
	Input *nullableInput
},
) nullableResult {
	var res nullableResult
	if args.Input.String.Set {
		if args.Input.String.Value == nil {
			res.String = "<nil>"
		} else {
			res.String = *args.Input.String.Value
		}
	}

	if args.Input.Int.Set {
		if args.Input.Int.Value == nil {
			res.Int = "<nil>"
		} else {
			res.Int = fmt.Sprintf("%d", *args.Input.Int.Value)
		}
	}

	if args.Input.Float.Set {
		if args.Input.Float.Value == nil {
			res.Float = "<nil>"
		} else {
			res.Float = fmt.Sprintf("%.2f", *args.Input.Float.Value)
		}
	}

	if args.Input.Bool.Set {
		if args.Input.Bool.Value == nil {
			res.Bool = "<nil>"
		} else {
			res.Bool = fmt.Sprintf("%t", *args.Input.Bool.Value)
		}
	}

	if args.Input.Time.Set {
		if args.Input.Time.Value == nil {
			res.Time = "<nil>"
		} else {
			res.Time = args.Input.Time.Value.Format(time.RFC3339)
		}
	}

	return res
}

func TestNullable(t *testing.T) {
	schema := `
	scalar Time

	input MyInput {
		string: String
		int: Int
		float: Float
		bool: Boolean
		time: Time
	}

	type Result {
		string: String!
		int: String!
		float: String!
		bool: String!
		time: String!
	}

	type Query {
		testNullables(input: MyInput): Result!
	}
	`

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(schema, &nullableResolver{}, graphql.UseFieldResolvers()),
			Query: `
				query {
					testNullables(input: {
						string: "test"
						int: 1234
						float: 42.42
						bool: true
						time: "2021-01-02T15:04:05Z"
					}) {
						string
						int
						float
						bool
						time
					}
				}
			`,
			ExpectedResult: `
				{
					"testNullables": {
						"string": "test",
						"int": "1234",
						"float": "42.42",
						"bool": "true",
						"time": "2021-01-02T15:04:05Z"
					}
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(schema, &nullableResolver{}, graphql.UseFieldResolvers()),
			Query: `
				query {
					testNullables(input: {
						string: null
						int: null
						float: null
						bool: null
						time: null
					}) {
						string
						int
						float
						bool
						time
					}
				}
			`,
			ExpectedResult: `
				{
					"testNullables": {
						"string": "<nil>",
						"int": "<nil>",
						"float": "<nil>",
						"bool": "<nil>",
						"time": "<nil>"
					}
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(schema, &nullableResolver{}, graphql.UseFieldResolvers()),
			Query: `
				query {
					testNullables(input: {}) {
						string
						int
						float
						bool
						time
					}
				}
			`,
			ExpectedResult: `
				{
					"testNullables": {
						"string": "",
						"int": "",
						"float": "",
						"bool": "",
						"time": ""
					}
				}
			`,
		},
	})
}

type testTracer struct {
	mu               *sync.Mutex
	fields           []fieldTrace
	queries          []queryTrace
	fieldContextHook func(context.Context, string) context.Context
}

type fieldTrace struct {
	label     string
	typeName  string
	fieldName string
	isTrivial bool
	args      map[string]any
	err       *gqlerrors.QueryError
}

type queryTrace struct {
	document  string
	opName    string
	variables map[string]any
	varTypes  map[string]*introspection.Type
	errors    []*gqlerrors.QueryError
}

func (t *testTracer) TraceField(ctx context.Context, label, typeName, fieldName string, trivial bool, args map[string]any) (context.Context, func(*gqlerrors.QueryError)) {
	if t.fieldContextHook != nil {
		ctx = t.fieldContextHook(ctx, fieldName)
	}

	return ctx, func(qe *gqlerrors.QueryError) {
		t.mu.Lock()
		defer t.mu.Unlock()

		ft := fieldTrace{
			label:     label,
			typeName:  typeName,
			fieldName: fieldName,
			isTrivial: trivial,
			args:      args,
			err:       qe,
		}

		t.fields = append(t.fields, ft)
	}
}

func (t *testTracer) TraceQuery(ctx context.Context, document string, opName string, vars map[string]any, varTypes map[string]*introspection.Type) (context.Context, func([]*gqlerrors.QueryError)) {
	return ctx, func(qe []*gqlerrors.QueryError) {
		t.mu.Lock()
		defer t.mu.Unlock()

		qt := queryTrace{
			document:  document,
			opName:    opName,
			variables: vars,
			varTypes:  varTypes,
			errors:    qe,
		}

		t.queries = append(t.queries, qt)
	}
}

var _ tracer.Tracer = (*testTracer)(nil)

func TestTracer(t *testing.T) {
	t.Parallel()

	tt := &testTracer{mu: &sync.Mutex{}}

	schema, err := graphql.ParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.Tracer(tt))
	if err != nil {
		t.Fatalf("graphql.ParseSchema: %s", err)
	}

	ctx := context.Background()
	doc := `
	query TestTracer($id: ID!) {
		HanSolo: human(id: $id) {
			__typename
			name
		}
	}
	`
	opName := "TestTracer"
	variables := map[string]any{
		"id": "1002",
	}

	_ = schema.Exec(ctx, doc, opName, variables)

	tt.mu.Lock()
	defer tt.mu.Unlock()

	if len(tt.queries) != 1 {
		t.Fatalf("expected one query trace, but got %d: %#v", len(tt.queries), tt.queries)
	}

	qt := tt.queries[0]
	if qt.document != doc {
		t.Errorf("mismatched query trace document:\nwant: %q\ngot : %q", doc, qt.document)
	}
	if qt.opName != opName {
		t.Errorf("mismated query trace operationName:\nwant: %q\ngot : %q", opName, qt.opName)
	}

	expectedFieldTraces := []fieldTrace{
		{fieldName: "human", typeName: "Query"},
		{fieldName: "__typename", typeName: "Human"},
		{fieldName: "name", typeName: "Human"},
	}

	checkFieldTraces(t, expectedFieldTraces, tt.fields)
}

func checkFieldTraces(t *testing.T, want, have []fieldTrace) {
	if len(want) != len(have) {
		t.Errorf("mismatched field traces: expected %d but got %d: %#v", len(want), len(have), have)
	}

	type comparison struct {
		want fieldTrace
		have fieldTrace
	}

	m := map[string]comparison{}

	for _, ft := range want {
		m[ft.fieldName] = comparison{want: ft}
	}

	for _, ft := range have {
		c := m[ft.fieldName]
		c.have = ft
		m[ft.fieldName] = c
	}

	for _, c := range m {
		if err := stringsEqual(c.want.fieldName, c.have.fieldName); err != "" {
			t.Error("mismatched field name:", err)
		}
		if err := stringsEqual(c.want.typeName, c.have.typeName); err != "" {
			t.Error("mismatched field parent type:", err)
		}
	}
}

func stringsEqual(want, have string) string {
	if want != have {
		return fmt.Sprintf("mismatched values:\nwant: %q\nhave: %q", want, have)
	}

	return ""
}

type (
	queryVarResolver struct{}
	filterArgs       struct {
		Required string
		Optional *string
	}
)

type filterSearchResults struct {
	Match *string
}

func (r *queryVarResolver) Search(ctx context.Context, args *struct{ Filter filterArgs }) []filterSearchResults {
	return []filterSearchResults{}
}

func TestQueryVariablesValidation(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{{
		Schema: graphql.MustParseSchema(`
			input SearchFilter {
			  	required: String!
			  	optional: String
			}

			type SearchResults {
				match: String
			}

			type Query {
				search(filter: SearchFilter!): [SearchResults!]!
			}`, &queryVarResolver{}, graphql.UseFieldResolvers()),
		Query: `
        		query {
        			search(filter: {}) {
        				match
        			}
        		}`,
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Field \"SearchFilter.required\" of required type \"String!\" was not provided.",
			Locations: []gqlerrors.Location{{Line: 3, Column: 27}},
			Rule:      "ValuesOfCorrectTypeRule",
		}},
	}, {
		Schema: graphql.MustParseSchema(`
			input SearchFilter {
				required: String!
				optional: String
			}

			type SearchResults {
				match: String
			}

			type Query {
				search(filter: SearchFilter!): [SearchResults!]!
			}`, &queryVarResolver{}, graphql.UseFieldResolvers()),
		Query: `
			query q($filter: SearchFilter!) {
				search(filter: $filter) {
					match
				}
			}`,
		Variables: map[string]any{"filter": map[string]any{}},
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Variable \"filter\" has invalid value null at \"filter.required\".\nExpected type \"String!\", found null.",
			Locations: []gqlerrors.Location{{Line: 2, Column: 12}},
			Rule:      "VariablesOfCorrectType",
		}},
	}, {
		// An entry not defined by the input object type must raise an error. The
		// literal path already rejects this (see validateValueType); values arriving
		// through a variable must be held to the same rule, otherwise the undefined
		// entry is silently discarded and the request succeeds.
		Schema: graphql.MustParseSchema(`
			input SearchFilter {
				required: String!
				optional: String
			}

			type SearchResults {
				match: String
			}

			type Query {
				search(filter: SearchFilter!): [SearchResults!]!
			}`, &queryVarResolver{}, graphql.UseFieldResolvers()),
		Query: `
			query q($filter: SearchFilter!) {
				search(filter: $filter) {
					match
				}
			}`,
		Variables: map[string]any{"filter": map[string]any{"required": "a", "undefined": "b"}},
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Variable \"filter\" has invalid value.\nField \"undefined\" is not defined by type \"SearchFilter\".",
			Locations: []gqlerrors.Location{{Line: 2, Column: 12}},
			Rule:      "VariablesOfCorrectType",
		}},
	}, {
		// A near-miss name should suggest what the caller probably meant, matching
		// the suggestion the literal path already produces.
		Schema: graphql.MustParseSchema(`
			input SearchFilter {
				required: String!
				optional: String
			}

			type SearchResults {
				match: String
			}

			type Query {
				search(filter: SearchFilter!): [SearchResults!]!
			}`, &queryVarResolver{}, graphql.UseFieldResolvers()),
		Query: `
			query q($filter: SearchFilter!) {
				search(filter: $filter) {
					match
				}
			}`,
		Variables: map[string]any{"filter": map[string]any{"required": "a", "optionl": "b"}},
		ExpectedErrors: []*gqlerrors.QueryError{{
			Message:   "Variable \"filter\" has invalid value.\nField \"optionl\" is not defined by type \"SearchFilter\". Did you mean \"optional\"?",
			Locations: []gqlerrors.Location{{Line: 2, Column: 12}},
			Rule:      "VariablesOfCorrectType",
		}},
	}})
}

type nestedQueryVarResolver struct{}

func (*nestedQueryVarResolver) Echo(args NestedQueryVarInput) string {
	return ""
}

type NestedQueryVarInput struct {
	Input struct {
		Items []struct {
			Required string
		}
	}
}

func TestNestedListVariableValidationErrorPath(t *testing.T) {
	schema := graphql.MustParseSchema(`
		input NestedQueryVarItem {
			required: String!
		}

		input NestedQueryVarInput {
			items: [NestedQueryVarItem!]!
		}

		type Query {
			echo(input: NestedQueryVarInput!): String!
		}
	`, &nestedQueryVarResolver{})
	result := schema.Exec(context.Background(),
		`query q($input: NestedQueryVarInput!) { echo(input: $input) }`,
		"",
		map[string]any{
			"input": map[string]any{
				"items": []any{
					map[string]any{"required": "ok"},
					map[string]any{"required": nil},
				},
			},
		},
	)

	if len(result.Errors) != 1 {
		t.Fatalf("expected one validation error, got %v", result.Errors)
	}
	want := "Variable \"input\" has invalid value null at \"input.items[1].required\".\nExpected type \"String!\", found null."
	if result.Errors[0].Message != want {
		t.Errorf("unexpected validation error:\n got: %s\nwant: %s", result.Errors[0].Message, want)
	}
}

type variableValidationLimitResolver struct{}

func (*variableValidationLimitResolver) StringList(struct{ Input *[]string }) string { return "" }
func (*variableValidationLimitResolver) ColorList(struct{ Input *[]string }) string  { return "" }

func TestMaxVariableValidationErrors(t *testing.T) {
	const maxErrors = 20
	sdl := `
		enum Color {
			RED
			GREEN
			BLUE
		}

		type Query {
			stringList(input: [String!]): String!
			colorList(input: [Color!]): String!
		}
	`
	resolver := &variableValidationLimitResolver{}
	schema := graphql.MustParseSchema(sdl, resolver)
	nulls := make([]any, 100)
	invalidColors := make([]any, 100)
	for i := range invalidColors {
		invalidColors[i] = "INVALID"
	}

	tests := []struct {
		name      string
		query     string
		variables map[string]any
		validate  bool
	}{
		{
			name:      "null list elements in Exec",
			query:     `query ($input: [String!]) { stringList(input: $input) }`,
			variables: map[string]any{"input": nulls},
		},
		{
			name:      "invalid enum list elements in ValidateWithVariables",
			query:     `query ($input: [Color!]) { colorList(input: $input) }`,
			variables: map[string]any{"input": invalidColors},
			validate:  true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var errs []*gqlerrors.QueryError
			if tt.validate {
				errs = schema.ValidateWithVariables(tt.query, tt.variables)
			} else {
				errs = schema.Exec(context.Background(), tt.query, "", tt.variables).Errors
			}
			if len(errs) != maxErrors+1 {
				t.Fatalf("expected %d validation errors including the limit error, got %d", maxErrors+1, len(errs))
			}
			if errs[maxErrors].Rule != "MaxVariableValidationErrors" {
				t.Errorf("expected final error rule MaxVariableValidationErrors, got %q", errs[maxErrors].Rule)
			}
			if errs[maxErrors].Message != "Too many validation errors, error limit reached. Validation aborted." {
				t.Errorf("unexpected limit error message: %q", errs[maxErrors].Message)
			}
		})
	}

	for _, count := range []int{maxErrors - 1, maxErrors} {
		errs := schema.ValidateWithVariables(tests[0].query, map[string]any{"input": nulls[:count]})
		if len(errs) != count {
			t.Errorf("expected %d errors for %d invalid values, got %d", count, count, len(errs))
		}
	}

	clone := schema.MustClone(resolver)
	if errs := clone.ValidateWithVariables(tests[0].query, tests[0].variables); len(errs) != maxErrors+1 {
		t.Errorf("expected clone to enforce the limit of %d, got %d errors", maxErrors, len(errs))
	}
}

type inputFieldDefaultResolver struct{}

func (r *inputFieldDefaultResolver) Items(args struct{ Page struct{ Limit int32 } }) int32 {
	return args.Page.Limit
}

func TestInputFieldDefaultInVariable(t *testing.T) {
	schema := graphql.MustParseSchema(`
		input Page {
			limit: Int! = 10
		}

		type Query {
			items(page: Page!): Int!
		}`, &inputFieldDefaultResolver{})
	query := `query q($page: Page!) { items(page: $page) }`

	gqltesting.RunTests(t, []*gqltesting.Test{{
		Schema:         schema,
		Query:          `{ items(page: {}) }`,
		ExpectedResult: `{"items": 10}`,
	}, {
		Schema:         schema,
		Query:          query,
		Variables:      map[string]any{"page": map[string]any{}},
		ExpectedResult: `{"items": 10}`,
	}, {
		Schema:         schema,
		Query:          query,
		Variables:      map[string]any{"page": map[string]any{"limit": 3}},
		ExpectedResult: `{"items": 3}`,
	}})

	// An explicit null is not an omitted field, so the default does not apply.
	res := schema.Exec(context.Background(), query, "", map[string]any{"page": map[string]any{"limit": nil}})
	if len(res.Errors) != 1 || res.Errors[0].Rule != "VariablesOfCorrectType" {
		t.Fatalf("want one VariablesOfCorrectType error for an explicit null, got %v", res.Errors)
	}
}

type (
	interfaceImplementingInterfaceResolver struct{}
	interfaceImplementingInterfaceExample  struct {
		A string
		B string
		C bool
	}
)

func (r *interfaceImplementingInterfaceResolver) Hey() *interfaceImplementingInterfaceExample {
	return &interfaceImplementingInterfaceExample{
		A: "testing",
		B: "test",
		C: true,
	}
}

func TestInterfaceImplementingInterface(t *testing.T) {
	gqltesting.RunTests(t, []*gqltesting.Test{{
		Schema: graphql.MustParseSchema(`
        interface A {
          a: String!
        }
        interface B implements A {
          a: String!
          b: String!
        }
        interface C implements B & A {
          a: String!
          b: String!
          c: Boolean!
        }
        type ABC implements C {
          a: String!
          b: String!
          c: Boolean!
        }
        type Query {
          hey: ABC
        }`, &interfaceImplementingInterfaceResolver{}, graphql.UseFieldResolvers(), graphql.UseFieldResolvers()),
		Query: `query {hey { a b c }}`,
		ExpectedResult: `
				{
					"hey": {
						"a": "testing",
						"b": "test",
						"c": true
					}
				}
			`,
	}})
}

func TestCircularFragmentMaxDepth(t *testing.T) {
	withMaxDepth := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.MaxDepth(2))
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: withMaxDepth,
			Query: `
	              query {
	                  ...X
	              }

	              fragment X on Query {
	                  ...Y
	              }
	              fragment Y on Query {
	                  ...X
	              }
	          `,
			ExpectedErrors: []*gqlerrors.QueryError{{
				Message: `Cannot spread fragment "X" within itself via "Y".`,
				Rule:    "NoFragmentCyclesRule",
				Locations: []gqlerrors.Location{
					{Line: 7, Column: 20},
					{Line: 10, Column: 20},
				},
			}},
		},
	})
}

func TestMaxQueryLength(t *testing.T) {
	withMaxQueryLen := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.MaxQueryLength(75))
	oversizedQuery := `
				query HeroForEpisode {
					hero(episode: WRATH_OF_KHAN) {
						name
					}
				}
			`
	const expectedMessage = `query length 91 exceeds the maximum allowed query length of 75 bytes`
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: withMaxQueryLen,
			// Query length is 69 bytes
			Query: `
				query {
					hero(episode: EMPIRE) {
						name
					}
				}
			`,
			ExpectedResult: `{"hero":{"name":"Luke Skywalker"}}`,
		},
		{
			Schema: withMaxQueryLen,
			Query:  oversizedQuery,
			ExpectedErrors: []*gqlerrors.QueryError{{
				Message: expectedMessage,
			}},
		},
	})

	for name, validate := range map[string]func(string) []*gqlerrors.QueryError{
		"Validate": withMaxQueryLen.Validate,
		"ValidateWithVariables": func(query string) []*gqlerrors.QueryError {
			return withMaxQueryLen.ValidateWithVariables(query, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			errs := validate(oversizedQuery)
			if len(errs) != 1 || errs[0].Message != expectedMessage {
				t.Fatalf("expected max query length error %q, got %#v", expectedMessage, errs)
			}
		})
	}
}

type (
	RootResolver         struct{}
	QueryResolver        struct{}
	MutationResolver     struct{}
	SubscriptionResolver struct {
		err      error
		upstream <-chan *helloEventResolver
	}
)

func (r *RootResolver) Query() *QueryResolver {
	return &QueryResolver{}
}

func (r *RootResolver) Mutation() *MutationResolver {
	return &MutationResolver{}
}

type helloEventResolver struct {
	msg string
	err error
}

func (r *helloEventResolver) Msg() (string, error) {
	return r.msg, r.err
}

func closedHelloEventUpstream(rr ...*helloEventResolver) <-chan *helloEventResolver {
	c := make(chan *helloEventResolver, len(rr))
	for _, r := range rr {
		c <- r
	}
	close(c)
	return c
}

func (r *RootResolver) Subscription() *SubscriptionResolver {
	return &SubscriptionResolver{
		upstream: closedHelloEventUpstream(
			&helloEventResolver{msg: "Hello subscription!"},
			&helloEventResolver{err: errors.New("resolver error")},
			&helloEventResolver{msg: "Hello again!"},
		),
	}
}

func (qr *QueryResolver) Hello() string {
	return "Hello query!"
}

func (mr *MutationResolver) Hello() string {
	return "Hello mutation!"
}

func (sr *SubscriptionResolver) Hello(ctx context.Context) (chan *helloEventResolver, error) {
	if sr.err != nil {
		return nil, sr.err
	}

	c := make(chan *helloEventResolver)
	go func() {
		for r := range sr.upstream {
			select {
			case <-ctx.Done():
				close(c)
				return
			case c <- r:
			}
		}
		close(c)
	}()

	return c, nil
}

type errRootResolver1 struct {
	RootResolver
}

// Query is invalid because it doesn't have a return value.
func (*errRootResolver1) Query() {}

type errRootResolver2 struct {
	RootResolver
}

// Query is invalid because it has more than 1 return value
func (*errRootResolver2) Query() (*QueryResolver, error) {
	return nil, nil
}

type errRootResolver3 struct {
	RootResolver
}

// Mutation is invalid because it returns nil
func (*errRootResolver3) Mutation() *MutationResolver {
	return nil
}

type errRootResolver4 struct {
	RootResolver
}

// Query is invalid because it doesn't return a pointer.
func (*errRootResolver4) Query() MutationResolver {
	return MutationResolver{}
}

type errRootResolver5 struct {
	RootResolver
}

// Query is invalid because it returns *[]int instead of a resolver.
func (*errRootResolver5) Query() *[]int {
	return &[]int{1, 2}
}

type errRootResolver6 struct {
	RootResolver
}

// Mutation is invalid because it returns a map[string]int instead of a resolver.
func (*errRootResolver6) Mutation() map[string]int {
	return map[string]int{"key": 3}
}

type errRootResolver7 struct {
	RootResolver
}

// Subscription is invalid because it returns an invalid resolver.
func (*errRootResolver7) Subscription() any {
	a := struct {
		Name string
	}{Name: "invalid"}
	return &a
}

type errRootResolver8 struct {
	RootResolver
}

// Query is invalid because it accepts arguments.
func (*errRootResolver8) Query(ctx context.Context) *QueryResolver {
	return &QueryResolver{}
}

// TestSeparateResolvers ensures that a field with the same name is allowed in different operations
func TestSeparateResolvers(t *testing.T) {
	helloEverywhere := `
		schema {
			query: Query
			mutation: Mutation
			subscription: Subscription
		}

		type Query {
			hello: String!
		}

		type Mutation {
			hello: String!
		}

		type Subscription {
			hello: HelloEvent!
		}

		type HelloEvent {
			msg: String!
		}
	`

	separateSchema := graphql.MustParseSchema(helloEverywhere, &RootResolver{})

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: separateSchema,
			Query: `
				query {
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello query!"
				}
			`,
		},
		{
			Schema: separateSchema,
			Query: `
				mutation {
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello mutation!"
				}
			`,
		},
	})

	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name:   "ok",
			Schema: separateSchema,
			Query: `
				subscription {
					hello {
						msg
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"hello": {
								"msg": "Hello subscription!"
							}
						}
					`),
				},
				{
					// null propagates all the way up because msg is non-null
					Data:   json.RawMessage(`null`),
					Errors: []*gqlerrors.QueryError{gqlerrors.Errorf("%s", errResolver)},
				},
				{
					Data: json.RawMessage(`
						{
							"hello": {
								"msg": "Hello again!"
							}
						}
					`),
				},
			},
		},
	})

	// test errors with invalid resolvers
	tests := []struct {
		name     string
		resolver any
		opts     []graphql.SchemaOpt
		wantErr  string
	}{
		{
			name:     "query_method_has_no_return_val",
			resolver: &errRootResolver1{},
			wantErr:  "method \"Query\" of *graphql_test.errRootResolver1 must have 1 return value, got 0",
		},
		{
			name:     "query_method_returns_too_many_vals",
			resolver: &errRootResolver2{},
			wantErr:  "method \"Query\" of *graphql_test.errRootResolver2 must have 1 return value, got 2",
		},
		{
			name:     "mutation_method_returns_nil",
			resolver: &errRootResolver3{},
			wantErr:  "method \"Mutation\" of *graphql_test.errRootResolver3 must return a non-nil result, got <nil>",
		},
		{
			name:     "query_method_does_not_return_a_pointer",
			resolver: &errRootResolver4{},
			wantErr:  "method \"Query\" of *graphql_test.errRootResolver4 must return an interface or a pointer, got graphql_test.MutationResolver",
		},
		{
			name:     "query_method_returns_invalid_resolver_type",
			resolver: &errRootResolver5{},
			wantErr:  "*[]int does not resolve \"Query\": missing method for field \"hello\"",
		},
		{
			name:     "mutation_method_returns_invalid_resolver_type",
			resolver: &errRootResolver6{},
			wantErr:  "method \"Mutation\" of *graphql_test.errRootResolver6 must return an interface or a pointer, got map[string]int",
		},
		{
			name:     "query_subscription_returns_invalid_resolver_type",
			resolver: &errRootResolver7{},
			wantErr:  "*struct { Name string } does not resolve \"Subscription\": missing method for field \"hello\"",
		},
		{
			name:     "mutation_method_returns_invalid_resolver_type",
			resolver: &errRootResolver8{},
			wantErr:  "method \"Query\" of *graphql_test.errRootResolver8 must not accept any arguments, got 1",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := graphql.ParseSchema(helloEverywhere, tt.resolver, tt.opts...)
			if err == nil {
				t.Fatalf("want err: %q, got: <nil>", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("want err: %q, got: %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestSchemaExtension(t *testing.T) {
	t.Parallel()

	sdl := `
	directive @awesome on SCHEMA

	schema {
		query: Query
	}

	type Query {
		hello: String!
	}

	extend schema @awesome
	`
	schema := graphql.MustParseSchema(sdl, &helloResolver{})

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema,
			Query: `
				{
					hello
				}
			`,
			ExpectedResult: `
				{
					"hello": "Hello world!"
				}
			`,
		},
	})

	ast := schema.AST()
	dirs := ast.SchemaDefinition.Directives
	if len(dirs) != 1 {
		t.Fatalf("expected 1 schema directive, got %d", len(dirs))
	}
	name := dirs[0].Name.Name
	if name != "awesome" {
		t.Fatalf(`expected an "awesome" schema directive, got %q`, dirs[0].Name.Name)
	}
}

func TestGraphqlNames(t *testing.T) {
	t.Parallel()

	sdl1 := `
	type Query {
		hello: String!
	}
	`
	type invalidResolver1 struct {
		Field1 string `graphql:"hello"`
		Field2 string `graphql:"hello"`
	}

	wantErr := fmt.Errorf(`*graphql_test.invalidResolver1 does not resolve "Query": multiple fields have a graphql reflect tag "hello"`)
	_, err := graphql.ParseSchema(sdl1, &invalidResolver1{}, graphql.UseFieldResolvers())
	if err == nil || err.Error() != wantErr.Error() {
		t.Fatalf("want err %q, got %q", wantErr, err)
	}

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(`
				type Query {
					_hello: String!
					hello: String!
					Hello: String!
					HELLO: String!
				}`,
				func() any {
					type helloTagResolver struct {
						Hello           string
						HelloUnderscore string `graphql:"_hello"`
						HelloLower      string `graphql:"hello"`
						HelloTitle      string `graphql:"Hello"`
						HelloUpper      string `graphql:"HELLO"`
					}
					return &helloTagResolver{
						Hello:           "This field will not be used during query execution!",
						HelloLower:      "Hello, graphql!",
						HelloTitle:      "Hello, GraphQL!",
						HelloUnderscore: "Hello, _!",
						HelloUpper:      "Hello, GRAPHQL!",
					}
				}(),
				graphql.UseFieldResolvers()),
			Query: `
				{
					_hello
					hello
					Hello
					HELLO
				}
			`,
			ExpectedResult: `
				{
					"_hello": "Hello, _!",
				    "hello": "Hello, graphql!",
				    "Hello": "Hello, GraphQL!",
				    "HELLO": "Hello, GRAPHQL!"
				}
			`,
		},
	})
}

func Test_fieldFunc(t *testing.T) {
	sdl := `
		type Query {
			hello(name: String!): String!
		}
	`
	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: graphql.MustParseSchema(sdl,
				func() any {
					type helloTagResolver struct {
						Hello func(args struct{ Name string }) string
					}
					fn := func(args struct{ Name string }) string {
						return "Hello, " + args.Name + "!"
					}
					return &helloTagResolver{
						Hello: fn,
					}
				}(),
				graphql.UseFieldResolvers()),
			Query: `
				{
					hello(name: "GraphQL")
				}
			`,
			ExpectedResult: `
				{
				    "hello": "Hello, GraphQL!"
				}
			`,
		},
		{
			Schema: graphql.MustParseSchema(sdl,
				func() any {
					type helloTagResolver struct {
						Greet func(ctx context.Context, args struct{ Name string }) (string, error) `graphql:"hello"`
					}
					fn := func(_ context.Context, args struct{ Name string }) (string, error) {
						return "Hello, " + args.Name + "!", nil
					}
					return &helloTagResolver{
						Greet: fn,
					}
				}(),
				graphql.UseFieldResolvers()),
			Query: `
				{
					hello(name: "GraphQL")
				}
			`,
			ExpectedResult: `
				{
				    "hello": "Hello, GraphQL!"
				}
			`,
		},
	})
}

func TestParseSchema_multipleExecutable(t *testing.T) {
	t.Parallel()

	// Multiple executable schemas, created from the same shared definition.
	// These can apply distinct options, and resolve queries independently
	s1 := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.MaxDepth(2))
	s2 := s1.MustClone(&starwars.Resolver{}, graphql.MaxQueryLength(20))

	query := `
		query {
			hero {
				id
				name
				friends {
					name
				}
			}
		}`

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: s1,
			Query:  query,
			ExpectedErrors: []*gqlerrors.QueryError{{
				Message: `Field "name" has depth 3 that exceeds max depth 2`,
				Rule:    "MaxDepthExceeded",
				Locations: []gqlerrors.Location{
					{Line: 7, Column: 6},
				},
			}},
		},
		{
			Schema: s2,
			Query:  query,
			ExpectedErrors: []*gqlerrors.QueryError{{
				Message: `query length 75 exceeds the maximum allowed query length of 20 bytes`,
			}},
		},
	})
}

func TestSchemaClone(t *testing.T) {
	tests := []struct {
		name          string
		resolver      any
		shouldSucceed bool
	}{
		{
			name:          "clone with same resolver type",
			resolver:      &starwars.Resolver{},
			shouldSucceed: true,
		},
		{
			name:          "clone with nil resolver",
			resolver:      nil,
			shouldSucceed: true,
		},
		{
			name:          "clone with invalid resolver",
			resolver:      struct{}{},
			shouldSucceed: false,
		},
	}

	baseSchema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clone, err := baseSchema.Clone(tt.resolver)

			if tt.shouldSucceed && err != nil {
				t.Errorf("Clone: expected no error, got %v", err)
			}
			if !tt.shouldSucceed && err == nil {
				t.Errorf("Clone: expected error, got nil")
			}
			if tt.shouldSucceed && clone == nil {
				t.Errorf("Clone: expected non-nil clone, got nil")
			}
			if tt.shouldSucceed && clone == baseSchema {
				t.Errorf("Clone: expected different instance, got same")
			}
		})
	}
}

func TestSchemaMustClone(t *testing.T) {
	baseSchema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})

	tests := []struct {
		name        string
		resolver    any
		shouldPanic bool
		testFunc    func(t *testing.T, clone *graphql.Schema)
	}{
		{
			name:        "must clone with valid resolver",
			resolver:    &starwars.Resolver{},
			shouldPanic: false,
			testFunc: func(t *testing.T, clone *graphql.Schema) {
				if clone == nil {
					t.Errorf("MustClone: expected non-nil clone, got nil")
				}
				if clone == baseSchema {
					t.Errorf("MustClone: expected different instance, got same")
				}
			},
		},
		{
			name:        "must clone with invalid resolver",
			resolver:    struct{}{},
			shouldPanic: true,
			testFunc: func(t *testing.T, clone *graphql.Schema) {
				// Should not reach here
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defer func() {
				r := recover()
				if tt.shouldPanic && r == nil {
					t.Errorf("MustClone: expected panic, but none occurred")
				}
				if !tt.shouldPanic && r != nil {
					t.Errorf("MustClone: unexpected panic: %v", r)
				}
			}()

			clone := baseSchema.MustClone(tt.resolver)
			tt.testFunc(t, clone)
		})
	}

	t.Run("must clone can be called multiple times", func(t *testing.T) {
		clone1 := baseSchema.MustClone(&starwars.Resolver{})
		clone2 := baseSchema.MustClone(&starwars.Resolver{})

		if clone1 == clone2 {
			t.Errorf("MustClone: expected different instances, got same")
		}
		if clone1 == baseSchema || clone2 == baseSchema {
			t.Errorf("MustClone: clones should differ from base")
		}
	})
}

func TestSchemaCloneWithOptions(t *testing.T) {
	baseSchema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{},
		graphql.MaxDepth(10),
		graphql.MaxQueryLength(1000),
		graphql.MaxParallelism(5),
	)

	tests := []struct {
		name     string
		opts     []graphql.SchemaOpt
		testFunc func(t *testing.T, clone *graphql.Schema)
	}{
		{
			name: "clone inherits parent maxDepth",
			opts: []graphql.SchemaOpt{},
			testFunc: func(t *testing.T, clone *graphql.Schema) {
				// Clone with same deep query as parent should work
				ctx := context.Background()
				deepQuery := `{ hero { friends { friends { friends { name } } } } }`
				result := clone.Exec(ctx, deepQuery, "", nil)
				if len(result.Errors) > 0 {
					t.Errorf("Clone: inherited maxDepth should allow deep queries, got errors: %v", result.Errors)
				}
			},
		},
		{
			name: "clone with MaxDepth override",
			opts: []graphql.SchemaOpt{graphql.MaxDepth(2)},
			testFunc: func(t *testing.T, clone *graphql.Schema) {
				// Clone with overridden shallow maxDepth should reject deep queries
				ctx := context.Background()
				deepQuery := `{ hero { friends { friends { name } } } }`
				result := clone.Exec(ctx, deepQuery, "", nil)
				if len(result.Errors) == 0 {
					t.Errorf("Clone: overridden maxDepth(2) should reject deep queries, but succeeded")
				}
			},
		},
		{
			name: "clone preserves non-overridden options",
			opts: []graphql.SchemaOpt{graphql.MaxDepth(7)},
			testFunc: func(t *testing.T, clone *graphql.Schema) {
				// Just verify clone works
				ctx := context.Background()
				result := clone.Exec(ctx, `{ hero { name } }`, "", nil)
				if len(result.Errors) > 0 {
					t.Errorf("Clone: basic query should work: %v", result.Errors)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clone, err := baseSchema.Clone(&starwars.Resolver{}, tt.opts...)
			if err != nil {
				t.Errorf("Clone: unexpected error: %v", err)
				return
			}
			tt.testFunc(t, clone)
		})
	}
}

func TestSchemaCloneInheritsValidateDeprecated(t *testing.T) {
	const sdl = `
		schema { query: Query }
		type Query {
			deprecatedField: String! @deprecated(reason: "Use replacementField")
		}
	`
	baseSchema := graphql.MustParseSchema(sdl, &testValidateDeprecatedResolver{}, graphql.ValidateDeprecated())
	clone := baseSchema.MustClone(&testValidateDeprecatedResolver{})

	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: clone,
		Query:  `{ deprecatedField }`,
		ExpectedErrors: []*gqlerrors.QueryError{
			{
				Message:   "The field Query.deprecatedField is deprecated. Use replacementField",
				Locations: []gqlerrors.Location{{Line: 1, Column: 3}},
				Rule:      "NoDeprecatedCustomRule",
			},
		},
	})
}

func TestSchemaCloneMultiTenant(t *testing.T) {
	privateSchema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.MaxDepth(8))
	publicSchema, err := privateSchema.Clone(&starwars.Resolver{}, graphql.MaxDepth(3))
	if err != nil {
		t.Fatalf("Clone: unexpected error: %v", err)
	}

	ctx := context.Background()
	deepQuery := `{ hero { friends { friends { name } } } }`

	privateResult := privateSchema.Exec(ctx, deepQuery, "", nil)
	if len(privateResult.Errors) > 0 {
		t.Errorf("Private schema: expected no errors, got %v", privateResult.Errors)
	}

	publicResult := publicSchema.Exec(ctx, deepQuery, "", nil)
	if len(publicResult.Errors) == 0 {
		t.Errorf("Public schema: expected validation error for deep query, got none")
	}

	shallowQuery := `{ hero { name } }`

	privateResult = privateSchema.Exec(ctx, shallowQuery, "", nil)
	if len(privateResult.Errors) > 0 {
		t.Errorf("Private schema (shallow): expected no errors, got %v", privateResult.Errors)
	}

	publicResult = publicSchema.Exec(ctx, shallowQuery, "", nil)
	if len(publicResult.Errors) > 0 {
		t.Errorf("Public schema (shallow): expected no errors, got %v", publicResult.Errors)
	}
}

func TestSchemaCloneIndependentExecution(t *testing.T) {
	baseSchema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})

	clone1 := baseSchema.MustClone(&starwars.Resolver{})
	clone2 := baseSchema.MustClone(&starwars.Resolver{})

	ctx := context.Background()
	query := `{ hero { name } }`

	baseResult := baseSchema.Exec(ctx, query, "", nil)
	clone1Result := clone1.Exec(ctx, query, "", nil)
	clone2Result := clone2.Exec(ctx, query, "", nil)

	if len(baseResult.Errors) > 0 || len(clone1Result.Errors) > 0 || len(clone2Result.Errors) > 0 {
		t.Errorf("Execution failed on one or more schemas")
	}

	if string(baseResult.Data) != string(clone1Result.Data) ||
		string(clone1Result.Data) != string(clone2Result.Data) {
		t.Errorf("Results differ between base and clones")
	}
}

func TestApplyResolver(t *testing.T) {
	tests := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "apply resolver to nil-resolver schema",
			testFunc: func(t *testing.T) {
				schema, err := graphql.ParseSchema(starwars.Schema, nil)
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				err = schema.ApplyResolver(&starwars.Resolver{})
				if err != nil {
					t.Errorf("ApplyResolver: unexpected error: %v", err)
				}

				ctx := context.Background()
				result := schema.Exec(ctx, `{ hero { name } }`, "", nil)
				if len(result.Errors) > 0 {
					t.Errorf("Exec after ApplyResolver: got unexpected errors: %v", result.Errors)
				}
			},
		},
		{
			name: "apply resolver to schema with existing resolver",
			testFunc: func(t *testing.T) {
				schema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})
				err := schema.ApplyResolver(&starwars.Resolver{})
				if err == nil {
					t.Errorf("ApplyResolver: expected error for double application, got nil")
				}
			},
		},
		{
			name: "apply invalid resolver",
			testFunc: func(t *testing.T) {
				schema, err := graphql.ParseSchema(starwars.Schema, nil)
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				err = schema.ApplyResolver(struct{}{})
				if err == nil {
					t.Errorf("ApplyResolver: expected error for invalid resolver, got nil")
				}
			},
		},
		{
			name: "apply nil resolver argument to non-nil schema",
			testFunc: func(t *testing.T) {
				schema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})

				err := schema.ApplyResolver(nil)
				if err == nil {
					t.Errorf("ApplyResolver: expected error for nil resolver argument to non-nil schema, got nil")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.testFunc(t)
		})
	}
}

func TestApplyResolverExecutable(t *testing.T) {
	schema, err := graphql.ParseSchema(starwars.Schema, nil)
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}

	t.Run("schema with nil resolver panics", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Errorf("Exec: expected panic, but none occurred")
			}
		}()
		schema.Exec(context.Background(), `{ hero { name } }`, "", nil)
	})

	err = schema.ApplyResolver(&starwars.Resolver{})
	if err != nil {
		t.Fatalf("ApplyResolver: unexpected error: %v", err)
	}

	t.Run("after ApplyResolver schema can execute", func(t *testing.T) {
		ctx := context.Background()
		result := schema.Exec(ctx, `{ hero { name } }`, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Exec: unexpected errors: %v", result.Errors)
		}
		if result.Data == nil {
			t.Errorf("Exec: expected data, got nil")
		}
	})

	t.Run("after ApplyResolver introspection still works", func(t *testing.T) {
		ctx := context.Background()
		introspectionQuery := `{ __schema { queryType { name } } }`
		result := schema.Exec(ctx, introspectionQuery, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Introspection: unexpected errors: %v", result.Errors)
		}
	})
}

func TestApplyResolverConcurrency(t *testing.T) {
	t.Run("concurrent ApplyResolver calls", func(t *testing.T) {
		schema, err := graphql.ParseSchema(starwars.Schema, nil)
		if err != nil {
			t.Fatalf("ParseSchema: unexpected error: %v", err)
		}

		const numGoroutines = 10
		var successCount atomic.Int32
		var wg sync.WaitGroup

		wg.Add(numGoroutines)
		for range numGoroutines {
			go func() {
				defer wg.Done()
				err := schema.ApplyResolver(&starwars.Resolver{})
				if err == nil {
					successCount.Add(1)
				}
			}()
		}
		wg.Wait()

		if got := successCount.Load(); got != 1 {
			t.Errorf("Concurrency: expected 1 success, got %d", got)
		}
	})

	t.Run("multiple goroutines racing on fresh schema", func(t *testing.T) {
		const numIterations = 5
		for iter := range numIterations {
			schema, err := graphql.ParseSchema(starwars.Schema, nil)
			if err != nil {
				t.Fatalf("ParseSchema: unexpected error: %v", err)
			}

			const numGoroutines = 20
			var successCount atomic.Int32
			var wg sync.WaitGroup

			wg.Add(numGoroutines)
			for range numGoroutines {
				go func() {
					defer wg.Done()
					err := schema.ApplyResolver(&starwars.Resolver{})
					if err == nil {
						successCount.Add(1)
					}
				}()
			}
			wg.Wait()

			if got := successCount.Load(); got != 1 {
				t.Errorf("Iteration %d: expected 1 success, got %d", iter, got)
			}
		}
	})

	t.Run("failed calls don't corrupt schema state", func(t *testing.T) {
		schema, err := graphql.ParseSchema(starwars.Schema, nil)
		if err != nil {
			t.Fatalf("ParseSchema: unexpected error: %v", err)
		}

		err = schema.ApplyResolver(&starwars.Resolver{})
		if err != nil {
			t.Fatalf("ApplyResolver: first application failed: %v", err)
		}

		ctx := context.Background()
		result := schema.Exec(ctx, `{ hero { name } }`, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Exec after ApplyResolver: got unexpected errors: %v", result.Errors)
		}
	})
}

func TestApplyResolverIdempotent(t *testing.T) {
	schema, err := graphql.ParseSchema(starwars.Schema, nil)
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}

	tests := []struct {
		name    string
		wantErr bool
	}{
		{
			name:    "apply resolver once",
			wantErr: false,
		},
		{
			name:    "apply resolver again returns error",
			wantErr: true,
		},
		{
			name:    "third application still returns error",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := schema.ApplyResolver(&starwars.Resolver{})
			if (err != nil) != tt.wantErr {
				t.Errorf("ApplyResolver: got error: %v, want error: %v", err, tt.wantErr)
			}
		})
	}

	t.Run("original resolver still active", func(t *testing.T) {
		ctx := context.Background()
		result := schema.Exec(ctx, `{ hero { name } }`, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Exec: got unexpected errors: %v", result.Errors)
		}
	})
}

func TestCloneFromNilResolverBase(t *testing.T) {
	tests := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "clone nil-resolver schema with resolver",
			testFunc: func(t *testing.T) {
				baseSchema, err := graphql.ParseSchema(starwars.Schema, nil)
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				clone, err := baseSchema.Clone(&starwars.Resolver{})
				if err != nil {
					t.Errorf("Clone: unexpected error: %v", err)
				}

				ctx := context.Background()
				result := clone.Exec(ctx, `{ hero { name } }`, "", nil)
				if len(result.Errors) > 0 {
					t.Errorf("Exec on clone: got unexpected errors: %v", result.Errors)
				}
			},
		},
		{
			name: "clone nil-resolver schema with nil resolver",
			testFunc: func(t *testing.T) {
				baseSchema, err := graphql.ParseSchema(starwars.Schema, nil)
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				clone, err := baseSchema.Clone(nil)
				if err != nil {
					t.Errorf("Clone: unexpected error: %v", err)
				}

				if clone == nil {
					t.Errorf("Clone: expected non-nil clone, got nil")
				}
			},
		},
		{
			name: "clone nil-resolver schema with options",
			testFunc: func(t *testing.T) {
				baseSchema, err := graphql.ParseSchema(starwars.Schema, nil, graphql.MaxDepth(10))
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				clone, err := baseSchema.Clone(&starwars.Resolver{}, graphql.MaxDepth(5))
				if err != nil {
					t.Errorf("Clone: unexpected error: %v", err)
				}

				if clone == nil {
					t.Errorf("Clone: expected non-nil clone, got nil")
				}
			},
		},
		{
			name: "parent remains nil-resolver unaffected by clone",
			testFunc: func(t *testing.T) {
				baseSchema, err := graphql.ParseSchema(starwars.Schema, nil)
				if err != nil {
					t.Fatalf("ParseSchema: unexpected error: %v", err)
				}

				_, err = baseSchema.Clone(&starwars.Resolver{})
				if err != nil {
					t.Errorf("Clone: unexpected error: %v", err)
				}

				// Parent should still be introspection-only (we check via panic when executing)
				defer func() {
					if r := recover(); r == nil {
						t.Errorf("Parent: expected panic when executing nil-resolver schema, but none occurred")
					}
				}()
				baseSchema.Exec(context.Background(), `{ hero { name } }`, "", nil)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.testFunc(t)
		})
	}
}

func TestCloneFromNilResolverMultipleTimes(t *testing.T) {
	baseSchema, err := graphql.ParseSchema(starwars.Schema, nil)
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}

	clone1, err := baseSchema.Clone(&starwars.Resolver{})
	if err != nil {
		t.Fatalf("Clone 1: unexpected error: %v", err)
	}

	clone2, err := baseSchema.Clone(&starwars.Resolver{})
	if err != nil {
		t.Fatalf("Clone 2: unexpected error: %v", err)
	}

	cloneOfClone1, err := clone1.Clone(&starwars.Resolver{})
	if err != nil {
		t.Fatalf("Clone of Clone 1: unexpected error: %v", err)
	}

	if clone1 == clone2 {
		t.Errorf("Clone 1 and Clone 2: expected different instances")
	}
	if clone1 == cloneOfClone1 {
		t.Errorf("Clone 1 and CloneOfClone1: expected different instances")
	}

	ctx := context.Background()
	query := `{ hero { name } }`

	for i, schema := range []*graphql.Schema{clone1, clone2, cloneOfClone1} {
		result := schema.Exec(ctx, query, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Schema %d execution: got unexpected errors: %v", i, result.Errors)
		}
	}
}

func TestMultiCloneScenarioWithNilBase(t *testing.T) {
	baseSchema, err := graphql.ParseSchema(starwars.Schema, nil)
	if err != nil {
		t.Fatalf("ParseSchema: unexpected error: %v", err)
	}

	schemas := make(map[string]*graphql.Schema)
	schemas["private"], err = baseSchema.Clone(&starwars.Resolver{}, graphql.MaxDepth(8))
	if err != nil {
		t.Fatalf("Clone private: unexpected error: %v", err)
	}

	schemas["public"], err = baseSchema.Clone(&starwars.Resolver{}, graphql.MaxDepth(3))
	if err != nil {
		t.Fatalf("Clone public: unexpected error: %v", err)
	}

	ctx := context.Background()
	query := `{ hero { name } }`

	for name, schema := range schemas {
		result := schema.Exec(ctx, query, "", nil)
		if len(result.Errors) > 0 {
			t.Errorf("Schema %s: got unexpected errors: %v", name, result.Errors)
		}
		if result.Data == nil {
			t.Errorf("Schema %s: expected data, got nil", name)
		}
	}

	deepQuery := `{ hero { friends { friends { friends { name } } } } }`
	privateResult := schemas["private"].Exec(ctx, deepQuery, "", nil)
	publicResult := schemas["public"].Exec(ctx, deepQuery, "", nil)

	if len(privateResult.Errors) > 0 {
		t.Errorf("Schema private deep query: got unexpected errors: %v", privateResult.Errors)
	}
	if len(publicResult.Errors) == 0 {
		t.Errorf("Schema public deep query: expected validation error, got none")
	}
}

func TestDisableMemoryPooling_QueryParity(t *testing.T) {
	t.Parallel()

	pooled := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})
	nonPooled := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.DisableMemoryPooling())

	query := `{ hero { id name appearsIn } }`
	baseline := pooled.Exec(context.Background(), query, "", nil)

	gqltesting.RunTest(t, &gqltesting.Test{
		Schema:         nonPooled,
		Query:          query,
		ExpectedResult: string(baseline.Data),
		ExpectedErrors: baseline.Errors,
	})
}

func TestDisableMemoryPooling_ErrorParity(t *testing.T) {
	t.Parallel()

	pooled := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})
	nonPooled := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.DisableMemoryPooling())

	query := `{ invalidField }`
	baseline := pooled.Exec(context.Background(), query, "", nil)

	gqltesting.RunTest(t, &gqltesting.Test{
		Schema:         nonPooled,
		Query:          query,
		ExpectedResult: string(baseline.Data),
		ExpectedErrors: baseline.Errors,
	})
}

func TestDisableMemoryPooling_OptionCompatibility(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.DisableMemoryPooling(), graphql.DisableFieldSelections())
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: schema,
		Query:  `{ hero { id name } }`,
		ExpectedResult: `
			{
				"hero": {
					"id": "2001",
					"name": "R2-D2"
				}
			}
		`,
	})
}

func TestMaxPooledBufferCap_OptionCompatibility(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{}, graphql.MaxPooledBufferCap(8<<10))
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: schema,
		Query:  `{ hero { id name } }`,
		ExpectedResult: `
			{
				"hero": {
					"id": "2001",
					"name": "R2-D2"
				}
			}
		`,
	})
}

type oneOfSearchResolver struct{}

type oneOfUser struct {
	id    string
	email string
}

type oneOfSearchUserArgs struct {
	Input struct {
		ID    *string
		Email *string
	}
}

func (r *oneOfSearchResolver) SearchUser(args oneOfSearchUserArgs) *oneOfUser {
	if args.Input.ID != nil {
		return &oneOfUser{id: *args.Input.ID, email: "user@example.com"}
	}
	if args.Input.Email != nil {
		return &oneOfUser{id: "123", email: *args.Input.Email}
	}
	return nil
}

func (u *oneOfUser) ID() graphql.ID {
	return graphql.ID(u.id)
}

func (u *oneOfUser) Email() string {
	return u.email
}

func TestOneOfInputValidation(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		schema {
			query: Query
		}

		type Query {
			searchUser(input: SearchInput!): User
		}

		input SearchInput @oneOf {
			id: String
			email: String
		}

		type User {
			id: ID!
			email: String!
		}
	`, &oneOfSearchResolver{})

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema,
			Query: `
				{
					searchUser(input: {}) {
						id
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `OneOf Input Object "SearchInput" must specify exactly one key.`,
					Rule:    "ValuesOfCorrectTypeRule",
					Locations: []gqlerrors.Location{
						{Line: 3, Column: 24},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				{
					searchUser(input: { id: "456" }) {
						id
						email
					}
				}
			`,
			ExpectedResult: `
				{
					"searchUser": {
						"id": "456",
						"email": "user@example.com"
					}
				}
			`,
		},
		{
			Schema: schema,
			Query: `
				{
					searchUser(input: { email: "test@example.com" }) {
						id
						email
					}
				}
			`,
			ExpectedResult: `
				{
					"searchUser": {
						"id": "123",
						"email": "test@example.com"
					}
				}
			`,
		},
		{
			Schema: schema,
			Query: `
				{
					searchUser(input: { id: "123", email: "test@example.com" }) {
						id
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `OneOf Input Object "SearchInput" must specify exactly one key.`,
					Rule:    "ValuesOfCorrectTypeRule",
					Locations: []gqlerrors.Location{
						{Line: 3, Column: 24},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				query($id: String) {
					searchUser(input: { id: $id }) {
						id
					}
				}
			`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `Variable "$id" is of type "String" but must be non-nullable to be used for OneOf Input Object "SearchInput".`,
					Rule:    "VariablesInAllowedPositionRule",
					Locations: []gqlerrors.Location{
						{Line: 2, Column: 11},
						{Line: 3, Column: 30},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				query($id: String!) {
					searchUser(input: { id: $id }) {
						id
						email
					}
				}
			`,
			Variables: map[string]any{
				"id": "789",
			},
			ExpectedResult: `
				{
					"searchUser": {
						"id": "789",
						"email": "user@example.com"
					}
				}
			`,
		},
		{
			// The whole input object is supplied through a variable (as opposed to
			// the previous cases, where only a single field's value came from a
			// variable). This exercises validateValue's *ast.InputObject case
			// rather than validateValueType's, and must be rejected just like the
			// literal `{}` case above.
			Schema: schema,
			Query: `
				query($input: SearchInput!) {
					searchUser(input: $input) {
						id
					}
				}
			`,
			Variables: map[string]any{
				"input": map[string]any{},
			},
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: "Variable \"input\" has invalid value.\nOneOf Input Object \"SearchInput\" must specify exactly one key.",
					Rule:    "VariablesOfCorrectType",
					Locations: []gqlerrors.Location{
						{Line: 2, Column: 11},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				query($input: SearchInput!) {
					searchUser(input: $input) {
						id
					}
				}
			`,
			Variables: map[string]any{
				"input": map[string]any{"id": "123", "email": "test@example.com"},
			},
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: "Variable \"input\" has invalid value.\nOneOf Input Object \"SearchInput\" must specify exactly one key.",
					Rule:    "VariablesOfCorrectType",
					Locations: []gqlerrors.Location{
						{Line: 2, Column: 11},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				query($input: SearchInput!) {
					searchUser(input: $input) {
						id
					}
				}
			`,
			Variables: map[string]any{
				"input": map[string]any{"id": nil},
			},
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: "Variable \"input\" has invalid value.\nField \"SearchInput.id\" must be non-null.",
					Rule:    "VariablesOfCorrectType",
					Locations: []gqlerrors.Location{
						{Line: 2, Column: 11},
					},
				},
			},
		},
		{
			Schema: schema,
			Query: `
				query($input: SearchInput!) {
					searchUser(input: $input) {
						id
					}
				}
			`,
			Variables: map[string]any{
				"input": map[string]any{"id": "456"},
			},
			ExpectedResult: `
				{
					"searchUser": {
						"id": "456"
					}
				}
			`,
		},
	})
}

const oneOfIntrospectionSchema = `
	schema {
		query: Query
	}

	type Query {
		search(by: SearchBy!): String
		users: [User!]!
	}

	input SearchBy @oneOf {
		id: ID
		email: String
	}

	input ExtendedBy {
		name: String
	}

	extend input ExtendedBy @oneOf {
		email: String
	}

	input PlainInput {
		id: ID
	}

	input Wrapped {
		single: SearchBy
		list: [SearchBy]!
		plain: PlainInput
	}

	type User implements Node {
		id: ID!
	}

	interface Node {
		id: ID!
	}

	union Result = User

	enum Color {
		RED
	}

	scalar UUID
`

type oneOfIntrospectionResolver struct{}

func (r *oneOfIntrospectionResolver) Search(args struct {
	By struct {
		ID    *graphql.ID
		Email *string
	}
}) *string {
	return nil
}

func (r *oneOfIntrospectionResolver) Users() []*oneOfIntrospectionUser {
	return nil
}

type oneOfIntrospectionUser struct{}

func (u *oneOfIntrospectionUser) ID() graphql.ID {
	return ""
}

func TestOneOfIntrospection(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(oneOfIntrospectionSchema, &oneOfIntrospectionResolver{})

	resp := schema.Exec(context.Background(), `
		{
			oneOf: __type(name: "SearchBy") { kind isOneOf }
			extended: __type(name: "ExtendedBy") { kind isOneOf }
			plain: __type(name: "PlainInput") { kind isOneOf }
			object: __type(name: "User") { kind isOneOf }
			interface: __type(name: "Node") { kind isOneOf }
			union: __type(name: "Result") { kind isOneOf }
			enum: __type(name: "Color") { kind isOneOf }
			scalar: __type(name: "UUID") { kind isOneOf }
			wrapped: __type(name: "Wrapped") {
				inputFields {
					name
					type {
						kind
						isOneOf
						ofType {
							kind
							isOneOf
							ofType {
								kind
								isOneOf
							}
						}
					}
				}
			}
			output: __type(name: "Query") {
				fields {
					name
					type {
						kind
						isOneOf
						ofType {
							kind
							isOneOf
							ofType {
								kind
								isOneOf
							}
						}
					}
				}
			}
		}
	`, "", nil)
	if len(resp.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", resp.Errors)
	}

	got, err := formatJSON(resp.Data)
	if err != nil {
		t.Fatalf("got: invalid JSON: %s", err)
	}
	want, err := formatJSON([]byte(`
		{
			"oneOf": { "kind": "INPUT_OBJECT", "isOneOf": true },
			"extended": { "kind": "INPUT_OBJECT", "isOneOf": true },
			"plain": { "kind": "INPUT_OBJECT", "isOneOf": false },
			"object": { "kind": "OBJECT", "isOneOf": null },
			"interface": { "kind": "INTERFACE", "isOneOf": null },
			"union": { "kind": "UNION", "isOneOf": null },
			"enum": { "kind": "ENUM", "isOneOf": null },
			"scalar": { "kind": "SCALAR", "isOneOf": null },
			"wrapped": {
				"inputFields": [
					{
						"name": "single",
						"type": { "kind": "INPUT_OBJECT", "isOneOf": true, "ofType": null }
					},
					{
						"name": "list",
						"type": {
							"kind": "NON_NULL",
							"isOneOf": null,
							"ofType": {
								"kind": "LIST",
								"isOneOf": null,
								"ofType": { "kind": "INPUT_OBJECT", "isOneOf": true }
							}
						}
					},
					{
						"name": "plain",
						"type": { "kind": "INPUT_OBJECT", "isOneOf": false, "ofType": null }
					}
				]
			},
			"output": {
				"fields": [
					{
						"name": "search",
						"type": { "kind": "SCALAR", "isOneOf": null, "ofType": null }
					},
					{
						"name": "users",
						"type": {
							"kind": "NON_NULL",
							"isOneOf": null,
							"ofType": {
								"kind": "LIST",
								"isOneOf": null,
								"ofType": { "kind": "NON_NULL", "isOneOf": null }
							}
						}
					}
				]
			}
		}
	`))
	if err != nil {
		t.Fatalf("want: invalid JSON: %s", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("got:  %s\nwant: %s", got, want)
	}
}

func TestOneOfInspect(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(oneOfIntrospectionSchema, nil)

	// Expected value for every input object in the schema. All other types must report nil.
	want := map[string]bool{
		"SearchBy":   true,
		"ExtendedBy": true,
		"PlainInput": false,
		"Wrapped":    false,
	}

	seen := make(map[string]bool, len(want))
	for _, typ := range schema.Inspect().Types() {
		name := typ.Name()
		if name == nil {
			t.Fatal("introspection type without a name")
		}
		got := typ.IsOneOf()

		if typ.Kind() != "INPUT_OBJECT" {
			if got != nil {
				t.Errorf("%s (%s): IsOneOf() = %v, want nil", *name, typ.Kind(), *got)
			}
			continue
		}

		expected, ok := want[*name]
		if !ok {
			t.Errorf("unexpected input object %q in schema", *name)
			continue
		}
		seen[*name] = true
		if got == nil {
			t.Errorf("%s: IsOneOf() = nil, want %v", *name, expected)
			continue
		}
		if *got != expected {
			t.Errorf("%s: IsOneOf() = %v, want %v", *name, *got, expected)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("input object %q not found in schema", name)
		}
	}
}

func TestToJSON_IncludesIsOneOf(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(oneOfIntrospectionSchema, nil)

	j, err := schema.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON failed: %s", err)
	}

	var result struct {
		Schema struct {
			Types []struct {
				Kind    string `json:"kind"`
				Name    string `json:"name"`
				IsOneOf *bool  `json:"isOneOf"`
			} `json:"types"`
		} `json:"__schema"`
	}
	if err := json.Unmarshal(j, &result); err != nil {
		t.Fatalf("failed to unmarshal ToJSON output: %s", err)
	}

	// Expected value for every input object in the schema. All other types must report null.
	want := map[string]bool{
		"SearchBy":   true,
		"ExtendedBy": true,
		"PlainInput": false,
		"Wrapped":    false,
	}

	seen := make(map[string]bool, len(want))
	for _, typ := range result.Schema.Types {
		if typ.Kind != "INPUT_OBJECT" {
			if typ.IsOneOf != nil {
				t.Errorf("%s (%s): isOneOf = %v, want null", typ.Name, typ.Kind, *typ.IsOneOf)
			}
			continue
		}

		expected, ok := want[typ.Name]
		if !ok {
			t.Errorf("unexpected input object %q in schema", typ.Name)
			continue
		}
		seen[typ.Name] = true
		if typ.IsOneOf == nil {
			t.Errorf("%s: isOneOf is missing, want %v", typ.Name, expected)
			continue
		}
		if *typ.IsOneOf != expected {
			t.Errorf("%s: isOneOf = %v, want %v", typ.Name, *typ.IsOneOf, expected)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("input object %q not found in ToJSON output", name)
		}
	}
}

type executableDescriptionsResolver struct{}

func (r *executableDescriptionsResolver) Hello(args struct{ ID graphql.ID }) string {
	return "hello:" + string(args.ID)
}

func (r *executableDescriptionsResolver) Greet(args struct{ Name string }) string {
	return "hello " + args.Name
}

func TestExecutableDescriptions_ParityScaffold(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		type Query {
			hello(id: ID!): String!
			greet(name: String!): String!
		}
	`, &executableDescriptionsResolver{})

	t.Run("exec", func(t *testing.T) {
		t.Parallel()

		gqltesting.RunTests(t, []*gqltesting.Test{
			{
				Schema:        schema,
				OperationName: "Q",
				Variables:     map[string]any{"id": "42"},
				Query: `
"operation description"
query Q(
	"identifier"
	$id: ID!
) {
	hello(id: $id)
}`,
				ExpectedResult: `{"hello":"hello:42"}`,
			},
			{
				Schema:        schema,
				OperationName: "Q",
				Variables:     map[string]any{"id": "42"},
				Query: `
query Q($id: ID!) {
	hello(id: $id)
}`,
				ExpectedResult: `{"hello":"hello:42"}`,
			},
			{
				Schema:        schema,
				OperationName: "Q",
				Query: `
"operation description"
query Q(
	"name"
	$name: String = "world"
) {
	greet(name: $name)
}`,
				ExpectedResult: `{"greet":"hello world"}`,
			},
			{
				Schema:        schema,
				OperationName: "Q",
				Query: `
query Q($name: String = "world") {
	greet(name: $name)
}`,
				ExpectedResult: `{"greet":"hello world"}`,
			},
		})
	})

	t.Run("validate", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name       string
			documented string
			plain      string
			variables  map[string]any
			wantErrs   int
		}{
			{
				name: "valid query with variable",
				documented: `
"operation description"
query Q(
	"identifier"
	$id: ID!
) {
	hello(id: $id)
}`,
				plain:     `query Q($id: ID!) { hello(id: $id) }`,
				variables: map[string]any{"id": "42"},
				wantErrs:  0,
			},
			{
				name: "invalid query with unknown field",
				documented: `
"bad"
query Q {
	unknownField
}`,
				plain:    `query Q { unknownField }`,
				wantErrs: 1,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				docErrs := schema.ValidateWithVariables(tt.documented, tt.variables)
				plainErrs := schema.ValidateWithVariables(tt.plain, tt.variables)
				if len(docErrs) != len(plainErrs) {
					t.Fatalf("parity mismatch: documented=%d errors, plain=%d errors", len(docErrs), len(plainErrs))
				}
				if tt.wantErrs > 0 {
					if len(docErrs) == 0 {
						t.Fatal("expected validation errors, got none")
					}
					if docErrs[0].Message != plainErrs[0].Message {
						t.Fatalf("error message mismatch: documented=%q plain=%q", docErrs[0].Message, plainErrs[0].Message)
					}
				}
			})
		}
	})
}

// https://github.com/graph-gophers/graphql-go/issues/763
type issue763ThingResolver interface {
	Alpha(ctx context.Context, args struct {
		Query *string
		Limit *int32
	}) (string, error)
	Beta(ctx context.Context, args struct{ Query *string }) (string, error)
}

type issue763ConcreteThingResolver struct{}

// sorts before Alpha, shifting method indices on the concrete type to reproduce #763
func (r *issue763ConcreteThingResolver) AaExtra() string {
	return ""
}

func (r *issue763ConcreteThingResolver) Alpha(_ context.Context, args struct {
	Query *string
	Limit *int32
},
) (string, error) {
	return "alpha", nil
}

func (r *issue763ConcreteThingResolver) Beta(_ context.Context, args struct{ Query *string }) (string, error) {
	return "beta", nil
}

type issueRootResolver763 struct{}

func (r *issueRootResolver763) Thing() (issue763ThingResolver, error) {
	return &issue763ConcreteThingResolver{}, nil
}

func TestInterfaceResolverMethodIndex(t *testing.T) {
	t.Parallel()

	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: graphql.MustParseSchema(`
			type Query { thing: Thing! }
			type Thing {
				alpha(query: String, limit: Int): String!
				beta(query: String): String!
			}
		`, &issueRootResolver763{}),
		Query:          `{ thing { beta(query: "test") } }`,
		ExpectedResult: `{"thing":{"beta":"beta"}}`,
	})
}

type issue763ListUnionNodeResolver interface {
	Label(ctx context.Context, args struct{ Query *string }) (string, error)
}

type issue763ListUnionConcreteNodeResolver struct{}

// sorts before Label, shifting method indices on the concrete type to reproduce #763
func (r *issue763ListUnionConcreteNodeResolver) AaExtra() string {
	return ""
}

func (r *issue763ListUnionConcreteNodeResolver) Label(_ context.Context, args struct{ Query *string }) (string, error) {
	return "label:" + *args.Query, nil
}

type issue763ListUnionSearchResultResolver struct{}

func (r *issue763ListUnionSearchResultResolver) ToNodeImpl() (issue763ListUnionNodeResolver, bool) {
	return &issue763ListUnionConcreteNodeResolver{}, true
}

type issue763ListUnionRootResolver struct{}

func (r *issue763ListUnionRootResolver) Search() ([]*issue763ListUnionSearchResultResolver, error) {
	return []*issue763ListUnionSearchResultResolver{{}}, nil
}

func TestIssue763InterfaceMethodIndexInListUnion(t *testing.T) {
	t.Parallel()

	gqltesting.RunTest(t, &gqltesting.Test{
		Schema: graphql.MustParseSchema(`
			type Query { search: [Search!]! }
			union Search = NodeImpl
			type NodeImpl {
				label(query: String): String!
			}
		`, &issue763ListUnionRootResolver{}),
		Query:          `{ search { ... on NodeImpl { label(query: "x") } } }`,
		ExpectedResult: `{"search":[{"label":"label:x"}]}`,
	})
}

type issue772ErrorRecordingTracer struct {
	mu       sync.Mutex
	fieldErr map[string]*gqlerrors.QueryError
}

func (t *issue772ErrorRecordingTracer) TraceQuery(ctx context.Context, queryString string, operationName string, variables map[string]any, varTypes map[string]*introspection.Type) (context.Context, func([]*gqlerrors.QueryError)) {
	return ctx, func([]*gqlerrors.QueryError) {}
}

func (t *issue772ErrorRecordingTracer) TraceField(ctx context.Context, label, typeName, fieldName string, trivial bool, args map[string]any) (context.Context, func(*gqlerrors.QueryError)) {
	return ctx, func(err *gqlerrors.QueryError) {
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.fieldErr == nil {
			t.fieldErr = make(map[string]*gqlerrors.QueryError)
		}
		t.fieldErr[typeName+"."+fieldName] = err
	}
}

// https://github.com/graph-gophers/graphql-go/issues/772
func TestIssue778TraceFieldReceivesResolverError(t *testing.T) {
	t.Parallel()

	rt := &issue772ErrorRecordingTracer{}
	schema := graphql.MustParseSchema(`
		schema {
			query: Query
		}

		type Query {
			FindDroid: Droid!
			FindHuman: String
		}
		type Droid {
			Name: String!
		}
	`, &findDroidOrHumanResolver{}, graphql.Tracer(rt))

	schema.Exec(context.Background(), `{ FindDroid { Name } FindHuman }`, "", nil)

	rt.mu.Lock()
	defer rt.mu.Unlock()

	if err := rt.fieldErr["Query.FindDroid"]; err == nil {
		t.Error("TraceField finish func for Query.FindDroid was called with a nil error, want the resolver's error")
	}
	if err := rt.fieldErr["Query.FindHuman"]; err != nil {
		t.Errorf("TraceField finish func for Query.FindHuman was called with error %v, want nil", err)
	}
}

func fragmentChainQuery(n int) string {
	var b strings.Builder
	b.WriteString("fragment f0 on Query { hello }\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "fragment f%d on Query { ...f%d ...f%d }\n", i, i-1, i-1)
	}
	fmt.Fprintf(&b, "query { ...f%d }", n)
	return b.String()
}

func TestFragmentExpansionLimit(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		schema { query: Query }
		type Query { hello: String! }
	`, &helloWorldResolver1{})

	t.Run("small chain succeeds", func(t *testing.T) {
		resp := schema.Exec(context.Background(), fragmentChainQuery(4), "", nil)
		if len(resp.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", resp.Errors)
		}
	})

	t.Run("custom limit", func(t *testing.T) {
		s := graphql.MustParseSchema(`schema { query: Query } type Query { hello: String! }`, &helloWorldResolver1{}, graphql.MaxSelections(10))
		resp := s.Exec(context.Background(), fragmentChainQuery(4), "", nil)
		if len(resp.Errors) != 1 || !errors.Is(resp.Errors[0], graphql.ErrTooManySelections) {
			t.Fatalf("expected a selection limit error, got: %v", resp.Errors)
		}
	})

	t.Run("non-positive limit uses the default", func(t *testing.T) {
		s := graphql.MustParseSchema(`schema { query: Query } type Query { hello: String! }`, &helloWorldResolver1{}, graphql.MaxSelections(-1))
		resp := s.Exec(context.Background(), fragmentChainQuery(17), "", nil)
		if len(resp.Errors) != 1 || !errors.Is(resp.Errors[0], graphql.ErrTooManySelections) {
			t.Fatalf("expected a selection limit error, got: %v", resp.Errors)
		}
	})

	t.Run("large limit allows bigger documents", func(t *testing.T) {
		s := graphql.MustParseSchema(`schema { query: Query } type Query { hello: String! }`, &helloWorldResolver1{}, graphql.MaxSelections(math.MaxInt))
		resp := s.Exec(context.Background(), fragmentChainQuery(17), "", nil)
		if len(resp.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", resp.Errors)
		}
	})

	t.Run("exponential chain is rejected", func(t *testing.T) {
		resp := schema.Exec(context.Background(), fragmentChainQuery(17), "", nil)
		if len(resp.Errors) != 1 || !errors.Is(resp.Errors[0], graphql.ErrTooManySelections) {
			t.Fatalf("expected a selection limit error, got: %v", resp.Errors)
		}
	})
}

type deepOutputResolver struct {
	payload string
}

func (r *deepOutputResolver) Node() *deepOutputResolver { return r }
func (r *deepOutputResolver) Next() *deepOutputResolver { return r }
func (r *deepOutputResolver) Payload() string           { return r.payload }

func TestDeepFragmentOutput(t *testing.T) {
	const fragments, levels = 6, 100
	payload := strings.Repeat("x<", 1<<15)
	schema := graphql.MustParseSchema(`
		type Query { node: Node! }
		type Node { next: Node! payload: String! }
	`, &deepOutputResolver{payload: payload})

	var query strings.Builder
	query.WriteString("query { node { ...f0 } }\n")
	for i := range fragments {
		fmt.Fprintf(&query, "fragment f%d on Node { ", i)
		query.WriteString(strings.Repeat("next { ", levels))
		if i+1 < fragments {
			fmt.Fprintf(&query, "...f%d ", i+1)
		} else {
			query.WriteString("payload ")
		}
		query.WriteString(strings.Repeat("} ", levels))
		query.WriteString("}\n")
	}

	response := schema.Exec(t.Context(), query.String(), "", nil)
	if len(response.Errors) != 0 {
		t.Fatalf("unexpected errors: %v", response.Errors)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"node":` + strings.Repeat(`{"next":`, fragments*levels) +
		`{"payload":` + string(encoded) + `}` + strings.Repeat("}", fragments*levels) + "}"
	if string(response.Data) != want {
		t.Fatal("incorrect nested response")
	}
}

type siblingDepRoot struct {
	bDone chan struct{}
	once  sync.Once
}

func (r *siblingDepRoot) A(ctx context.Context) *siblingDepChild {
	return &siblingDepChild{bDone: r.bDone}
}

func (r *siblingDepRoot) B(ctx context.Context) string {
	r.once.Do(func() {
		close(r.bDone)
	})
	return "b"
}

type siblingDepChild struct {
	bDone chan struct{}
}

func (c *siblingDepChild) Wait(ctx context.Context) string {
	select {
	case <-c.bDone:
		return "ok"
	case <-ctx.Done():
		return "cancelled"
	}
}

func TestExecSelectionsSiblingDependency(t *testing.T) {
	t.Parallel()

	resolver := &siblingDepRoot{
		bDone: make(chan struct{}),
	}
	schema := graphql.MustParseSchema(`
		schema { query: Query }
		type Query { a: Child! b: String! }
		type Child { wait: String! }
	`, resolver, graphql.MaxParallelism(2))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	done := make(chan *graphql.Response, 1)
	go func() {
		done <- schema.Exec(ctx, `query { a { wait } b }`, "", nil)
	}()

	select {
	case resp := <-done:
		if len(resp.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", resp.Errors)
		}
	case <-ctx.Done():
		t.Fatal("deadlock: sibling resolver b was not scheduled while child resolver a.wait waited")
	}
}

type emptyDescResolver struct{}

func (r *emptyDescResolver) SomeField(args struct{ SomeArg *string }) *string {
	return nil
}

func TestEmptyDescriptionPreserved(t *testing.T) {
	sdl := `
		"""
		"""
		type Query {
			"""
			"""
			someField(
				"""
				"""
				someArg: String
			): String
		}

		"""
		"""
		enum SomeEnum {
			"""
			"""
			SOME_VALUE
		}
	`
	schema := graphql.MustParseSchema(sdl, &emptyDescResolver{}, graphql.UseStringDescriptions())

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema,
			Query: `{
				__type(name: "Query") {
					description
					fields {
						name
						description
						args {
							name
							description
						}
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"description": "",
					"fields": [
						{
							"name": "someField",
							"description": "",
							"args": [
								{
									"name": "someArg",
									"description": ""
								}
							]
						}
					]
				}
			}`,
		},
		{
			Schema: schema,
			Query: `{
				__type(name: "SomeEnum") {
					description
					enumValues {
						name
						description
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"description": "",
					"enumValues": [
						{
							"name": "SOME_VALUE",
							"description": ""
						}
					]
				}
			}`,
		},
	})
}

type arrayListResolver struct{}

func (r *arrayListResolver) Items() [3]string {
	return [3]string{"foo", "bar", "baz"}
}

func TestArrayAsGraphQLListValue(t *testing.T) {
	t.Parallel()

	schema, err := graphql.ParseSchema(`
		schema {
			query: Query
		}
		type Query {
			items: [String!]!
		}
	`, &arrayListResolver{})
	if err != nil {
		t.Fatalf("ParseSchema should accept array return type for list field, but got error: %s", err)
	}

	resp := schema.Exec(context.Background(), `{ items }`, "", nil)
	if len(resp.Errors) > 0 {
		t.Fatalf("unexpected query errors: %v", resp.Errors)
	}

	var got struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(resp.Data, &got); err != nil {
		t.Fatalf("failed to unmarshal response: %s", err)
	}

	want := []string{"foo", "bar", "baz"}
	if len(got.Items) != len(want) {
		t.Fatalf("got %d items, want %d", len(got.Items), len(want))
	}
	for i := range want {
		if got.Items[i] != want[i] {
			t.Errorf("items[%d] = %q, want %q", i, got.Items[i], want[i])
		}
	}
}

type invalidEnumValueResolver struct{}

func (r *invalidEnumValueResolver) Color() string {
	return "YELLOW"
}

func TestEnumCompletionErrorIncludesLocation(t *testing.T) {
	schema := graphql.MustParseSchema(`
		schema {
			query: Query
		}
		type Query {
			color: Color!
		}
		enum Color {
			RED
			GREEN
			BLUE
		}
	`, &invalidEnumValueResolver{})

	tests := []struct {
		name     string
		query    string
		location gqlerrors.Location
	}{
		{"unaliased", `{ color }`, gqlerrors.Location{Line: 1, Column: 3}},
		{"aliased", `{ display: color }`, gqlerrors.Location{Line: 1, Column: 3}},
		{"alias on separate line", "{\n  display:\n    color\n}", gqlerrors.Location{Line: 2, Column: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := schema.Exec(context.Background(), tt.query, "", nil)
			if len(resp.Errors) != 1 {
				t.Fatalf("expected one error for the invalid enum value, got %v", resp.Errors)
			}
			err := resp.Errors[0]
			if err.Message != "Invalid value YELLOW.\nExpected type Color, found YELLOW." {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(err.Locations) != 1 || err.Locations[0] != tt.location {
				t.Errorf("got locations %v, want [%v]", err.Locations, tt.location)
			}
		})
	}
}

func TestDefaultValueValidation(t *testing.T) {
	tests := []struct {
		name    string
		sdl     string
		wantErr bool
	}{
		{
			name: "null default for non-null field argument",
			sdl: `
			type Query {
				f1(arg1: Int! = null): Int!
			}
			`,
			wantErr: true,
		},
		{
			name: "null in non-null list element for input object field",
			sdl: `
			input InputObj {
				arg1: [String!] = [null]
			}
			type Query {
				f1(input: InputObj): Int
			}
			`,
			wantErr: true,
		},
		{
			name: "invalid enum default value for directive argument",
			sdl: `
			enum Language {
				EN
				JA
			}
			directive @localize(lang: Language = ZH) on FIELD
			type Query {
				f1: Int
			}
			`,
			wantErr: true,
		},
		{
			name: "valid default values should not error",
			sdl: `
			type Query {
				f1(arg1: Int = 42): Int
				f2(arg1: String = "hello"): String
			}
			`,
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := graphql.ParseSchema(tt.sdl, nil)
			if tt.wantErr && err == nil {
				t.Fatal("expected an error for invalid default value, but got none")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %s", err)
			}
		})
	}
}

type inputWithTag struct {
	ItemIdentifier string `graphql:"itemID"`
}

type inputTagResolver struct{}

func (r *inputTagResolver) SetActive(args struct{ Input inputWithTag }) string {
	return args.Input.ItemIdentifier
}

type EmbeddedInputTag struct {
	Value string `graphql:"promoted"`
}

type inputTagCases struct {
	ItemID   string
	Tagged   string `graphql:"itemID"`
	Fallback string
	Default  string `graphql:"defaultName"`
	EmbeddedInputTag
}

type inputTagCasesResolver struct{}

func (*inputTagCasesResolver) Check(args struct {
	Renamed inputTagCases `graphql:"input"`
},
) string {
	return strings.Join([]string{args.Renamed.ItemID, args.Renamed.Tagged, args.Renamed.Fallback, args.Renamed.Default, args.Renamed.Value}, "|")
}

type duplicateInputTagResolver struct{}

func (*duplicateInputTagResolver) Check(args struct {
	Input struct {
		First  string `graphql:"value"`
		Second string `graphql:"value"`
	}
},
) string {
	return ""
}

type pointerEmbeddedInputTagResolver struct{}

func (*pointerEmbeddedInputTagResolver) Check(args struct {
	Input struct{ *EmbeddedInputTag }
},
) string {
	return ""
}

func TestGraphqlTagOnInputField(t *testing.T) {
	t.Parallel()

	const casesSchema = `
		type Query { check(input: Input!): String! }
		input Input {
			itemID: String!
			fallback: String!
			defaultName: String = "default"
			promoted: String!
		}
	`
	tests := []struct {
		name, sdl, query, result, wantErr string
		resolver                          any
		variables                         map[string]any
	}{
		{
			name:     "input field",
			sdl:      `type Query { setActive(input: Input!): String! } input Input { itemID: String! }`,
			resolver: &inputTagResolver{},
			query:    `{ setActive(input: { itemID: "abc123" }) }`,
			result:   `{"setActive":"abc123"}`,
		},
		{
			name:     "tag precedence and default",
			sdl:      casesSchema,
			resolver: &inputTagCasesResolver{},
			query:    `{ check(input: {itemID: "tagged", fallback: "plain", promoted: "embedded"}) }`,
			result:   `{"check":"|tagged|plain|default|embedded"}`,
		},
		{
			name:     "variables",
			sdl:      casesSchema,
			resolver: &inputTagCasesResolver{},
			query:    `query($input: Input!) { check(input: $input) }`,
			variables: map[string]any{"input": map[string]any{
				"itemID": "variable", "fallback": "plain", "defaultName": "custom", "promoted": "embedded",
			}},
			result: `{"check":"|variable|plain|custom|embedded"}`,
		},
		{
			name:     "duplicate tags",
			sdl:      `type Query { check(input: Input!): String! } input Input { value: String! }`,
			resolver: &duplicateInputTagResolver{},
			wantErr:  `multiple fields with graphql tag "value"`,
		},
		{
			name:     "embedded pointer",
			sdl:      `type Query { check(input: Input!): String! } input Input { promoted: String! }`,
			resolver: &pointerEmbeddedInputTagResolver{},
			wantErr:  `is embedded through a pointer`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			schema, err := graphql.ParseSchema(tt.sdl, tt.resolver)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected schema error: %v", err)
			}
			gqltesting.RunTest(t, &gqltesting.Test{
				Schema:         schema,
				Query:          tt.query,
				Variables:      tt.variables,
				ExpectedResult: tt.result,
			})
		})
	}
}

type repeatableTestResolver struct{}

func (r *repeatableTestResolver) Hello() string {
	return "world"
}

func TestDirectiveIsRepeatableIntrospection(t *testing.T) {
	t.Parallel()

	// The __Directive introspection type should expose an isRepeatable field
	// so that clients can discover whether a directive may be applied multiple
	// times at the same location.

	sdl := `
		schema {
			query: Query
		}

		directive @myRepeatable repeatable on FIELD
		directive @myNonRepeatable on FIELD

		type Query {
			hello: String!
		}
	`

	schema := graphql.MustParseSchema(sdl, &repeatableTestResolver{})

	t.Run("__Directive type has isRepeatable field", func(t *testing.T) {
		gqltesting.RunTest(t, &gqltesting.Test{
			Schema: schema,
			Query: `
				{
					__type(name: "__Directive") {
						fields {
							name
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__type": {
						"fields": [
							{ "name": "name" },
							{ "name": "description" },
							{ "name": "isRepeatable" },
							{ "name": "locations" },
							{ "name": "args" }
						]
					}
				}
			`,
		})
	})

	t.Run("directives report isRepeatable via introspection", func(t *testing.T) {
		gqltesting.RunTest(t, &gqltesting.Test{
			Schema: schema,
			Query: `
				{
					__schema {
						directives {
							name
							isRepeatable
						}
					}
				}
			`,
			ExpectedResult: `
				{
					"__schema": {
						"directives": [
							{ "name": "deprecated", "isRepeatable": false },
							{ "name": "include", "isRepeatable": false },
							{ "name": "myNonRepeatable", "isRepeatable": false },
							{ "name": "myRepeatable", "isRepeatable": true },
							{ "name": "oneOf", "isRepeatable": false },
							{ "name": "skip", "isRepeatable": false },
							{ "name": "specifiedBy", "isRepeatable": false }
						]
					}
				}
			`,
		})
	})
}

func TestRootOperations_mustBeDifferentTypes(t *testing.T) {
	type args struct {
		Schema string
	}
	type want struct {
		Error string
	}
	tests := map[string]struct {
		Args args
		Want want
	}{
		"Same type for query and subscription": {
			Args: args{
				Schema: `
					type SomeObject {
						field: String
					}

					type UniqueObject {
						field: String
					}

					schema {
						query: SomeObject
						mutation: UniqueObject
						subscription: SomeObject
					}
				`,
			},
			Want: want{Error: `root operation types query and subscription must be different, both are set to "SomeObject"`},
		},
		"Same type for all root types": {
			Args: args{
				Schema: `
					type SomeObject {
						field: String
					}

					schema {
						query: SomeObject
						mutation: SomeObject
						subscription: SomeObject
					}
				`,
			},
			Want: want{Error: `query, mutation, and subscription root types must all be different types if provided, all are set to "SomeObject"`},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := graphql.ParseSchema(tt.Args.Schema, nil)
			if err == nil {
				t.Fatalf("expected error %q but got none; schema with reused root types should be rejected", tt.Want.Error)
			}
			if err.Error() != tt.Want.Error {
				t.Fatalf("got:  %v, want: %s", err.Error(), tt.Want.Error)
			}
		})
	}
}

type scalarVariableResolver struct {
	calls atomic.Int32
}

func (r *scalarVariableResolver) Side() string {
	r.calls.Add(1)
	return "side"
}

func (r *scalarVariableResolver) Int(args struct{ Value *int32 }) *int32 {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) NullInt(args struct{ Value graphql.NullInt }) *int32 {
	r.calls.Add(1)
	return args.Value.Value
}

func (r *scalarVariableResolver) Float(args struct{ Value *float64 }) *float64 {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) String(args struct{ Value *string }) *string {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) Boolean(args struct{ Value *bool }) *bool {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) ID(args struct{ Value *graphql.ID }) *graphql.ID {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) List(args struct{ Value []int32 }) []int32 {
	r.calls.Add(1)
	return args.Value
}

func (r *scalarVariableResolver) Object(args struct{ Value struct{ Values []int32 } }) []int32 {
	r.calls.Add(1)
	return args.Value.Values
}

func TestVariableCoercion_BuiltInScalars(t *testing.T) {
	r := &scalarVariableResolver{}
	q := `
	type Query {
		side: String!
		int(value: Int): Int
		nullInt(value: Int): Int
		float(value: Float): Float
		string(value: String): String
		boolean(value: Boolean): Boolean
		id(value: ID): ID
		list(value: [Int!]!): [Int!]!
		object(value: Input!): [Int!]!
	}
	input Input { values: [Int!]! }
	`
	schema := graphql.MustParseSchema(q, r)
	const (
		intQuery     = `query($v: Int) { side int(value: $v) }`
		nullIntQuery = `query($v: Int) { side nullInt(value: $v) }`
		floatQuery   = `query($v: Float) { side float(value: $v) }`
		stringQuery  = `query($v: String) { side string(value: $v) }`
		booleanQuery = `query($v: Boolean) { side boolean(value: $v) }`
		idQuery      = `query($v: ID) { side id(value: $v) }`
		listQuery    = `query($v: [Int!]!) { side list(value: $v) }`
		objectQuery  = `query($v: Input!) { side object(value: $v) }`
	)
	variableError := func(message string) []*gqlerrors.QueryError {
		return []*gqlerrors.QueryError{{
			Message:   message,
			Locations: []gqlerrors.Location{{Line: 1, Column: 7}},
			Rule:      "VariablesOfCorrectType",
		}}
	}

	t.Run("invalid", func(t *testing.T) {
		r.calls.Store(0)
		gqltesting.RunTests(t, []*gqltesting.Test{
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": "1"},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Int\", found string."),
			},
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": 1.5},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Int\", found float64."),
			},
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": int64(math.MaxInt32) + 1},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Int\", found int64."),
			},
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": math.NaN()},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Int\", found float64."),
			},
			{
				Schema: schema, Query: floatQuery, Variables: map[string]any{"v": "1"},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Float\", found string."),
			},
			{
				Schema: schema, Query: floatQuery, Variables: map[string]any{"v": math.Inf(-1)},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Float\", found float64."),
			},
			{
				Schema: schema, Query: floatQuery, Variables: map[string]any{"v": math.NaN()},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Float\", found float64."),
			},
			{
				Schema: schema, Query: stringQuery, Variables: map[string]any{"v": 65},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"String\", found int."),
			},
			{
				Schema: schema, Query: booleanQuery, Variables: map[string]any{"v": "true"},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Boolean\", found string."),
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": true},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"ID\", found bool."),
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": 1.5},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"ID\", found float64."),
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": math.Inf(1)},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"ID\", found float64."),
			},
			{
				Schema: schema, Query: listQuery, Variables: map[string]any{"v": []any{1, "bad"}},
				ExpectedErrors: variableError("Variable \"v\" has invalid value at \"v[1]\".\nExpected type \"Int\", found string."),
			},
			{
				Schema: schema, Query: listQuery, Variables: map[string]any{"v": []any{nil}},
				ExpectedErrors: variableError("Variable \"v\" has invalid value null at \"v[0]\".\nExpected type \"Int!\", found null."),
			},
			{
				Schema: schema, Query: listQuery, Variables: map[string]any{"v": "bad"},
				ExpectedErrors: variableError("Variable \"v\" has invalid value.\nExpected type \"Int\", found string."),
			},
			{
				Schema: schema, Query: objectQuery, Variables: map[string]any{"v": map[string]any{"values": []any{1, "bad"}}},
				ExpectedErrors: variableError("Variable \"v\" has invalid value at \"v.values[1]\".\nExpected type \"Int\", found string."),
			},
		})
		if calls := r.calls.Load(); calls != 0 {
			t.Fatalf("expected no resolver calls, got %d", calls)
		}
	})

	t.Run("valid", func(t *testing.T) {
		gqltesting.RunTests(t, []*gqltesting.Test{
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": int64(math.MinInt32)},
				ExpectedResult: `{"side":"side","int":-2147483648}`,
			},
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": float64(42)},
				ExpectedResult: `{"side":"side","int":42}`,
			},
			{
				Schema: schema, Query: nullIntQuery, Variables: map[string]any{"v": 42},
				ExpectedResult: `{"side":"side","nullInt":42}`,
			},
			{
				Schema: schema, Query: nullIntQuery, Variables: map[string]any{"v": int64(42)},
				ExpectedResult: `{"side":"side","nullInt":42}`,
			},
			{
				Schema: schema, Query: floatQuery, Variables: map[string]any{"v": 42},
				ExpectedResult: `{"side":"side","float":42}`,
			},
			{
				Schema: schema, Query: floatQuery, Variables: map[string]any{"v": 1.5},
				ExpectedResult: `{"side":"side","float":1.5}`,
			},
			{
				Schema: schema, Query: stringQuery, Variables: map[string]any{"v": "hello"},
				ExpectedResult: `{"side":"side","string":"hello"}`,
			},
			{
				Schema: schema, Query: booleanQuery, Variables: map[string]any{"v": true},
				ExpectedResult: `{"side":"side","boolean":true}`,
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": "abc"},
				ExpectedResult: `{"side":"side","id":"abc"}`,
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": float64(42)},
				ExpectedResult: `{"side":"side","id":"42"}`,
			},
			{
				Schema: schema, Query: idQuery, Variables: map[string]any{"v": int64(2147483648)},
				ExpectedResult: `{"side":"side","id":"2147483648"}`,
			},
			{
				Schema: schema, Query: intQuery, Variables: map[string]any{"v": nil},
				ExpectedResult: `{"side":"side","int":null}`,
			},
			{
				Schema: schema, Query: nullIntQuery, Variables: map[string]any{"v": nil},
				ExpectedResult: `{"side":"side","nullInt":null}`,
			},
			{
				Schema: schema, Query: listQuery, Variables: map[string]any{"v": []any{float64(1), int32(2)}},
				ExpectedResult: `{"side":"side","list":[1,2]}`,
			},
			{
				Schema: schema, Query: listQuery, Variables: map[string]any{"v": float64(42)},
				ExpectedResult: `{"side":"side","list":[42]}`,
			},
			{
				Schema: schema, Query: objectQuery, Variables: map[string]any{"v": map[string]any{"values": float64(42)}},
				ExpectedResult: `{"side":"side","object":[42]}`,
			},
		})
	})
}

func TestVariableCoercion_SelectedOperation(t *testing.T) {
	r := &scalarVariableResolver{}
	sdl := `type Query { int(value: Int): Int, string(value: String): String }`
	schema := graphql.MustParseSchema(sdl, r)
	query := `query Number($v: Int) { int(value: $v) }
		query Text($v: String) { string(value: $v) }`

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema, Query: query, OperationName: "Number",
			Variables: map[string]any{"v": 42}, ExpectedResult: `{"int":42}`,
		},
		{
			Schema: schema, Query: query, OperationName: "Text",
			Variables: map[string]any{"v": "ok"}, ExpectedResult: `{"string":"ok"}`,
		},
		{
			Schema: schema, Query: query, OperationName: "Number",
			Variables: map[string]any{"v": "bad"},
			ExpectedErrors: []*gqlerrors.QueryError{{
				Message:   "Variable \"v\" has invalid value.\nExpected type \"Int\", found string.",
				Locations: []gqlerrors.Location{{Line: 1, Column: 14}},
				Rule:      "VariablesOfCorrectType",
			}},
		},
	})
	if calls := r.calls.Load(); calls != 2 {
		t.Fatalf("expected two resolver calls for valid operations, got %d", calls)
	}
}

func TestVariableCoercion_ScalarErrorLimit(t *testing.T) {
	r := &scalarVariableResolver{}
	schema := graphql.MustParseSchema(`type Query { list(value: [Int!]!): [Int!]! }`, r)
	values := make([]any, 21)
	for i := range values {
		values[i] = "invalid"
	}
	expectedErrors := make([]*gqlerrors.QueryError, 0, 21)
	for i := range 20 {
		expectedErrors = append(expectedErrors, &gqlerrors.QueryError{
			Message:   fmt.Sprintf("Variable \"v\" has invalid value at \"v[%d]\".\nExpected type \"Int\", found string.", i),
			Locations: []gqlerrors.Location{{Line: 1, Column: 7}},
			Rule:      "VariablesOfCorrectType",
		})
	}
	expectedErrors = append(expectedErrors, &gqlerrors.QueryError{
		Message:   "Too many validation errors, error limit reached. Validation aborted.",
		Locations: []gqlerrors.Location{{Line: 1, Column: 7}},
		Rule:      "MaxVariableValidationErrors",
	})
	gqltesting.RunTest(t, &gqltesting.Test{
		Schema:         schema,
		Query:          `query($v: [Int!]!) { list(value: $v) }`,
		Variables:      map[string]any{"v": values},
		ExpectedErrors: expectedErrors,
	})
	if calls := r.calls.Load(); calls != 0 {
		t.Fatalf("expected no resolver calls, got %d", calls)
	}
}

type interfaceInheritanceIntrospectionObj struct {
	A string
	B string
}

type interfaceInheritanceIntrospectionResolver struct{}

func (r *interfaceInheritanceIntrospectionResolver) Obj() *interfaceInheritanceIntrospectionObj {
	return &interfaceInheritanceIntrospectionObj{A: "hello", B: "world"}
}

func TestInterfaceInheritanceIntrospection(t *testing.T) {
	schema := graphql.MustParseSchema(`
		interface InterfaceA {
			a: String!
		}
		interface InterfaceB implements InterfaceA {
			a: String!
			b: String!
		}
		type Obj implements InterfaceB & InterfaceA {
			a: String!
			b: String!
		}
		type Query {
			obj: Obj
		}
	`, &interfaceInheritanceIntrospectionResolver{}, graphql.UseFieldResolvers())

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			Schema: schema,
			Query: `{
				__type(name: "InterfaceB") {
					kind
					interfaces {
						name
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"kind": "INTERFACE",
					"interfaces": [{"name": "InterfaceA"}]
				}
			}`,
		},
		{
			Schema: schema,
			Query: `{
				__type(name: "InterfaceA") {
					kind
					interfaces {
						name
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"kind": "INTERFACE",
					"interfaces": []
				}
			}`,
		},
		{
			Schema: schema,
			Query: `{
				__type(name: "Obj") {
					kind
					interfaces {
						name
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"kind": "OBJECT",
					"interfaces": [{"name": "InterfaceB"}, {"name": "InterfaceA"}]
				}
			}`,
		},
		{
			Schema: schema,
			Query: `{
				__type(name: "String") {
					kind
					interfaces {
						name
					}
				}
			}`,
			ExpectedResult: `{
				"__type": {
					"kind": "SCALAR",
					"interfaces": null
				}
			}`,
		},
	})
}

func TestToJSON_IncludesSpecifiedByURL(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		schema {
			query: Query
		}
		type Query {
			hello: String
		}
		scalar UUID @specifiedBy(
			url: "https://tools.ietf.org/html/rfc4122"
		)
	`, nil)

	j, err := schema.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON failed: %s", err)
	}

	// Parse the ToJSON output and verify that the UUID scalar type has the
	// specifiedByURL field populated with the URL from the @specifiedBy directive.
	var result struct {
		Schema struct {
			Types []struct {
				Kind           string  `json:"kind"`
				Name           string  `json:"name"`
				SpecifiedByURL *string `json:"specifiedByURL"`
			} `json:"types"`
		} `json:"__schema"`
	}
	if err := json.Unmarshal(j, &result); err != nil {
		t.Fatalf("failed to unmarshal ToJSON output: %s", err)
	}

	for _, typ := range result.Schema.Types {
		if typ.Name == "UUID" {
			if typ.SpecifiedByURL == nil {
				t.Fatal("specifiedByURL is nil for UUID scalar in ToJSON output, expected \"https://tools.ietf.org/html/rfc4122\"")
			}
			if *typ.SpecifiedByURL != "https://tools.ietf.org/html/rfc4122" {
				t.Fatalf("specifiedByURL = %q, want %q", *typ.SpecifiedByURL, "https://tools.ietf.org/html/rfc4122")
			}
			return
		}
	}
	t.Fatal("UUID scalar type not found in ToJSON output")
}

type testFaultyScalar struct{}

func (testFaultyScalar) ImplementsGraphQLType(name string) bool {
	return name == "FaultyScalar"
}

func (f *testFaultyScalar) UnmarshalGraphQL(input any) error {
	return &testFaultyScalarError{
		message: "FaultyScalarErrorMessage",
		code:    "FaultyScalarErrorExtensionCode",
	}
}

type testFaultyScalarError struct {
	message string
	code    string
}

func (e *testFaultyScalarError) Error() string {
	return e.message
}

func (e *testFaultyScalarError) Extensions() map[string]any {
	return map[string]any{"code": e.code}
}

type testFaultyScalarInput struct {
	Scalar testFaultyScalar
}

type testFaultyScalarResolver struct{}

func (r *testFaultyScalarResolver) Field(args struct{ Input testFaultyScalar }) string {
	return "ok"
}

func (r *testFaultyScalarResolver) Nested(args struct{ Input testFaultyScalarInput }) string {
	return "ok"
}

func TestFaultyScalarErrorExtensionsPropagation(t *testing.T) {
	schema := graphql.MustParseSchema(`
		scalar FaultyScalar

		input FaultyScalarInput {
			scalar: FaultyScalar!
		}

		schema {
			query: Query
		}

		type Query {
			field(input: FaultyScalar!): String!
			nested(input: FaultyScalarInput!): String!
		}
	`, &testFaultyScalarResolver{})

	tests := []struct {
		name    string
		query   string
		vars    map[string]any
		wantMsg string
	}{
		{
			name:    "direct argument",
			query:   `query ($input: FaultyScalar!) { field(input: $input) }`,
			vars:    map[string]any{"input": "some value"},
			wantMsg: `"input" of type "FaultyScalar!": FaultyScalarErrorMessage`,
		},
		{
			name:    "nested input object",
			query:   `query ($input: FaultyScalarInput!) { nested(input: $input) }`,
			vars:    map[string]any{"input": map[string]any{"scalar": "some value"}},
			wantMsg: `"input" of type "FaultyScalarInput!": "scalar" of type "FaultyScalar!": FaultyScalarErrorMessage`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := schema.Exec(context.Background(), tt.query, "", tt.vars)

			if len(result.Errors) == 0 {
				t.Fatal("expected errors from faulty scalar, got none")
			}

			err := result.Errors[0]
			if err.Message != tt.wantMsg {
				t.Fatalf("expected error message %q, got %q", tt.wantMsg, err.Message)
			}

			if err.Extensions == nil {
				t.Fatal("expected error extensions to be preserved from custom scalar error, got nil")
			}

			code, ok := err.Extensions["code"]
			if !ok || code != "FaultyScalarErrorExtensionCode" {
				t.Fatalf("expected extension code %q, got %v", "FaultyScalarErrorExtensionCode", code)
			}
		})
	}
}
