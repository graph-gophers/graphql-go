package graphql

import (
	"fmt"
	"math"
	"strconv"
)

// ID represents GraphQL's "ID" scalar type. A custom type may be used instead.
type ID string

func (ID) ImplementsGraphQLType(name string) bool {
	return name == "ID"
}

func (id *ID) UnmarshalGraphQL(input any) error {
	var err error
	switch input := input.(type) {
	case string:
		*id = ID(input)
	case int32:
		*id = ID(strconv.Itoa(int(input)))
	case int:
		*id = ID(strconv.Itoa(input))
	case int64:
		*id = ID(strconv.FormatInt(input, 10))
	case float64:
		if math.IsNaN(input) || math.IsInf(input, 0) || math.Trunc(input) != input {
			return fmt.Errorf("wrong value for ID: %v", input)
		}
		*id = ID(strconv.FormatFloat(input, 'f', -1, 64))
	default:
		err = fmt.Errorf("wrong type for ID: %T", input)
	}
	return err
}

func (id ID) MarshalJSON() ([]byte, error) {
	return strconv.AppendQuote(nil, string(id)), nil
}
