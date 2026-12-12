package graphql_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	graphql "github.com/graph-gophers/graphql-go"
)

type greetingInput struct {
	Name        string
	Punctuation string
	Times       *int32
}

func (g greetingInput) String() string {
	times := "none"
	if g.Times != nil {
		times = fmt.Sprint(*g.Times)
	}
	return fmt.Sprintf("%s%s %s", g.Name, g.Punctuation, times)
}

type wrapperInput struct {
	Greeting greetingInput
}

type variableDefaultResolver struct{}

func (r *variableDefaultResolver) Greet(args struct{ Name string }) string {
	return "Hello " + args.Name
}

func (r *variableDefaultResolver) GreetInput(args struct{ Greeting greetingInput }) string {
	return args.Greeting.String()
}

func (r *variableDefaultResolver) GreetWrapped(args struct{ Wrapper wrapperInput }) string {
	return args.Wrapper.Greeting.String()
}

func (r *variableDefaultResolver) GreetOptional(args struct{ Greeting *greetingInput }) string {
	if args.Greeting == nil {
		return "none"
	}
	return args.Greeting.String()
}

func (r *variableDefaultResolver) GreetDefault(args struct{ Greeting greetingInput }) string {
	return args.Greeting.String()
}

func (r *variableDefaultResolver) Tags(args struct{ Tags *[]*string }) string {
	if *args.Tags == nil {
		return "unset"
	}
	out := ""
	for _, tag := range *args.Tags {
		if tag == nil {
			out += "null "
			continue
		}
		out += *tag + " "
	}
	return out
}

var variableDefaultSchema = graphql.MustParseSchema(`
	input Greeting {
		name: String = "world"
		punctuation: String! = "!"
		times: Int
	}

	input Wrapper {
		greeting: Greeting = {name: "outer"}
	}

	type Query {
		greet(name: String = "world"): String!
		greetInput(greeting: Greeting!): String!
		greetWrapped(wrapper: Wrapper!): String!
		greetOptional(greeting: Greeting): String!
		greetDefault(greeting: Greeting = {name: "hi"}): String!
		tags(tags: [String]): String!
	}
`, &variableDefaultResolver{})

// TestUnprovidedVariableUsesDefault checks that a variable that was not
// provided leaves the field argument or input object field it is used for
// unset, so that the default value declared in the schema applies. A variable
// provided as null, or left out of the variables map but given a default in
// the operation, has a value and overrides the schema default.
func TestUnprovidedVariableUsesDefault(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		variables map[string]any
		wantData  string
		wantErr   string // message of the single expected error
		wantRule  string
	}{
		{
			name:     "field argument falls back to its default",
			query:    `query ($name: String) { greet(name: $name) }`,
			wantData: `{"greet": "Hello world"}`,
		},
		{
			name:      "field argument uses the provided variable",
			query:     `query ($name: String) { greet(name: $name) }`,
			variables: map[string]any{"name": "bob"},
			wantData:  `{"greet": "Hello bob"}`,
		},
		{
			name:      "explicit null overrides the field argument default",
			query:     `query ($name: String) { greet(name: $name) }`,
			variables: map[string]any{"name": nil},
			wantErr:   `"name" of type "String": got null for non-null`,
		},
		{
			name:     "operation default overrides the field argument default",
			query:    `query ($name: String = "alice") { greet(name: $name) }`,
			wantData: `{"greet": "Hello alice"}`,
		},
		{
			name:    "operation default of null overrides the field argument default",
			query:   `query ($name: String = null) { greet(name: $name) }`,
			wantErr: `"name" of type "String": got null for non-null`,
		},
		{
			name:     "input object field falls back to its default",
			query:    `query ($name: String) { greetInput(greeting: {name: $name}) }`,
			wantData: `{"greetInput": "world! none"}`,
		},
		{
			name:      "input object field uses the provided variable",
			query:     `query ($name: String) { greetInput(greeting: {name: $name}) }`,
			variables: map[string]any{"name": "bob"},
			wantData:  `{"greetInput": "bob! none"}`,
		},
		{
			name:      "explicit null overrides the input object field default",
			query:     `query ($name: String) { greetInput(greeting: {name: $name}) }`,
			variables: map[string]any{"name": nil},
			wantErr:   `"greeting" of type "Greeting!": "name" of type "String": got null for non-null`,
		},
		{
			name:     "operation default overrides the input object field default",
			query:    `query ($name: String = "alice") { greetInput(greeting: {name: $name}) }`,
			wantData: `{"greetInput": "alice! none"}`,
		},
		{
			name:      "other input object fields are unaffected",
			query:     `query ($name: String, $times: Int) { greetInput(greeting: {name: $name, punctuation: "?", times: $times}) }`,
			variables: map[string]any{"times": int32(2)},
			wantData:  `{"greetInput": "world? 2"}`,
		},
		{
			name:     "input object field without a default stays unset",
			query:    `query ($times: Int) { greetInput(greeting: {times: $times}) }`,
			wantData: `{"greetInput": "world! none"}`,
		},
		{
			name:     "nested input object field falls back to its default",
			query:    `query ($name: String) { greetWrapped(wrapper: {greeting: {name: $name}}) }`,
			wantData: `{"greetWrapped": "world! none"}`,
		},
		{
			name:     "input object argument falls back to its default",
			query:    `query ($greeting: Greeting) { greetDefault(greeting: $greeting) }`,
			wantData: `{"greetDefault": "hi! none"}`,
		},
		{
			name:     "operation default overrides the input object argument default",
			query:    `query ($greeting: Greeting = {name: "var"}) { greetDefault(greeting: $greeting) }`,
			wantData: `{"greetDefault": "var! none"}`,
		},
		{
			name:      "explicit null overrides the input object argument default",
			query:     `query ($greeting: Greeting) { greetDefault(greeting: $greeting) }`,
			variables: map[string]any{"greeting": nil},
			wantErr:   `"greeting" of type "Greeting": got null for input object`,
		},
		{
			name:     "argument without a default stays unset",
			query:    `query ($greeting: Greeting) { greetOptional(greeting: $greeting) }`,
			wantData: `{"greetOptional": "none"}`,
		},
		{
			name:     "list entry stays null",
			query:    `query ($tag: String) { tags(tags: [$tag, "b"]) }`,
			wantData: `{"tags": "null b "}`,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			res := variableDefaultSchema.Exec(context.Background(), test.query, "", test.variables)
			checkVariableDefaultResult(t, res, test.wantData, test.wantErr, test.wantRule)
		})
	}
}

// TestUnprovidedVariableAtRequiredPosition checks that leaving out a variable
// used for a required argument or input object field is still rejected.
func TestUnprovidedVariableAtRequiredPosition(t *testing.T) {
	schema := graphql.MustParseSchema(`
		input Required {
			name: String!
		}

		type Query {
			greet(name: String!): String!
			greetInput(greeting: Required!): String!
		}
	`, &variableDefaultResolver{})

	tests := []struct {
		name     string
		query    string
		wantErr  string
		wantRule string
	}{
		{
			name:     "nullable variable at a required argument",
			query:    `query ($name: String) { greet(name: $name) }`,
			wantErr:  `Variable "$name" of type "String" used in position expecting type "String!".`,
			wantRule: "VariablesInAllowedPositionRule",
		},
		{
			name:     "non-null variable at a required argument",
			query:    `query ($name: String!) { greet(name: $name) }`,
			wantErr:  "Variable \"name\" has invalid value null.\nExpected type \"String!\", found null.",
			wantRule: "VariablesOfCorrectType",
		},
		{
			name:     "nullable variable at a required input object field",
			query:    `query ($name: String) { greetInput(greeting: {name: $name}) }`,
			wantErr:  `Variable "$name" of type "String" used in position expecting type "String!".`,
			wantRule: "VariablesInAllowedPositionRule",
		},
		{
			name:     "non-null variable at a required input object field",
			query:    `query ($name: String!) { greetInput(greeting: {name: $name}) }`,
			wantErr:  "Variable \"name\" has invalid value null.\nExpected type \"String!\", found null.",
			wantRule: "VariablesOfCorrectType",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			res := schema.Exec(context.Background(), test.query, "", nil)
			checkVariableDefaultResult(t, res, "", test.wantErr, test.wantRule)
		})
	}
}

func checkVariableDefaultResult(t *testing.T, res *graphql.Response, wantData, wantErr, wantRule string) {
	t.Helper()

	if wantErr == "" {
		if len(res.Errors) != 0 {
			t.Fatalf("unexpected errors: %v", res.Errors)
		}
	} else {
		if len(res.Errors) != 1 {
			t.Fatalf("got %d errors, want 1: %v", len(res.Errors), res.Errors)
		}
		if got := res.Errors[0].Message; got != wantErr {
			t.Errorf("error message:\n got: %q\nwant: %q", got, wantErr)
		}
		if got := res.Errors[0].Rule; got != wantRule {
			t.Errorf("error rule: got %q, want %q", got, wantRule)
		}
	}

	if wantData == "" {
		return
	}
	var got, want any
	if err := json.Unmarshal(res.Data, &got); err != nil {
		t.Fatalf("invalid response data %s: %s", res.Data, err)
	}
	if err := json.Unmarshal([]byte(wantData), &want); err != nil {
		t.Fatalf("invalid expected data %s: %s", wantData, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("data:\n got: %s\nwant: %s", res.Data, wantData)
	}
}
