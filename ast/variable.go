package ast

import "github.com/graph-gophers/graphql-go/errors"

// Variable is used in GraphQL operations to parameterize an input value.
//
// http://spec.graphql.org/draft/#Variable
type Variable struct {
	Name string
	Loc  errors.Location
}

func (v Variable) Deserialize(vars map[string]any) any { return vars[v.Name] }
func (v Variable) String() string                      { return "$" + v.Name }
func (v *Variable) Location() errors.Location          { return v.Loc }

// HasValue reports whether v provides a value when deserialized with vars.
//
// A variable has a value only if vars holds an entry for it. An entry holding
// nil is a value (an explicit null); a missing entry is not, even though
// deserializing such a variable yields nil. Every other kind of value always
// has one.
//
// A field argument or input object field whose value is a variable without a
// value is not provided, so a default value declared for it applies instead.
//
// https://spec.graphql.org/September2025/#sec-Coercing-Field-Arguments
func HasValue(v Value, vars map[string]any) bool {
	if v, ok := v.(*Variable); ok {
		_, ok := vars[v.Name]
		return ok
	}
	return true
}
