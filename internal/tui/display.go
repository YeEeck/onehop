package tui

import "strings"

// firstRegionalIndicator is U+1F1E6 REGIONAL INDICATOR SYMBOL LETTER A. The 26
// of them spell the country code of a flag: a pair is one flag.
const firstRegionalIndicator = 0x1F1E6

// isRegionalIndicator reports whether r is one of the twenty-six Regional
// Indicator letters a flag is built from.
func isRegionalIndicator(r rune) bool {
	return r >= firstRegionalIndicator && r <= firstRegionalIndicator+25
}

// displayText returns the text the screen draws for a node name or for a status
// message that names a node.
//
// Node names come from the 订阅, so they carry whatever decoration the provider
// put there: flags, emoji, symbols. Terminals do not agree on how many cells
// those take. The layout and Bubble Tea's renderer count a flag (🇭🇰, one
// grapheme cluster) as two cells; a terminal may instead draw each Regional
// Indicator as two cells — four for the flag. Then every column after the name
// sits too far to the right and the last column is cut off at the right edge,
// which is what WindTerm does under tmux. The app cannot see how the outer
// terminal renders a glyph through tmux, so the screen must not depend on it: it
// only draws glyphs every terminal counts the same way.
//
// A Regional Indicator pair becomes the two ASCII letters it stands for — the
// same two cells, and still the country the user is looking for — and every
// other emoji rune is dropped. ASCII, CJK, kana, hangul, full-width forms and the
// screen's own marks (— · ▸ ● ✗ …) stay: the terminals onehop runs in count those
// the one way the width model does.
func displayText(text string) string {
	var out strings.Builder
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if isRegionalIndicator(r) {
			// A flag is a pair; the two letters are the same two cells everywhere,
			// the flag glyph is not. A lone indicator means nothing.
			if i+1 < len(runes) && isRegionalIndicator(runes[i+1]) {
				out.WriteByte(byte('A' + (r - firstRegionalIndicator)))
				out.WriteByte(byte('A' + (runes[i+1] - firstRegionalIndicator)))
				i++
			}
			continue
		}
		if uncertainWidth(r) {
			continue
		}
		out.WriteRune(r)
	}
	if out.Len() == 0 && len(runes) > 0 {
		// Everything in the name was decoration: an empty cell would look like a
		// row without a name, so say that something is there.
		return "?"
	}
	return out.String()
}

// uncertainWidth reports whether terminals disagree on how many cells a rune
// takes: emoji and pictographs (two cells, one cell, or two two-cell letters),
// the variation selectors and joiners that build them, and the invisible
// formatting runes that move the cursor without showing.
func uncertainWidth(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF: // emoji, pictographs, tags
		return true
	case r >= 0x2600 && r <= 0x27BF: // misc symbols and dingbats (✈ ⚡ ✨ …)
		return true
	case r >= 0x2B00 && r <= 0x2BFF: // more symbols (⭐ …)
		return true
	case r >= 0x2300 && r <= 0x23FF: // ⌚ ⏰ ⌛ …
		return true
	case r >= 0xFE00 && r <= 0xFE0F: // variation selectors (emoji presentation)
		return true
	case r >= 0xE0100 && r <= 0xE01EF: // variation selectors supplement
		return true
	case r == 0x200D || r == 0x20E3: // zero-width joiner, combining keycap
		return true
	case r >= 0xE0020 && r <= 0xE007F: // tag characters a subdivision flag is built from
		return true
	case r >= 0x200B && r <= 0x200F, // zero-width spaces and bidi marks
		r >= 0x202A && r <= 0x202E,
		r >= 0x2060 && r <= 0x2064,
		r == 0xFEFF:
		return true
	}
	return false
}
