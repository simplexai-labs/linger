package voicequicknotes

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	hanconv "github.com/fhluo/hanconv/go"
)

var closingQuote = map[string]string{
	`"`: `"`, "'": "'", "\u2018": "\u2019", "\u201c": "\u201d",
	"\u300c": "\u300d", "\u300e": "\u300f", "\u00ab": "\u00bb",
	"\u2039": "\u203a", "\uff02": "\uff02", "\uff07": "\uff07",
}

// Match Markdown before quotes and stop bare URLs at closing or fullwidth punctuation.
var proseToken = regexp.MustCompile(`(?i)\[\[[^\]]+\]\]|\x60+[^\x60]+\x60+|\[[^\]]*\]\([^)]+\)|\b[a-z][a-z0-9+.-]*://[^\s<>\x60"'\p{Pe}\p{Pi}\p{Pf}\x{3000}-\x{303f}\x{ff00}-\x{ffef}]+|["'\p{Pi}\p{Pf}\x{300c}-\x{300f}\x{ff02}\x{ff07}]`)

// A quote between two ideographs can delimit a quotation without spaces.
func inWord(text string, start, end int) bool {
	word := func(r rune) bool {
		return !unicode.Is(unicode.Ideographic, r) && (unicode.IsLetter(r) || unicode.IsNumber(r))
	}
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	after, _ := utf8.DecodeRuneInString(text[end:])
	return word(before) && word(after)
}

func simplify(text string) string {
	type quote struct {
		close        string
		start, spans int
	}
	var quotes []quote
	var spans [][2]int
	for _, match := range proseToken.FindAllStringIndex(text, -1) {
		start, end := match[0], match[1]
		value := text[start:end]
		if (value == "'" || value == "\u2019") && inWord(text, start, end) {
			continue
		}
		if n := len(quotes); n > 0 && quotes[n-1].close == value {
			// Only a matched pair protects its contents, including any nested spans.
			open := quotes[n-1]
			quotes = quotes[:n-1]
			spans = append(spans[:open.spans], [2]int{open.start, end})
		} else if closer, ok := closingQuote[value]; ok {
			quotes = append(quotes, quote{closer, start, len(spans)})
		} else if utf8.RuneCountInString(value) > 1 {
			spans = append(spans, [2]int{start, end})
		}
	}
	var out strings.Builder
	cursor := 0
	for _, span := range spans {
		out.WriteString(hanconv.T2S(text[cursor:span[0]]))
		out.WriteString(text[span[0]:span[1]])
		cursor = span[1]
	}
	out.WriteString(hanconv.T2S(text[cursor:]))
	return out.String()
}
