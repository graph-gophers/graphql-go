package query_test

import (
	"strings"
	"testing"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/internal/common"
	"github.com/graph-gophers/graphql-go/internal/query"
)

func TestParseRejectsEmptyOperationSelectionSet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		query string
	}{
		{name: "query", query: "query {}"},
		{name: "mutation", query: "mutation {}"},
		{name: "subscription", query: "subscription {}"},
		{name: "anonymous query", query: "{}"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := query.Parse(tc.query)
			if err == nil {
				t.Fatalf("Parse(%q): expected syntax error, got nil", tc.query)
			}
		})
	}
}

func TestParseRejectsEmptyNestedSelectionSet(t *testing.T) {
	t.Parallel()

	_, err := query.Parse("query { user {} }")
	if err == nil {
		t.Fatalf("expected syntax error for empty nested selection set, got nil")
	}
}

func TestDirectiveArgumentVariables(t *testing.T) {
	tests := []struct {
		name  string
		query string
	}{
		{"operation", `query Q($v: Boolean!) @test(arg: $v) { field }`},
		{"field", `query Q($v: Boolean!) { field @include(if: $v) }`},
		{"fragment spread", `query Q($v: Boolean!) { ...F @include(if: $v) } fragment F on Query { field }`},
		{"inline fragment", `query Q($v: Boolean!) { ... on Query @include(if: $v) { field } }`},
		{"fragment definition", `fragment F on Query @test(arg: $v) { field }`},
		{"nested value", `query Q($v: String!) { field @test(arg: {values: [$v]}) }`},
		{"field argument", `query Q($v: String!) { field(arg: $v) }`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := query.Parse(tt.query); err != nil {
				t.Fatalf("expected query to parse, got %v", err)
			}
		})
	}
}

func TestVariableDefinitionDirectiveRequiresConstant(t *testing.T) {
	_, err := query.Parse(`query Q($v: String @test(arg: $other)) { field }`)
	if err == nil || err.Message != "syntax error: variable not allowed" {
		t.Fatalf("expected variable not allowed syntax error, got %v", err)
	}
}

func TestParseAcceptsFullUnicodeEscapeSyntax(t *testing.T) {
	t.Parallel()

	_, err := query.Parse(`query { user(id: "\u{1F37A}") { id } }`)
	if err != nil {
		t.Fatalf("expected query to parse, got error: %v", err)
	}
}

func TestParseAcceptsSupplementaryPlaneCodePoint(t *testing.T) {
	t.Parallel()

	_, err := query.Parse(`query { user(id: "🍺") { id } }`)
	if err != nil {
		t.Fatalf("expected query to parse, got error: %v", err)
	}
}

func TestParseAcceptsValidSurrogatePairEscape(t *testing.T) {
	t.Parallel()

	_, err := query.Parse(`query { user(id: "\uD83C\uDF7A") { id } }`)
	if err != nil {
		t.Fatalf("expected query to parse, got error: %v", err)
	}
}

func TestParseRejectsInvalidSurrogatePairEscape(t *testing.T) {
	t.Parallel()

	_, err := query.Parse(`query { user(id: "\uD83C\u0041") { id } }`)
	if err == nil {
		t.Fatal("expected syntax error for invalid surrogate pair, got nil")
	}
}

func TestParseNestingDepth(t *testing.T) {
	tests := []struct {
		name  string
		query string
		valid bool
	}{
		{
			name:  "selection set at limit",
			query: nestedSelectionSet(common.MaxParserDepth),
			valid: true,
		},
		{
			name:  "selection set above limit",
			query: nestedSelectionSet(common.MaxParserDepth + 1),
		},
		{
			name:  "inline fragment at limit",
			query: nestedInlineFragment(common.MaxParserDepth),
			valid: true,
		},
		{
			name:  "inline fragment above limit",
			query: nestedInlineFragment(common.MaxParserDepth + 1),
		},
		{
			name:  "list literal at limit",
			query: nestedListLiteral(common.MaxParserDepth - 1),
			valid: true,
		},
		{
			name:  "list literal above limit",
			query: nestedListLiteral(common.MaxParserDepth),
		},
		{
			name:  "object literal at limit",
			query: nestedObjectLiteral(common.MaxParserDepth - 1),
			valid: true,
		},
		{
			name:  "object literal above limit",
			query: nestedObjectLiteral(common.MaxParserDepth),
		},
		{
			name:  "directive argument nesting at limit",
			query: nestedDirectiveArguments(common.MaxParserDepth - 1),
			valid: true,
		},
		{
			name:  "directive argument nesting above limit",
			query: nestedDirectiveArguments(common.MaxParserDepth),
		},
		{
			name:  "list type at limit",
			query: nestedListType(common.MaxParserDepth),
			valid: true,
		},
		{
			name:  "list type above limit",
			query: nestedListType(common.MaxParserDepth + 1),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := query.Parse(tt.query)
			if tt.valid {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected nesting depth error")
			}
			if !strings.Contains(err.Message, "maximum nesting depth exceeded") {
				t.Fatalf("unexpected error: %s", err)
			}
		})
	}
}

func nestedSelectionSet(depth int) string {
	return strings.Repeat("{field", depth) + strings.Repeat("}", depth)
}

func nestedInlineFragment(depth int) string {
	return "{" + strings.Repeat("... on Query {", depth-1) + "field" + strings.Repeat("}", depth)
}

func nestedListLiteral(depth int) string {
	return "{field(value:" + strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth) + ")}"
}

func nestedObjectLiteral(depth int) string {
	return "{field(value:" + strings.Repeat("{value:", depth) + "1" + strings.Repeat("}", depth) + ")}"
}

func nestedDirectiveArguments(depth int) string {
	return "{field(a:0" + strings.Repeat(" @d(a:0", depth) + strings.Repeat(")", depth+1) + "}"
}

func nestedListType(depth int) string {
	return "query($value:" + strings.Repeat("[", depth) + "Int" + strings.Repeat("]", depth) + "){field}"
}

func TestParseAcceptsNumberSeparatedFromName(t *testing.T) {
	t.Parallel()

	for _, q := range []string{
		`{ a(b: 123 cde: 456) }`,
		`{ a(b: 123, cde: 456) }`,
		`{ a(b: 1.0 y: 2) }`,
	} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()

			if _, err := query.Parse(q); err != nil {
				t.Fatalf("expected %q to parse, got: %v", q, err)
			}
		})
	}
}

func TestNumberFollowedByNameStartShouldFail(t *testing.T) {
	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "integer immediately followed by name",
			input: `{ a(b: 123cde: 456) }`,
		},
		{
			name:  "float immediately followed by name",
			input: `{ a(b: 1.0y: 2) }`,
		},
		{
			name:  "float with exponent immediately followed by name",
			input: `{ a(b: 12.3e5cfg: 456) }`,
		},
		{
			name:  "integer followed by name in input object default",
			input: `query($input: SomeInput = { i1: 12i2: 15 }) { t }`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := query.Parse(tt.input)
			if err == nil {
				t.Errorf("expected a parse error for input %q, but parsing succeeded", tt.input)
			}
		})
	}
}

func TestParseBlockStringEscapedTripleQuote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "escaped triple quote with content after it",
			input: `{ a(b: """x \""" y""") }`,
			want:  `x """ y`,
		},
		{
			name:  "multiple backslashes before escaped triple quote",
			input: `{ a(b: """x ` + `\\` + `""" y""") }`,
			want:  `x \""" y`,
		},
		{
			name:  "escaped triple quote immediately before closing delimiter",
			input: `{ a(b: """x \"""""" ) }`,
			want:  `x """`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc, err := query.Parse(tt.input)
			if err != nil {
				t.Fatalf("expected query to parse, got error: %v", err)
			}
			got := doc.Operations[0].Selections[0].(*ast.Field).Arguments[0].Value.Deserialize(nil)
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFragmentNameMustNotBeOn(t *testing.T) {
	t.Parallel()

	for _, q := range []string{
		`fragment on on Query { id }`,
		`fragment on on on { id }`,
	} {
		t.Run(q, func(t *testing.T) {
			t.Parallel()

			if _, err := query.Parse(q); err == nil {
				t.Fatalf("Parse(%q): expected syntax error, got nil", q)
			}
		})
	}
}

