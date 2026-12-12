package validation_test

import (
	"slices"
	"testing"

	"github.com/graph-gophers/graphql-go/internal/query"
	"github.com/graph-gophers/graphql-go/internal/schema"
	"github.com/graph-gophers/graphql-go/internal/validation"
)

// metaFieldsSDL names the query root type explicitly to make sure the meta-fields are looked up
// through the root operation types and not by the name of the type.
const metaFieldsSDL = `
	schema {
		query: RootQuery
		mutation: Mutation
		subscription: Subscription
	}

	type RootQuery {
		human: Human
		character: Character
		search: SearchResult
	}

	type Mutation {
		noop: Boolean
	}

	type Subscription {
		ping: String
	}

	interface Character {
		name: String
	}

	union SearchResult = Human

	type Human {
		name: String
	}
`

func TestIntrospectionRootFieldsOnlyOnQueryRootType(t *testing.T) {
	tests := []struct {
		name   string
		schema string
		query  string
		want   []string // FieldsOnCorrectTypeRule messages, nil if the query is valid
	}{
		{
			name:  "__schema on query root",
			query: `{ __schema { queryType { name } } }`,
		},
		{
			name:  "__type on query root",
			query: `{ __type(name: "Human") { name } }`,
		},
		{
			name:  "aliased meta-fields on query root",
			query: `{ s: __schema { queryType { name } } t: __type(name: "Human") { name } }`,
		},
		{
			name:  "__schema in fragment on query root",
			query: `{ ...F } fragment F on RootQuery { __schema { queryType { name } } }`,
		},
		{
			name:  "__type in inline fragment on query root",
			query: `{ ... on RootQuery { __type(name: "Human") { name } } }`,
		},
		{
			name:  "__schema on object",
			query: `{ human { __schema { queryType { name } } } }`,
			want:  []string{`Cannot query field "__schema" on type "Human".`},
		},
		{
			name:  "__type on object",
			query: `{ human { __type(name: "Human") { name } } }`,
			want:  []string{`Cannot query field "__type" on type "Human".`},
		},
		{
			name:  "aliased __schema on object",
			query: `{ human { s: __schema { queryType { name } } } }`,
			want:  []string{`Cannot query field "__schema" on type "Human".`},
		},
		{
			name:  "__schema on interface",
			query: `{ character { __schema { queryType { name } } } }`,
			want:  []string{`Cannot query field "__schema" on type "Character".`},
		},
		{
			name:  "__type on interface",
			query: `{ character { __type(name: "Human") { name } } }`,
			want:  []string{`Cannot query field "__type" on type "Character".`},
		},
		{
			name:  "__schema on union",
			query: `{ search { __schema { queryType { name } } } }`,
			want:  []string{`Cannot query field "__schema" on type "SearchResult".`},
		},
		{
			name:  "__type on union",
			query: `{ search { __type(name: "Human") { name } } }`,
			want:  []string{`Cannot query field "__type" on type "SearchResult".`},
		},
		{
			name:  "__schema on mutation root",
			query: `mutation { __schema { queryType { name } } }`,
			want:  []string{`Cannot query field "__schema" on type "Mutation".`},
		},
		{
			name:  "__type on mutation root",
			query: `mutation { __type(name: "Human") { name } }`,
			want:  []string{`Cannot query field "__type" on type "Mutation".`},
		},
		{
			name:  "__schema on subscription root",
			query: `subscription { __schema { queryType { name } } }`,
			want:  []string{`Cannot query field "__schema" on type "Subscription".`},
		},
		{
			name:  "__type on subscription root",
			query: `subscription { __type(name: "Human") { name } }`,
			want:  []string{`Cannot query field "__type" on type "Subscription".`},
		},
		{
			name:  "__schema in fragment on object",
			query: `{ human { ...F } } fragment F on Human { __schema { queryType { name } } }`,
			want:  []string{`Cannot query field "__schema" on type "Human".`},
		},
		{
			name:  "__type in inline fragment on object",
			query: `{ human { ... on Human { __type(name: "Human") { name } } } }`,
			want:  []string{`Cannot query field "__type" on type "Human".`},
		},
		{
			name:  "no cascading errors for the sub-selection of an unknown field",
			query: `{ human { __schema { queryType { name } } __type(name: "Human") { name } } }`,
			want: []string{
				`Cannot query field "__schema" on type "Human".`,
				`Cannot query field "__type" on type "Human".`,
			},
		},
		{
			name:  "__typename on every composite type",
			query: `{ __typename human { __typename } character { __typename } search { __typename } }`,
		},
		{
			name:  "__typename on mutation and subscription roots",
			query: `mutation { __typename } subscription { __typename }`,
		},
		{
			name:   "default root type names",
			schema: `type Query { human: Human } type Mutation { noop: Boolean } type Human { name: String }`,
			query:  `mutation { __type(name: "Human") { name } }`,
			want:   []string{`Cannot query field "__type" on type "Mutation".`},
		},
		{
			// There is no parent type to report the field against, so no error is added.
			name:   "unknown parent type",
			schema: `type Query { human: Human } type Human { name: String }`,
			query:  `mutation { __schema { queryType { name } } }`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sdl := test.schema
			if sdl == "" {
				sdl = metaFieldsSDL
			}
			s := schema.New()
			if err := schema.Parse(s, sdl, false); err != nil {
				t.Fatalf("failed to parse schema: %s", err)
			}

			doc, err := query.Parse(test.query)
			if err != nil {
				t.Fatalf("failed to parse query: %s", err)
			}

			var got []string
			for _, err := range validation.Validate(s, doc, nil, 0, 0, false) {
				if err.Rule == "FieldsOnCorrectTypeRule" {
					got = append(got, err.Message)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("wrong errors\nexpected: %q\ngot:      %q", test.want, got)
			}
		})
	}
}
