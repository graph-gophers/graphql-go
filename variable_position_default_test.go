package graphql_test

import (
	"testing"

	"github.com/graph-gophers/graphql-go"
)

// A nullable variable may be used at a non-null argument or input object field
// when that location has a default value, as long as the underlying types are
// compatible. See https://spec.graphql.org/September2025/#sec-All-Variable-Usages-are-Allowed
func TestVariableUsageAtLocationWithDefault(t *testing.T) {
	schema := graphql.MustParseSchema(`
		directive @withDefault(arg: Int! = 1) on FIELD
		directive @withoutDefault(arg: Int!) on FIELD

		input In {
			nonNullWithDefault: Int! = 7
			nonNullWithoutDefault: Int!
			listWithDefault: [Int!] = [1]
		}

		type Query {
			withDefault(arg: Int! = 5): Int!
			withoutDefault(arg: Int!): Int!
			listWithDefault(arg: [Int]! = [1]): Int!
			listItemsWithDefault(arg: [Int!] = [1]): Int!
			withInput(in: In!): Int!
		}
	`, nil)

	tests := []struct {
		name    string
		query   string
		wantErr string // empty means the query must validate
	}{
		{
			name:  "nullable variable at non-null argument with default",
			query: `query ($v: Int) { withDefault(arg: $v) }`,
		},
		{
			name:  "nullable variable with null default at non-null argument with default",
			query: `query ($v: Int = null) { withDefault(arg: $v) }`,
		},
		{
			name:  "nullable variable in fragment at non-null argument with default",
			query: `query ($v: Int) { ...F } fragment F on Query { withDefault(arg: $v) }`,
		},
		{
			name:  "nullable list variable at non-null list argument with default",
			query: `query ($v: [Int]) { listWithDefault(arg: $v) }`,
		},
		{
			name:  "nullable variable at non-null directive argument with default",
			query: `query ($v: Int) { withDefault @withDefault(arg: $v) }`,
		},
		{
			name:  "nullable variable at non-null input object field with default",
			query: `query ($v: Int) { withInput(in: {nonNullWithDefault: $v, nonNullWithoutDefault: 1}) }`,
		},
		{
			name:    "nullable variable at non-null argument without default",
			query:   `query ($v: Int) { withoutDefault(arg: $v) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
		{
			name:    "nullable variable with null default at non-null argument without default",
			query:   `query ($v: Int = null) { withoutDefault(arg: $v) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
		{
			name:    "incompatible underlying type at non-null argument with default",
			query:   `query ($v: String) { withDefault(arg: $v) }`,
			wantErr: `Variable "$v" of type "String" used in position expecting type "Int!".`,
		},
		{
			name:    "incompatible list item type at argument with default",
			query:   `query ($v: [Int]) { listItemsWithDefault(arg: $v) }`,
			wantErr: `Variable "$v" of type "[Int]" used in position expecting type "[Int!]".`,
		},
		{
			name:    "nullable variable in list entry of argument with default",
			query:   `query ($v: Int) { listItemsWithDefault(arg: [$v]) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
		{
			name:    "nullable variable at non-null directive argument without default",
			query:   `query ($v: Int) { withDefault @withoutDefault(arg: $v) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
		{
			name:    "nullable variable at non-null input object field without default",
			query:   `query ($v: Int) { withInput(in: {nonNullWithoutDefault: $v}) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
		{
			name:    "nullable variable in list entry of input object field with default",
			query:   `query ($v: Int) { withInput(in: {listWithDefault: [$v], nonNullWithoutDefault: 1}) }`,
			wantErr: `Variable "$v" of type "Int" used in position expecting type "Int!".`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := schema.Validate(tt.query)
			if tt.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("expected no validation errors, got %v", errs)
				}
				return
			}
			if len(errs) != 1 {
				t.Fatalf("expected 1 validation error, got %v", errs)
			}
			if errs[0].Rule != "VariablesInAllowedPositionRule" {
				t.Errorf("expected rule VariablesInAllowedPositionRule, got %q", errs[0].Rule)
			}
			if errs[0].Message != tt.wantErr {
				t.Errorf("expected error %q, got %q", tt.wantErr, errs[0].Message)
			}
		})
	}
}
