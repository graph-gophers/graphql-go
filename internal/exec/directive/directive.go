// Package directive implements the built-in executable directives that affect
// which selections are executed.
package directive

import (
	"reflect"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/internal/exec/packer"
)

// ShouldSkipSelection reports whether a selection carrying the given directives
// has to be skipped according to the @skip and @include directives.
//
// A non-nil error is returned when the "if" argument of either directive cannot
// be decoded. The caller is expected to report that error and keep the
// selection, which means no selection is skipped.
func ShouldSkipSelection(vars map[string]any, directives ast.DirectiveList) (bool, error) {
	if d := directives.Get("skip"); d != nil {
		ok, err := decodeIfArg(vars, d)
		if err != nil {
			return false, err
		}
		if ok {
			return true, nil
		}
	}

	if d := directives.Get("include"); d != nil {
		ok, err := decodeIfArg(vars, d)
		if err != nil {
			return false, err
		}
		if !ok {
			return true, nil
		}
	}

	return false, nil
}

func decodeIfArg(vars map[string]any, d *ast.Directive) (bool, error) {
	p := packer.ValuePacker{ValueType: reflect.TypeFor[bool]()}
	v, err := p.Pack(d.Arguments.MustGet("if").Deserialize(vars))
	if err != nil {
		return false, err
	}
	return v.Bool(), nil
}
