package graphql_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/graph-gophers/graphql-go"
	"github.com/graph-gophers/graphql-go/example/social"
	"github.com/graph-gophers/graphql-go/example/starwars"
)

func TestSchema_ToJSON(t *testing.T) {
	t.Parallel()

	type args struct {
		Schema *graphql.Schema
	}
	type want struct {
		JSON []byte
	}
	testTable := []struct {
		Name string
		Args args
		Want want
	}{
		{
			Name: "Social Schema",
			Args: args{Schema: graphql.MustParseSchema(social.Schema, &social.Resolver{}, graphql.UseFieldResolvers())},
			Want: want{JSON: mustReadFile("example/social/introspect.json")},
		},
		{
			Name: "Star Wars Schema",
			Args: args{Schema: graphql.MustParseSchema(starwars.Schema, &starwars.Resolver{})},
			Want: want{JSON: mustReadFile("example/starwars/introspect.json")},
		},
		{
			Name: "Star Wars Schema without Resolver",
			Args: args{Schema: graphql.MustParseSchema(starwars.Schema, nil)},
			Want: want{JSON: mustReadFile("example/starwars/introspect.json")},
		},
	}

	for _, tt := range testTable {
		t.Run(tt.Name, func(t *testing.T) {
			j, err := tt.Args.Schema.ToJSON()
			if err != nil {
				t.Fatalf("invalid schema %s", err.Error())
			}

			// Verify JSON to avoid red herring errors.
			got, err := formatJSON(j)
			if err != nil {
				t.Fatalf("got: invalid JSON: %s", err)
			}
			want, err := formatJSON(tt.Want.JSON)
			if err != nil {
				t.Fatalf("want: invalid JSON: %s", err)
			}

			if !bytes.Equal(got, want) {
				t.Logf("got:  %s", got)
				t.Logf("want: %s", want)
				t.Fail()
			}
		})
	}
}

func TestSchema_ToJSONDeeplyWrappedType(t *testing.T) {
	t.Parallel()

	schema := graphql.MustParseSchema(`
		type Query {
			coordinates: [[[[Float!]!]!]!]!
		}
	`, nil)

	data, err := schema.ToJSON()
	if err != nil {
		t.Fatalf("ToJSON() returned error: %v", err)
	}

	var result struct {
		Schema struct {
			Types []struct {
				Name   string `json:"name"`
				Fields []struct {
					Name string   `json:"name"`
					Type *typeRef `json:"type"`
				} `json:"fields"`
			} `json:"types"`
		} `json:"__schema"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatalf("failed to unmarshal introspection JSON: %v", err)
	}

	var coordinates *typeRef
	for _, typ := range result.Schema.Types {
		if typ.Name != "Query" {
			continue
		}
		for _, field := range typ.Fields {
			if field.Name == "coordinates" {
				coordinates = field.Type
				break
			}
		}
	}
	if coordinates == nil {
		t.Fatal("could not find coordinates field on Query type")
	}

	current := coordinates
	depth := 0
	for current.OfType != nil {
		current = current.OfType
		depth++
	}
	if depth != 9 || current.Kind != "SCALAR" || current.Name != "Float" {
		t.Fatalf("innermost type: got depth %d, kind %q, name %q; want depth 9, SCALAR Float", depth, current.Kind, current.Name)
	}
}

type typeRef struct {
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	OfType *typeRef `json:"ofType"`
}

func TestSchema_ToJSONRootOperationTypesIncludeKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		Name   string
		Schema string
		Want   map[string]*typeRef
	}{
		{
			Name: "all root operation types",
			Schema: `
				type Query { hello: String }
				type Mutation { setHello(value: String): String }
				type Subscription { helloChanged: String }
			`,
			Want: map[string]*typeRef{
				"queryType":        {Kind: "OBJECT", Name: "Query"},
				"mutationType":     {Kind: "OBJECT", Name: "Mutation"},
				"subscriptionType": {Kind: "OBJECT", Name: "Subscription"},
			},
		},
		{
			Name:   "query root operation type only",
			Schema: `type Query { hello: String }`,
			Want: map[string]*typeRef{
				"queryType":        {Kind: "OBJECT", Name: "Query"},
				"mutationType":     nil,
				"subscriptionType": nil,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Parallel()

			schema := graphql.MustParseSchema(tt.Schema, nil)
			data, err := schema.ToJSON()
			if err != nil {
				t.Fatalf("ToJSON() returned error: %v", err)
			}

			var result struct {
				Schema struct {
					QueryType        *typeRef `json:"queryType"`
					MutationType     *typeRef `json:"mutationType"`
					SubscriptionType *typeRef `json:"subscriptionType"`
				} `json:"__schema"`
			}
			if err := json.Unmarshal(data, &result); err != nil {
				t.Fatalf("failed to unmarshal introspection JSON: %v", err)
			}

			got := map[string]*typeRef{
				"queryType":        result.Schema.QueryType,
				"mutationType":     result.Schema.MutationType,
				"subscriptionType": result.Schema.SubscriptionType,
			}
			for name, want := range tt.Want {
				g := got[name]
				switch {
				case want == nil && g != nil:
					t.Errorf("%s: got %+v, want null", name, *g)
				case want != nil && g == nil:
					t.Errorf("%s: got null, want %+v", name, *want)
				case want != nil && (g.Kind != want.Kind || g.Name != want.Name):
					t.Errorf("%s: got kind %q, name %q; want kind %q, name %q", name, g.Kind, g.Name, want.Kind, want.Name)
				}
			}
		})
	}
}

func formatJSON(data []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return nil, err
	}
	formatted, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return formatted, nil
}

func mustReadFile(filename string) []byte {
	b, err := os.ReadFile(filename)
	if err != nil {
		panic(err)
	}
	return b
}
