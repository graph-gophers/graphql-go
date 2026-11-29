package common

import "github.com/graph-gophers/graphql-go/ast"

func ParseDirectives(l *Lexer, constOnly bool) ast.DirectiveList {
	var directives ast.DirectiveList
	for l.Peek() == '@' {
		l.ConsumeToken('@')
		d := &ast.Directive{}
		d.Name = l.ConsumeIdentWithLoc()
		d.Name.Loc.Column--
		if l.Peek() == '(' {
			// ParseArgumentList can recurse back into ParseDirectives when an
			// argument value has directives, so count this nesting explicitly.
			l.Descend()
			d.Arguments = ParseArgumentList(l, constOnly)
			l.Ascend()
		}
		directives = append(directives, d)
	}
	return directives
}
