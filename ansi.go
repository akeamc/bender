package main

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Readable on a white page.
var ansiColors = [16]string{
	"#24292f", "#cf222e", "#116329", "#7d4e00", "#0550ae", "#8250df", "#1b7c83", "#6e7781",
	"#57606a", "#a40e26", "#1a7f37", "#9a6700", "#0969da", "#a475f9", "#3192aa", "#8c959f",
}

// Longer sequences are printed as text.
const ansiMaxPending = 4096

// ansiWriter turns terminal colors into HTML.
type ansiWriter struct {
	pending string // An unfinished sequence or character
	style   ansiStyle
}

type ansiStyle struct {
	fg, bg                       string
	bold, dim, italic, underline bool
}

func (s ansiStyle) css() string {
	var css strings.Builder
	if s.fg != "" {
		css.WriteString("color:" + s.fg + ";")
	}
	if s.bg != "" {
		css.WriteString("background:" + s.bg + ";")
	}
	if s.bold {
		css.WriteString("font-weight:bold;")
	}
	if s.dim {
		css.WriteString("opacity:.7;")
	}
	if s.italic {
		css.WriteString("font-style:italic;")
	}
	if s.underline {
		css.WriteString("text-decoration:underline;")
	}
	return css.String()
}

// convert keeps its state between chunks.
func (a *ansiWriter) convert(chunk string) string {
	text := a.pending + chunk
	a.pending = ""

	var out strings.Builder
	for text != "" {
		start := strings.IndexByte(text, '\x1b')
		if start < 0 {
			whole := len(text) - partialRune(text)
			a.writeText(&out, text[:whole])
			a.pending = text[whole:]
			break
		}
		a.writeText(&out, text[:start])
		text = text[start:]

		size := ansiLength(text)
		if size == 0 {
			if len(text) < ansiMaxPending {
				a.pending = text
				break
			}
			size = 1
		}
		if strings.HasPrefix(text, "\x1b[") && text[size-1] == 'm' {
			a.style.apply(text[2 : size-1])
		}
		text = text[size:]
	}
	return out.String()
}

func (a *ansiWriter) writeText(out *strings.Builder, text string) {
	if text == "" {
		return
	}
	css := a.style.css()
	if css != "" {
		out.WriteString(`<span style="` + css + `">`)
	}
	out.WriteString(html.EscapeString(text))
	if css != "" {
		out.WriteString("</span>")
	}
}

// ansiLength returns 0 for an unfinished sequence.
func ansiLength(text string) int {
	if len(text) < 2 {
		return 0
	}
	switch text[1] {
	case '[': // Ends at the first letter or symbol
		for i := 2; i < len(text); i++ {
			if text[i] >= 0x40 && text[i] <= 0x7e {
				return i + 1
			}
			if text[i] < 0x20 || text[i] > 0x7e {
				return i // Broken; keep the rest
			}
		}
		return 0
	case ']': // Links and titles
		for i := 2; i < len(text); i++ {
			if text[i] == '\a' {
				return i + 1
			}
			if text[i] == '\x1b' {
				if i+1 == len(text) {
					return 0
				}
				if text[i+1] == '\\' {
					return i + 2
				}
				return i
			}
		}
		return 0
	case '(': // Character set
		if len(text) < 3 {
			return 0
		}
		return 3
	default:
		return 1
	}
}

// partialRune counts bytes of a cut-off character.
func partialRune(text string) int {
	for n := 1; n <= min(len(text), utf8.UTFMax-1); n++ {
		if tail := text[len(text)-n:]; utf8.RuneStart(tail[0]) {
			if utf8.FullRuneInString(tail) {
				return 0
			}
			return n
		}
	}
	return 0
}

func (s *ansiStyle) apply(params string) {
	var codes []int
	for _, p := range strings.FieldsFunc(params+";", func(r rune) bool { return r == ';' || r == ':' }) {
		n, err := strconv.Atoi(p)
		if err != nil {
			return
		}
		codes = append(codes, n)
	}
	if len(codes) == 0 {
		codes = []int{0}
	}

	for i := 0; i < len(codes); i++ {
		switch c := codes[i]; {
		case c == 0:
			*s = ansiStyle{}
		case c == 1:
			s.bold = true
		case c == 2:
			s.dim = true
		case c == 3:
			s.italic = true
		case c == 4:
			s.underline = true
		case c == 22:
			s.bold, s.dim = false, false
		case c == 23:
			s.italic = false
		case c == 24:
			s.underline = false
		case c >= 30 && c <= 37:
			s.fg = ansiColors[c-30]
		case c >= 90 && c <= 97:
			s.fg = ansiColors[c-90+8]
		case c >= 40 && c <= 47:
			s.bg = ansiColors[c-40]
		case c >= 100 && c <= 107:
			s.bg = ansiColors[c-100+8]
		case c == 39:
			s.fg = ""
		case c == 49:
			s.bg = ""
		case c == 38 || c == 48:
			color, used := longColor(codes[i+1:])
			if used == 0 {
				return
			}
			if c == 38 {
				s.fg = color
			} else {
				s.bg = color
			}
			i += used
		}
	}
}

// longColor reads a 256-color or RGB value.
func longColor(codes []int) (string, int) {
	for _, c := range codes[:min(len(codes), 4)] {
		if c < 0 || c > 255 {
			return "", 0
		}
	}
	if len(codes) >= 4 && codes[0] == 2 {
		return fmt.Sprintf("#%02x%02x%02x", codes[1], codes[2], codes[3]), 4
	}
	if len(codes) < 2 || codes[0] != 5 {
		return "", 0
	}
	switch n := codes[1]; {
	case n < 16:
		return ansiColors[n], 2
	case n >= 232:
		gray := 8 + 10*(n-232)
		return fmt.Sprintf("#%02x%02x%02x", gray, gray, gray), 2
	default:
		n -= 16
		level := func(v int) int {
			if v == 0 {
				return 0
			}
			return 55 + 40*v
		}
		return fmt.Sprintf("#%02x%02x%02x", level(n/36), level(n/6%6), level(n%6)), 2
	}
}
