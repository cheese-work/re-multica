package util

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestStripJSONC(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want map[string]any
	}{
		{"line comment", "{\n// hi\n\"a\":1\n}", map[string]any{"a": float64(1)}},
		{"block comment", "{/* hi */\"a\":1}", map[string]any{"a": float64(1)}},
		{"trailing comma object", `{"a":1,}`, map[string]any{"a": float64(1)}},
		{"trailing comma nested", `{"a":{"b":1,},}`, map[string]any{"a": map[string]any{"b": float64(1)}}},
		{
			"comment-like text inside a string is preserved",
			`{"a":"http://x//y, /* not a comment */"}`,
			map[string]any{"a": "http://x//y, /* not a comment */"},
		},
		{"escaped quote in string", `{"a":"say \"//\" ok"}`, map[string]any{"a": `say "//" ok`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stripped, err := StripJSONC([]byte(tc.in))
			if err != nil {
				t.Fatalf("StripJSONC %q: %v", tc.in, err)
			}
			var got map[string]any
			if err := json.Unmarshal(stripped, &got); err != nil {
				t.Fatalf("unmarshal %q -> %q: %v", tc.in, stripped, err)
			}
			if fmt.Sprintf("%v", got) != fmt.Sprintf("%v", tc.want) {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

// A trailing comma that is NOT trailing must survive: blanking it would merge
// two array elements into one.
func TestStripJSONCKeepsSeparatorCommas(t *testing.T) {
	stripped, err := StripJSONC([]byte(`["a","b",]`))
	if err != nil {
		t.Fatal(err)
	}
	var got []any
	if err := json.Unmarshal(stripped, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("got %#v, want [a b]", got)
	}
}

// Repairing only a genuine trailing comma keeps malformed input malformed —
// a config the CLI would reject must not be silently accepted here.
func TestStripJSONCLeavesMalformedInputInvalid(t *testing.T) {
	for _, in := range []string{`[1,,,]`, `{"a":1,,}`, `[1,,2]`} {
		stripped, err := StripJSONC([]byte(in))
		if err != nil {
			continue
		}
		var got any
		if err := json.Unmarshal(stripped, &got); err == nil {
			t.Fatalf("%q must stay invalid, got %#v", in, got)
		}
	}
}

// Comments and the dropped comma are blanked, never deleted, so a parse-error
// offset still points at the byte the user wrote.
func TestStripJSONCPreservesByteLength(t *testing.T) {
	for _, in := range []string{
		"{\n  // c\n  \"a\": 1,\n}\n",
		`{/* block */"a":1,}`,
		`{"a":"// not a comment"}`,
		`{/**/"a":1}`,
		"{}",
	} {
		stripped, err := StripJSONC([]byte(in))
		if err != nil {
			t.Fatalf("StripJSONC %q: %v", in, err)
		}
		if got, want := len(stripped), len(in); got != want {
			t.Fatalf("%q: length %d, want %d (%q)", in, got, want, stripped)
		}
	}
}

// A file CodeBuddy itself rejects must not produce an inventory listing. The
// CLI answers "No MCP servers configured" for both of these; blanking an
// unterminated comment to EOF would instead have turned the first into valid
// JSON, and letting the opener's `*` double as the closer's would have made
// `/*/` a complete comment.
func TestStripJSONCRejectsUnterminatedBlockComment(t *testing.T) {
	cases := map[string]string{
		"unterminated":              `{"mcpServers":{}} /* oops`,
		"opener not closer":         `/*/ {"mcpServers":{}}`,
		"unterminated after opener": `/*`,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			if stripped, err := StripJSONC([]byte(in)); err == nil {
				t.Fatalf("%q must fail to parse, got %q", in, stripped)
			}
		})
	}
}

// The same input must reach the caller as a parse error, so the inventory
// surfaces the problem rather than silently reporting zero servers.
