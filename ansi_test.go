package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestAnsi(t *testing.T) {
	const green = `<span style="color:#116329;">`
	for _, test := range []struct{ in, want string }{
		{"plain <b> & text", "plain &lt;b&gt; &amp; text"},
		{"\x1b[32mok\x1b[0m, done", green + "ok</span>, done"},
		{"\x1b[32mok\x1b[m!", green + "ok</span>!"},
		{"\x1b[1;4;32m<x>\x1b[39;22;24my", `<span style="color:#116329;font-weight:bold;text-decoration:underline;">&lt;x&gt;</span>y`},
		{"\x1b[38;5;196mr\x1b[38;5;240mg\x1b[38;2;1;2;3mb", `<span style="color:#ff0000;">r</span><span style="color:#585858;">g</span><span style="color:#010203;">b</span>`},
		{"\x1b[38;5;999mx\x1b[38mx\x1b[999mx", "xxx"},
		{"a\x1b[2K\x1b[1Gb", "ab"},
		{"\x1b]8;;https://x.y\x1b\\link\x1b]8;;\a", "link"},
		{"\x1b[32\nkept", "\nkept"},
		{"\x1b", ""},
		{"\x1b[32må✓\x1b(B\x1b[m", green + "å✓</span>"},
	} {
		// Any split must give the same result.
		for cut := range len(test.in) + 1 {
			var a ansiWriter
			got := a.convert(test.in[:cut]) + a.convert(test.in[cut:])
			if joinSpans(got) != joinSpans(test.want) {
				t.Errorf("%q cut at %d: got %s, want %s", test.in, cut, got, test.want)
			}
		}
	}
}

var spanPattern = regexp.MustCompile(`<span style="[^"]*">([^<]*)</span>`)

// joinSpans splits spans into single characters.
func joinSpans(s string) string {
	return spanPattern.ReplaceAllStringFunc(s, func(span string) string {
		m := spanPattern.FindStringSubmatchIndex(span)
		var out strings.Builder
		for _, c := range regexp.MustCompile(`&[a-z]+;|.`).FindAllString(span[m[2]:m[3]], -1) {
			out.WriteString(span[:m[2]] + c + "</span>")
		}
		return out.String()
	})
}

func TestAnsiNeverEnds(t *testing.T) {
	var a ansiWriter
	a.convert("\x1b]" + strings.Repeat("x", ansiMaxPending))
	if len(a.pending) != 0 {
		t.Errorf("held back %d bytes", len(a.pending))
	}
}

func FuzzAnsi(f *testing.F) {
	f.Add("\x1b[1;31m<script>\x1b[0m", 4)
	f.Fuzz(func(t *testing.T, in string, cut int) {
		if cut < 0 || cut > len(in) {
			return
		}
		var a ansiWriter
		got := a.convert(in[:cut]) + a.convert(in[cut:])
		if rest := regexp.MustCompile(`<span style="[-a-z0-9:#;.]*">|</span>`).ReplaceAllString(got, ""); strings.ContainsAny(rest, "<>\"\x1b") {
			t.Errorf("unsafe output: %q", got)
		}
	})
}
