package handler

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// foldSQL removes diacritics (đ included) from a SQL text expression. Search
// applies it to both sides of a comparison, so either spelling finds the other.
// Naming the dictionary skips a catalog lookup on every row.
func foldSQL(expr string) string {
	return "unaccent('unaccent'::regdictionary, " + expr + ")"
}

// foldParam folds a query parameter once per statement instead of once per row.
func foldParam(expr string) string {
	return "(SELECT " + foldSQL(expr) + ")"
}

// foldText is the Go twin of foldSQL(LOWER(x)), used to locate a match inside a
// snippet. It maps rune for rune, so positions in the result hold in s.
func foldText(s string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if r == 'đ' {
			return 'd'
		}
		parts := []rune(norm.NFD.String(string(r)))
		for _, mark := range parts[1:] {
			if !unicode.Is(unicode.Mn, mark) {
				return r
			}
		}
		return parts[0]
	}, s)
}
