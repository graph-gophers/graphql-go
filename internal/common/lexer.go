package common

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"text/scanner"

	"github.com/graph-gophers/graphql-go/ast"
	"github.com/graph-gophers/graphql-go/errors"
	"github.com/graph-gophers/graphql-go/internal/common/norm"
)

type syntaxError struct {
	message  string
	location errors.Location
}

var numericLiteralPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

type Lexer struct {
	sc                    *scanner.Scanner
	next                  rune
	comment               bytes.Buffer
	useStringDescriptions bool
	depth                 int
}

// MaxParserDepth is the maximum depth of nested selection sets, inline fragments, list literals, object literals, directive arguments, and list types that the parser will accept. This limit is in place to prevent stack overflows.
const MaxParserDepth = 1000

type Ident struct {
	Name string
	Loc  errors.Location
}

func NewLexer(s string, useStringDescriptions bool) *Lexer {
	sc := &scanner.Scanner{
		Mode: scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanStrings,
	}
	sc.Init(norm.NewReader(s)) // strings.NewReader doesn't support unicode normalization

	l := Lexer{sc: sc, useStringDescriptions: useStringDescriptions}
	l.sc.Error = l.CatchScannerError

	return &l
}

func (l *Lexer) CatchSyntaxError(f func()) (errRes *errors.QueryError) {
	defer func() {
		if err := recover(); err != nil {
			if err, ok := err.(syntaxError); ok {
				errRes = errors.Errorf("syntax error: %s", err.message)
				errRes.Err = fmt.Errorf("%w: %s", errors.ErrSyntax, err.message)
				errRes.Locations = []errors.Location{err.location}
				return
			}
			panic(err)
		}
	}()

	f()
	return
}

func (l *Lexer) Peek() rune {
	return l.next
}

func (l *Lexer) PeekIdent() string {
	if l.next != scanner.Ident {
		return ""
	}
	return l.sc.TokenText()
}

// ConsumeWhitespace consumes whitespace and tokens equivalent to whitespace (e.g. commas and comments).
//
// Consumed comment characters will build the description for the next type or field encountered.
// The description is available from `DescComment()`, and will be reset every time `ConsumeWhitespace()` is
// executed unless l.useStringDescriptions is set.
func (l *Lexer) ConsumeWhitespace() {
	l.comment.Reset()
	for {
		l.next = l.sc.Scan()

		if l.next == '-' && l.sc.Peek() == '.' {
			l.SyntaxError("invalid number, expected digit between \"-\" and \".\"")
		}

		if l.next == scanner.Float {
			text := l.sc.TokenText()
			if len(text) > 0 && text[0] == '.' {
				l.SyntaxError(fmt.Sprintf("invalid number, expected digit before \".\", did you mean \"0%s\"?", text))
			}
		}

		if l.next == scanner.Int || l.next == scanner.Float {
			r := l.sc.Peek()
			if r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' {
				l.SyntaxError(fmt.Sprintf("invalid number, unexpected %q after %q", r, l.sc.TokenText()))
			}
		}

		if l.next == ',' {
			// Similar to white space and line terminators, commas (',') are used to improve the
			// legibility of source text and separate lexical tokens but are otherwise syntactically and
			// semantically insignificant within GraphQL documents.
			//
			// http://facebook.github.io/graphql/draft/#sec-Insignificant-Commas
			continue
		}

		if l.next == '#' {
			// GraphQL source documents may contain single-line comments, starting with the '#' marker.
			//
			// A comment can contain any Unicode code point except `LineTerminator` so a comment always
			// consists of all code points starting with the '#' character up to but not including the
			// line terminator.
			l.consumeComment()
			continue
		}

		break
	}
}

// consumeDescription optionally consumes a description based on the June 2018 graphql spec if any are present.
//
// Single quote strings are also single line. Triple quote strings can be multi-line. Triple quote strings
// whitespace trimmed on both ends.
// If a description is found, consume any following comments as well
//
// http://facebook.github.io/graphql/June2018/#sec-Descriptions
func (l *Lexer) consumeDescription() string {
	// If the next token is not a string, we don't consume it
	if l.next != scanner.String {
		return ""
	}
	// Triple quote string is an empty "string" followed by an open quote due to the way the parser treats strings as one token
	var desc string
	if l.sc.Peek() == '"' {
		desc = l.consumeTripleQuoteComment()
	} else {
		desc = l.consumeStringComment()
	}
	l.ConsumeWhitespace()
	return desc
}

func (l *Lexer) ConsumeIdent() string {
	name := l.sc.TokenText()
	l.ConsumeToken(scanner.Ident)
	return name
}

func (l *Lexer) ConsumeIdentWithLoc() ast.Ident {
	loc := l.Location()
	name := l.sc.TokenText()
	l.ConsumeToken(scanner.Ident)
	return ast.Ident{Name: name, Loc: loc}
}

func (l *Lexer) ConsumeKeyword(keyword string) {
	if l.next != scanner.Ident || l.sc.TokenText() != keyword {
		l.SyntaxError(fmt.Sprintf("unexpected %q, expecting %q", l.sc.TokenText(), keyword))
	}
	l.ConsumeWhitespace()
}

func (l *Lexer) ConsumeLiteral() *ast.PrimitiveValue {
	lit := &ast.PrimitiveValue{Type: l.next, Text: l.sc.TokenText()}
	if l.next == scanner.String && l.sc.Peek() == '"' {
		// Triple-quoted block strings are tokenized as an empty string followed by
		// another quote by text/scanner. Normalize to a regular quoted string.
		lit.Text = strconv.Quote(l.consumeTripleQuoteComment())
	}
	l.ConsumeWhitespace()
	return lit
}

func (l *Lexer) consumeNumber(negative bool) *ast.PrimitiveValue {
	if l.next != scanner.Int && l.next != scanner.Float {
		l.SyntaxError("expected number")
	}
	text := l.sc.TokenText()
	if negative {
		text = "-" + text
	}
	if !numericLiteralPattern.MatchString(text) {
		l.SyntaxError("invalid numeric literal")
	}
	var err error
	if l.next == scanner.Int {
		_, err = strconv.ParseInt(text, 10, 64)
	} else {
		_, err = strconv.ParseFloat(text, 64)
	}
	if err != nil {
		l.SyntaxError("numeric literal out of range")
	}
	lit := l.ConsumeLiteral()
	lit.Text = text
	return lit
}

func (l *Lexer) ConsumeToken(expected rune) {
	if l.next != expected {
		l.SyntaxError(fmt.Sprintf("unexpected %q, expecting %s", l.sc.TokenText(), scanner.TokenString(expected)))
	}
	l.ConsumeWhitespace()
}

func (l *Lexer) DescComment() string {
	desc, _ := l.ConsumeDescription()
	return desc
}

// ConsumeDescription also reports whether the selected description is present.
func (l *Lexer) ConsumeDescription() (string, bool) {
	comment := l.comment.String()
	present := l.useStringDescriptions && l.next == scanner.String
	desc := l.consumeDescription()
	if l.useStringDescriptions {
		return desc, present
	}
	return comment, comment != ""
}

func (l *Lexer) DescString() string {
	return l.consumeDescription()
}

func (l *Lexer) SyntaxError(message string) {
	l.SyntaxErrorAt(message, l.Location())
}

func (l *Lexer) SyntaxErrorAt(message string, location errors.Location) {
	panic(syntaxError{message: message, location: location})
}

func (l *Lexer) Descend() {
	l.depth++
	if l.depth > MaxParserDepth {
		l.SyntaxError("maximum nesting depth exceeded")
	}
}

func (l *Lexer) Ascend() {
	l.depth--
}

func (l *Lexer) Location() errors.Location {
	return errors.Location{
		Line:   l.sc.Line,
		Column: l.sc.Column,
	}
}

func (l *Lexer) consumeTripleQuoteComment() string {
	l.next = l.sc.Next()
	if l.next != '"' {
		panic("consumeTripleQuoteComment used in wrong context: no third quote?")
	}

	var buf bytes.Buffer
	var numQuotes int
	for {
		l.next = l.sc.Next()
		if l.next == '"' {
			numQuotes++
		} else {
			numQuotes = 0
		}
		buf.WriteRune(l.next)
		if numQuotes == 3 && bytes.HasSuffix(buf.Bytes(), []byte(`\"""`)) {
			// \""" is an escaped triple quote, not the end of the block string.
			buf.Truncate(buf.Len() - 4)
			buf.WriteString(`"""`)
			numQuotes = 0
			continue
		}
		if numQuotes == 3 || l.next == scanner.EOF {
			break
		}
	}
	val := buf.String()
	val = val[:len(val)-numQuotes]
	return blockString(val)
}

func (l *Lexer) consumeStringComment() string {
	val, err := strconv.Unquote(l.sc.TokenText())
	if err != nil {
		panic(err)
	}
	return val
}

// consumeComment consumes all characters from `#` to the first encountered line terminator.
// The characters are appended to `l.comment`.
func (l *Lexer) consumeComment() {
	if l.next != '#' {
		panic("consumeComment used in wrong context")
	}

	// TODO: count and trim whitespace so we can dedent any following lines.
	if l.sc.Peek() == ' ' {
		l.sc.Next()
	}

	if l.comment.Len() > 0 {
		l.comment.WriteRune('\n')
	}

	for {
		next := l.sc.Next()
		if next == '\r' || next == '\n' || next == scanner.EOF {
			break
		}
		l.comment.WriteRune(next)
	}
}

func (l *Lexer) CatchScannerError(s *scanner.Scanner, msg string) {
	l.SyntaxError(msg)
}
