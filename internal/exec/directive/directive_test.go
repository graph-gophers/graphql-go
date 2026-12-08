package directive

import (
	"testing"

	"github.com/graph-gophers/graphql-go/ast"
)

func ifDirective(name string, value ast.Value) *ast.Directive {
	return &ast.Directive{
		Name: ast.Ident{Name: name},
		Arguments: ast.ArgumentList{
			&ast.Argument{Name: ast.Ident{Name: "if"}, Value: value},
		},
	}
}

func TestShouldSkipSelection(t *testing.T) {
	tests := []struct {
		name       string
		directives ast.DirectiveList
		vars       map[string]any
		wantSkip   bool
		wantErr    bool
	}{
		{
			name:       "no directives",
			directives: nil,
			wantSkip:   false,
		},
		{
			name:       "skip is true",
			directives: ast.DirectiveList{ifDirective("skip", &ast.Variable{Name: "s"})},
			vars:       map[string]any{"s": true},
			wantSkip:   true,
		},
		{
			name:       "skip is false",
			directives: ast.DirectiveList{ifDirective("skip", &ast.Variable{Name: "s"})},
			vars:       map[string]any{"s": false},
			wantSkip:   false,
		},
		{
			name:       "include is false",
			directives: ast.DirectiveList{ifDirective("include", &ast.Variable{Name: "i"})},
			vars:       map[string]any{"i": false},
			wantSkip:   true,
		},
		{
			name:       "include is true",
			directives: ast.DirectiveList{ifDirective("include", &ast.Variable{Name: "i"})},
			vars:       map[string]any{"i": true},
			wantSkip:   false,
		},
		{
			name: "skip false and include true",
			directives: ast.DirectiveList{
				ifDirective("skip", &ast.Variable{Name: "s"}),
				ifDirective("include", &ast.Variable{Name: "i"}),
			},
			vars:     map[string]any{"s": false, "i": true},
			wantSkip: false,
		},
		{
			name: "skip wins over include",
			directives: ast.DirectiveList{
				ifDirective("skip", &ast.Variable{Name: "s"}),
				ifDirective("include", &ast.Variable{Name: "i"}),
			},
			vars:     map[string]any{"s": true, "i": true},
			wantSkip: true,
		},
		{
			name:       "undecodable argument is reported and nothing is skipped",
			directives: ast.DirectiveList{ifDirective("skip", &ast.Variable{Name: "s"})},
			vars:       map[string]any{"s": "not a bool"},
			wantSkip:   false,
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			skip, err := ShouldSkipSelection(tt.vars, tt.directives)
			if gotErr := err != nil; gotErr != tt.wantErr {
				t.Fatalf("unexpected error state: got %v, want error %t", err, tt.wantErr)
			}
			if skip != tt.wantSkip {
				t.Fatalf("unexpected skip: got %t, want %t", skip, tt.wantSkip)
			}
		})
	}
}
