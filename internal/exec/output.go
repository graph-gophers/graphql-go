package exec

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"unicode/utf8"
)

// largeValueSize is the size from which a value is kept as a separate
// segment of an output instead of being copied into its parent's buffer.
const largeValueSize = 64 << 10

// output accumulates the JSON encoding of part of a response.
//
// Small writes are appended to a contiguous buffer, as with a bytes.Buffer.
// Large values are referenced as separate segments instead, so that writing a
// child output into its parent does not copy them, and large strings are only
// escaped once, directly into the final response by bytes. This keeps the
// memory needed for a response with a huge scalar close to the size of the
// value plus the size of the response.
//
// Outputs are pooled. writeOutput detaches whatever it references from the
// child, so a child can always be released after being written to its parent.
type output struct {
	segs   []segment    // precede tail
	segLen int          // encoded length of segs
	tail   bytes.Buffer // detached once it becomes a segment
}

// segment is pre-encoded JSON, a string to encode, or a list of child segments.
type segment struct {
	json     []byte
	str      string
	children []segment
	n        int // length of the encoded segment
}

func (o *output) Write(p []byte) (int, error) {
	return o.tail.Write(p)
}

func (o *output) WriteByte(c byte) error {
	return o.tail.WriteByte(c)
}

func (o *output) WriteString(s string) {
	o.tail.WriteString(s)
}

func (o *output) Len() int {
	return o.segLen + o.tail.Len()
}

func (o *output) Reset() {
	o.segs = nil
	o.segLen = 0
	o.tail.Reset()
}

func (o *output) flushTail() {
	if o.tail.Len() > 0 {
		o.segs = append(o.segs, segment{json: o.tail.Bytes(), n: o.tail.Len()})
		o.segLen += o.tail.Len()
		o.tail = bytes.Buffer{}
	}
}

func (o *output) appendSegment(s segment) {
	o.flushTail()
	o.segs = append(o.segs, s)
	o.segLen += s.n
}

// writeOutput appends the contents of c. Small contents are copied. Large
// contents are referenced instead and detached from c, which is left empty, so
// that c can be reused without overwriting them.
func (o *output) writeOutput(c *output) {
	if len(c.segs) == 0 && c.tail.Len() < largeValueSize {
		o.tail.Write(c.tail.Bytes())
		return
	}
	if len(c.segs) == 0 {
		o.appendSegment(segment{json: c.tail.Bytes(), n: c.tail.Len()})
	} else {
		c.flushTail()
		if len(c.segs) == 1 {
			o.appendSegment(c.segs[0])
		} else {
			o.appendSegment(segment{children: c.segs, n: c.segLen})
		}
	}
	c.segs = nil
	c.segLen = 0
	c.tail = bytes.Buffer{}
}

// bytes returns the complete output. Large strings are escaped directly into
// the result, and segments are released as soon as they have been copied, so
// o must not be used afterwards.
func (o *output) bytes() []byte {
	if len(o.segs) == 0 {
		return o.tail.Bytes()
	}
	b := make([]byte, 0, o.Len())
	stack := [][]segment{o.segs}
	for len(stack) > 0 {
		top := len(stack) - 1
		if len(stack[top]) == 0 {
			stack = stack[:top]
			continue
		}
		s := stack[top][0]
		stack[top][0] = segment{}
		stack[top] = stack[top][1:]
		if s.children != nil {
			stack = append(stack, s.children)
			continue
		}
		if s.json != nil {
			b = append(b, s.json...)
		} else {
			b = appendJSONString(b, s.str)
		}
	}
	o.segs = nil
	o.segLen = 0
	return append(b, o.tail.Bytes()...)
}

// writeScalar writes v exactly as json.Marshal would encode it.
func (o *output) writeScalar(v any) error {
	switch v := v.(type) {
	case string:
		if len(v) >= largeValueSize {
			o.appendSegment(segment{str: v, n: jsonStringLen(v)})
			return nil
		}
		o.tail.Grow(len(v) + 2)
		o.tail.Write(appendJSONString(o.tail.AvailableBuffer(), v))
		return nil
	case json.Marshaler:
		if rv := reflect.ValueOf(v); rv.Kind() != reflect.Pointer || !rv.IsNil() {
			return o.writeMarshaler(v)
		}
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	o.tail.Write(data)
	return nil
}

// writeMarshaler writes m like json.Marshal does: compacted, with <, >, &,
// U+2028 and U+2029 escaped, and with the same errors.
func (o *output) writeMarshaler(m json.Marshaler) error {
	b, err := m.MarshalJSON()
	if err == nil {
		dst := &o.tail
		var large bytes.Buffer
		if len(b) >= largeValueSize {
			dst = &large // json.Compact grows it to exactly len(b)
		}
		if extra := htmlEscapeGrowth(b); extra == 0 {
			err = json.Compact(dst, b)
		} else {
			var compacted bytes.Buffer
			if err = json.Compact(&compacted, b); err == nil {
				dst.Grow(compacted.Len() + extra)
				json.HTMLEscape(dst, compacted.Bytes())
			}
		}
		if err == nil && dst == &large {
			o.appendSegment(segment{json: large.Bytes(), n: large.Len()})
		}
	}
	if err != nil {
		t := reflect.TypeOf(m)
		if marshalerErrorAddrType && t.Kind() != reflect.Pointer {
			t = reflect.PointerTo(t)
		}
		return &json.MarshalerError{Type: t, Err: err}
	}
	return nil
}

// marshalerErrorAddrType reports whether json.Marshal names the pointer type
// of a non-pointer marshaler in its errors, as encoding/json backed by v2
// (GOEXPERIMENT=jsonv2, the default since Go 1.27) does.
var marshalerErrorAddrType = func() bool { //nolint:gochecknoglobals
	_, err := json.Marshal(failingMarshaler{})
	var me *json.MarshalerError
	return errors.As(err, &me) && me.Type.Kind() == reflect.Pointer
}()

type failingMarshaler struct{}

func (failingMarshaler) MarshalJSON() ([]byte, error) { return nil, errors.New("fail") }

// htmlEscapeGrowth returns by how many bytes json.HTMLEscape grows b.
func htmlEscapeGrowth(b []byte) int {
	n := 0
	for i, c := range b {
		switch {
		case c == '<' || c == '>' || c == '&':
			n += len(`\u003c`) - 1
		case c == 0xE2 && i+2 < len(b) && b[i+1] == 0x80 && b[i+2]&^1 == 0xA8: // U+2028 or U+2029
			n += len(`\u2028`) - len("\u2028")
		}
	}
	return n
}

// htmlSafeSet holds the ASCII characters that json.Marshal does not escape
// in strings.
var htmlSafeSet = func() (set [utf8.RuneSelf]bool) { //nolint:gochecknoglobals
	for c := ' '; c < utf8.RuneSelf; c++ {
		set[c] = c != '"' && c != '\\' && c != '<' && c != '>' && c != '&'
	}
	return set
}()

const hex = "0123456789abcdef"

// invalidUTF8 is what json.Marshal encodes each invalid UTF-8 byte in a string
// as. It is the escaped `\ufffd` for encoding/json v1, but the raw U+FFFD
// character when encoding/json is backed by v2 (GOEXPERIMENT=jsonv2, the
// default since Go 1.27).
var invalidUTF8 = func() string { //nolint:gochecknoglobals
	b, err := json.Marshal("\xff")
	if err != nil {
		panic(err)
	}
	return string(b[1 : len(b)-1])
}()

// appendJSONString appends s encoded as a JSON string, exactly like
// json.Marshal. It is adapted from appendString in encoding/json with
// escapeHTML set.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			if htmlSafeSet[b] {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			switch b {
			case '\\', '"':
				dst = append(dst, '\\', b)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0xF])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, invalidUTF8...)
			i += size
			start = i
			continue
		}
		if c == '\u2028' || c == '\u2029' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\', 'u', '2', '0', '2', hex[c&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	dst = append(dst, '"')
	return dst
}

// jsonStringLen returns len(appendJSONString(nil, s)) without encoding s.
func jsonStringLen(s string) int {
	n := len(`""`)
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch {
			case htmlSafeSet[b]:
				n++
			case b == '\\' || b == '"' || b == '\b' || b == '\f' || b == '\n' || b == '\r' || b == '\t':
				n += 2
			default:
				n += len(`\u0000`)
			}
			i++
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case c == utf8.RuneError && size == 1:
			n += len(invalidUTF8)
		case c == '\u2028' || c == '\u2029':
			n += len(`\u2028`)
		default:
			n += size
		}
		i += size
	}
	return n
}
