package exec

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestWriteOutputDeepSegments(t *testing.T) {
	value := strings.Repeat("a<", largeValueSize/2)
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}

	build := func(depth int) []byte {
		t.Helper()
		child := new(output)
		if err := child.writeScalar(value); err != nil {
			t.Fatal(err)
		}
		for i := range depth {
			parent := new(output)
			parent.WriteString(`{"next":`)
			parent.writeOutput(child)
			parent.WriteByte('}')
			if got, want := parent.Len(), len(encoded)+len(`{"next":}`)*(i+1); got != want {
				t.Fatalf("depth %d: Len() = %d, want %d", i+1, got, want)
			}
			child.Reset()
			child.WriteString("reused")
			child = parent
		}
		return child.bytes()
	}
	check := func(depth int, got []byte) {
		t.Helper()
		want := strings.Repeat(`{"next":`, depth) + string(encoded) + strings.Repeat("}", depth)
		if string(got) != want {
			t.Fatalf("depth %d: incorrect output", depth)
		}
		if cap(got) != len(got) {
			t.Fatalf("depth %d: capacity %d, length %d", depth, cap(got), len(got))
		}
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := build(512)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 24<<20 {
		t.Fatalf("512 levels allocated %d bytes; expected less than 24 MiB", allocated)
	}
	check(512, got)
	check(5000, build(5000))
}

func TestWriteOutputSegmentsAndReuse(t *testing.T) {
	largeJSON := json.RawMessage(`"` + strings.Repeat("x", largeValueSize) + `"`)
	var child, parent output
	child.WriteString("[")
	if err := child.writeScalar(largeJSON); err != nil {
		t.Fatal(err)
	}
	child.WriteString(",1]")
	parent.WriteString("[")
	parent.writeOutput(&child)
	child.Reset()
	child.WriteString(`"` + strings.Repeat("z", largeValueSize) + `"`)
	parent.WriteString(",")
	parent.writeOutput(&child)
	child.Reset()
	child.WriteString("overwritten")
	parent.WriteString("]")

	want := "[[" + string(largeJSON) + `,1],"` + strings.Repeat("z", largeValueSize) + `"]`
	if got := parent.Len(); got != len(want) {
		t.Fatalf("Len() = %d, want %d", got, len(want))
	}
	if got := string(parent.bytes()); got != want {
		t.Fatal("incorrect output after child reuse")
	}
	parent.Reset()
	parent.WriteString("null")
	if parent.Len() != 4 || string(parent.bytes()) != "null" {
		t.Fatal("incorrect output after reset")
	}
}

func BenchmarkWriteOutputDeepSegments(b *testing.B) {
	val := strings.Repeat("x", largeValueSize)
	for _, depth := range []int{500, 1000, 2000} {
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				child := new(output)
				if err := child.writeScalar(val); err != nil {
					b.Fatal(err)
				}
				for range depth {
					parent := new(output)
					parent.WriteByte('[')
					parent.writeOutput(child)
					parent.WriteByte(']')
					child = parent
				}
				_ = child.bytes()
			}
		})
	}
}

// FuzzWriteScalar checks that scalars are encoded exactly like json.Marshal
// encodes them, both below and above largeValueSize.
func FuzzWriteScalar(f *testing.F) {
	for _, s := range []string{
		"",
		"plain",
		"\"\\/\b\f\n\r\t\x00\x1f\x7f",
		`<a href="x">&amp;</a>`,
		"\u2028\u2029",
		"\xff\xfe \xed\xa0\x80 \xe2\x80",
		"日本語 🎉",
		` { "a" : [ 1 , "<\u2028>" ] } `,
		strings.Repeat("\x00", 12000),
		`"` + strings.Repeat("<", 11000) + `"`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		large := strings.Repeat(s+"\xe2", largeValueSize/(len(s)+1)+1)
		largeJSON := "[" + strings.Repeat(s+",", largeValueSize/(len(s)+1)+1) + "0]"
		for _, v := range []any{s, large, json.RawMessage(s), json.RawMessage(largeJSON)} {
			want, wantErr := json.Marshal(v)
			var o output
			o.WriteString("[")
			err := o.writeScalar(v)
			o.WriteString("]")
			if fmt.Sprint(err) != fmt.Sprint(wantErr) {
				t.Fatalf("%T %q: got error %v, want %v", v, v, err, wantErr)
			}
			if err == nil {
				segmented := len(o.segs) > 0
				got := o.bytes()
				if string(got) != "["+string(want)+"]" {
					t.Fatalf("%T %q: got %q, want [%q]", v, v, got, want)
				}
				// Large values must be encoded straight into a buffer of the exact size.
				if segmented && cap(got) != len(got) {
					t.Fatalf("%T %q: got capacity %d for %d bytes", v, v, cap(got), len(got))
				}
			}
		}
	})
}
