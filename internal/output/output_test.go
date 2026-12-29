package output

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := []struct{ in, want string }{
		{"nginx: worker", "nginx: worker"},
		{"café 日本", "café 日本"},
		{"\x1b[31mred", `\x1b[31mred`},
		{"a\r\nb\t", `a\x0d\x0ab\x09`},
		{"\u009b2J", `\u{9b}2J`},
		{"abc\u202ecba", `abc\u{202e}cba`},
		{"bad\xff", `bad\xff`},
	}
	for _, tt := range tests {
		if got := Clean(tt.in); got != tt.want {
			t.Errorf("Clean(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCleanLines(t *testing.T) {
	if got, want := CleanLines("a\tb\r\n\x1b[2J\rc\n"), "a\tb\n\\x1b[2J\\x0dc\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestJSONLine(t *testing.T) {
	var b bytes.Buffer
	if err := JSONLine(&b, "k", map[string]string{"a": "x\ny"}); err != nil {
		t.Fatal(err)
	}
	if want := `{"schema_version":1,"kind":"k","data":{"a":"x\ny"},"warnings":[]}` + "\n"; b.String() != want {
		t.Errorf("got %q", b.String())
	}
}

func FuzzClean(f *testing.F) {
	f.Add("\x1b]0;title\x07 \u202e \xff")
	f.Fuzz(func(t *testing.T, s string) {
		got := Clean(s)
		if !utf8.ValidString(got) || strings.IndexFunc(got, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			t.Errorf("Clean(%q) = %q is not safe", s, got)
		}
	})
}

func TestJSONIsSafeForTerminalsAndKeepsData(t *testing.T) {
	const in = "\x1b[0m \u009b \u202e \U000e0001 <&> 日本"
	var b bytes.Buffer
	if err := JSON(&b, "k", in); err != nil {
		t.Fatal(err)
	}
	for _, r := range b.String() {
		if r != '\n' && !unicode.IsPrint(r) {
			t.Errorf("output contains %U", r)
		}
	}
	if !strings.Contains(b.String(), "<&>") {
		t.Error("HTML characters should not be escaped")
	}
	var got struct{ Data string }
	if err := json.Unmarshal(b.Bytes(), &got); err != nil || got.Data != in {
		t.Errorf("round trip = %q, %v", got.Data, err)
	}
}
