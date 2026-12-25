package handler

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// foldSQL removes diacritics (đ included); naming the dictionary skips a lookup per row.
func foldSQL(expr string) string {
	return "unaccent('unaccent'::regdictionary, " + expr + ")"
}

// foldParam folds a query parameter once per statement instead of once per row.
func foldParam(expr string) string {
	return "(SELECT " + foldSQL(expr) + ")"
}

// escapeFolded escapes what unaccent later turns into a LIKE wildcard or escape.
var escapeFolded = strings.NewReplacer("％", `\％`, "﹪", `\﹪`, "＿", `\＿`, "＼", `\＼`, "﹨", `\﹨`, "∖", `\∖`)

// rankExactSpelling puts the query's own spelling first within each direct rank.
func rankExactSpelling(directRank string, terms int, comments bool) string {
	exact := make([]string, terms)
	for i := range exact {
		exact[i] = fmt.Sprintf("im.exact_%d", i)
		if comments {
			exact[i] = fmt.Sprintf("(%s OR COALESCE(cm.comment_exact_%d, FALSE))", exact[i], i)
		}
	}
	return fmt.Sprintf("(%s) * 2 + CASE WHEN %s THEN 0 ELSE 1 END", directRank, strings.Join(exact, " AND "))
}

// foldText is the rune-for-rune Go twin of foldSQL(LOWER(x)), for snippet positions.
func foldText(s string) string {
	return strings.Map(func(r rune) rune {
		r = unicode.ToLower(r)
		if r == 'đ' {
			return 'd'
		}
		parts := []rune(norm.NFD.String(string(r)))
		if slices.ContainsFunc(parts[1:], func(p rune) bool { return !unicode.Is(unicode.Mn, p) }) {
			return r
		}
		return parts[0]
	}, s)
}
