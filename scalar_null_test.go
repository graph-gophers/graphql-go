package graphql_test

import (
	"encoding/json"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"
	gqlerrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/gqltesting"
)

// marshalsToNullScalar is a custom scalar that serializes to JSON null when null is set,
// even though the resolver returned a non-nil Go value.
type marshalsToNullScalar struct {
	null bool
}

func (marshalsToNullScalar) ImplementsGraphQLType(name string) bool { return name == "NullScalar" }
func (marshalsToNullScalar) UnmarshalGraphQL(input any) error       { return nil }
func (s marshalsToNullScalar) MarshalJSON() ([]byte, error) {
	if s.null {
		return []byte("null"), nil
	}
	return []byte(`"value"`), nil
}

// paddedNullMarshalingScalar is a custom scalar whose MarshalJSON returns null surrounded by whitespace.
type paddedNullMarshalingScalar struct{}

func (paddedNullMarshalingScalar) ImplementsGraphQLType(name string) bool {
	return name == "PaddedNullScalar"
}
func (paddedNullMarshalingScalar) UnmarshalGraphQL(input any) error { return nil }
func (paddedNullMarshalingScalar) MarshalJSON() ([]byte, error)     { return []byte(" null \n"), nil }

// nullMarshalingMapScalar is a custom scalar without MarshalJSON that serializes to
// JSON null when the map is nil.
type nullMarshalingMapScalar map[string]any

func (nullMarshalingMapScalar) ImplementsGraphQLType(name string) bool { return name == "MapScalar" }
func (nullMarshalingMapScalar) UnmarshalGraphQL(input any) error       { return nil }

type nullMarshalingWrapper struct{}

func (*nullMarshalingWrapper) Name() string { return "wrapper" }
func (*nullMarshalingWrapper) Value() marshalsToNullScalar {
	return marshalsToNullScalar{null: true}
}
func (*nullMarshalingWrapper) Optional() *marshalsToNullScalar {
	return &marshalsToNullScalar{null: true}
}
func (*nullMarshalingWrapper) Values() []marshalsToNullScalar {
	return []marshalsToNullScalar{{null: true}, {null: true}}
}

type nullMarshalingResolver struct{}

func (*nullMarshalingResolver) Name() string { return "query" }
func (*nullMarshalingResolver) Value() marshalsToNullScalar {
	return marshalsToNullScalar{null: true}
}
func (*nullMarshalingResolver) Defined() marshalsToNullScalar { return marshalsToNullScalar{} }
func (*nullMarshalingResolver) Optional() *marshalsToNullScalar {
	return &marshalsToNullScalar{null: true}
}
func (*nullMarshalingResolver) Values() []marshalsToNullScalar {
	return []marshalsToNullScalar{{null: true}, {null: true}}
}
func (*nullMarshalingResolver) OptionalValues() *[]*marshalsToNullScalar {
	return &[]*marshalsToNullScalar{{null: true}, {null: true}}
}
func (*nullMarshalingResolver) NestedValues() [][]marshalsToNullScalar {
	return [][]marshalsToNullScalar{{{null: true}}}
}
func (*nullMarshalingResolver) Wrapper() *nullMarshalingWrapper {
	return &nullMarshalingWrapper{}
}
func (*nullMarshalingResolver) Wrappers() []*nullMarshalingWrapper {
	return []*nullMarshalingWrapper{{}, {}}
}
func (*nullMarshalingResolver) Padded() paddedNullMarshalingScalar {
	return paddedNullMarshalingScalar{}
}
func (*nullMarshalingResolver) EmptyMap() nullMarshalingMapScalar { return nil }

func nullScalarError(path ...any) *gqlerrors.QueryError {
	return &gqlerrors.QueryError{
		Message: `graphql: got nil for non-null "NullScalar"`,
		Path:    path,
	}
}

func TestScalarMarshalingToNullOnNonNullType(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		scalar NullScalar
		scalar PaddedNullScalar
		scalar MapScalar

		type Wrapper {
			name: String!
			value: NullScalar!
			optional: NullScalar
			values: [NullScalar!]!
		}

		type Query {
			name: String!
			value: NullScalar!
			defined: NullScalar!
			optional: NullScalar
			values: [NullScalar!]!
			optionalValues: [NullScalar]
			nestedValues: [[NullScalar!]!]!
			wrapper: Wrapper
			wrappers: [Wrapper!]!
			padded: PaddedNullScalar!
			emptyMap: MapScalar!
		}
	`, &nullMarshalingResolver{})

	gqltesting.RunTests(t, []*gqltesting.Test{
		{
			// A non-null field that serializes to null is an error, and the null is
			// propagated all the way up to the root.
			Schema:         schema,
			Query:          `{ name value }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("value"),
			},
		},
		{
			// The parent of a non-null field that serializes to null resolves to null.
			Schema:         schema,
			Query:          `{ name wrapper { name value } }`,
			ExpectedResult: `{ "name": "query", "wrapper": null }`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("wrapper", "value"),
			},
		},
		{
			// Every null element of a non-null list is an error, and the whole list
			// resolves to null.
			Schema:         schema,
			Query:          `{ name values }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("values", 0),
				nullScalarError("values", 1),
			},
		},
		{
			Schema:         schema,
			Query:          `{ name wrapper { name values } }`,
			ExpectedResult: `{ "name": "query", "wrapper": null }`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("wrapper", "values", 0),
				nullScalarError("wrapper", "values", 1),
			},
		},
		{
			Schema:         schema,
			Query:          `{ name nestedValues }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("nestedValues", 0, 0),
			},
		},
		{
			// A non-null object in a non-null list that contains a non-null field
			// serializing to null makes the whole list resolve to null.
			Schema:         schema,
			Query:          `{ name wrappers { name value } }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				nullScalarError("wrappers", 0, "value"),
				nullScalarError("wrappers", 1, "value"),
			},
		},
		{
			// Null surrounded by whitespace is null too.
			Schema:         schema,
			Query:          `{ name padded }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `graphql: got nil for non-null "PaddedNullScalar"`,
					Path:    []any{"padded"},
				},
			},
		},
		{
			// A scalar without MarshalJSON that json.Marshal encodes as null.
			Schema:         schema,
			Query:          `{ name emptyMap }`,
			ExpectedResult: `null`,
			ExpectedErrors: []*gqlerrors.QueryError{
				{
					Message: `graphql: got nil for non-null "MapScalar"`,
					Path:    []any{"emptyMap"},
				},
			},
		},
		{
			// Nullable positions can hold null without an error.
			Schema: schema,
			Query:  `{ name defined optional optionalValues wrapper { name optional } }`,
			ExpectedResult: `
				{
					"name": "query",
					"defined": "value",
					"optional": null,
					"optionalValues": [null, null],
					"wrapper": { "name": "wrapper", "optional": null }
				}
			`,
		},
	})
}

type nullMarshalingEvent struct {
	null bool
}

func (e *nullMarshalingEvent) Name() string {
	return "event"
}

func (e *nullMarshalingEvent) Value() marshalsToNullScalar {
	return marshalsToNullScalar{null: e.null}
}

type nullMarshalingSubscription struct{}

func (*nullMarshalingSubscription) Name() string { return "query" }

func (*nullMarshalingSubscription) Event() <-chan *nullMarshalingEvent {
	c := make(chan *nullMarshalingEvent, 2)
	c <- &nullMarshalingEvent{}
	c <- &nullMarshalingEvent{null: true}
	close(c)
	return c
}

func TestScalarMarshalingToNullOnNonNullTypeInSubscription(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		scalar NullScalar

		schema {
			query: Query
			subscription: Subscription
		}

		type Query {
			name: String!
		}

		type Subscription {
			event: Event!
		}

		type Event {
			name: String!
			value: NullScalar!
		}
	`, &nullMarshalingSubscription{})

	gqltesting.RunSubscribes(t, []*gqltesting.TestSubscription{
		{
			Name:   "non-null scalar marshaling to null",
			Schema: schema,
			Query: `
				subscription {
					event {
						name
						value
					}
				}
			`,
			ExpectedResults: []gqltesting.TestResponse{
				{
					Data: json.RawMessage(`
						{
							"event": {
								"name": "event",
								"value": "value"
							}
						}
					`),
				},
				{
					// The null propagates all the way up because value is non-null.
					Data: json.RawMessage(`null`),
					Errors: []*gqlerrors.QueryError{
						gqlerrors.Errorf(`graphql: got nil for non-null "NullScalar"`),
					},
				},
			},
		},
	})
}
