package handler

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// foldSQL keeps ordinary projections on the built-in stable function.
func foldSQL(expr string) string {
	return "unaccent('unaccent'::regdictionary, " + expr + ")"
}

// foldParam evaluates a stable query parameter once per statement.
func foldParam(expr string) string {
	return "(SELECT " + foldSQL(expr) + ")"
}

// indexedFoldSQL matches the immutable expression used by the comment index.
func indexedFoldSQL(expr string) string { return "public.search_fold(" + expr + ")" }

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

// Only probe an OR of patterns when each arm has a usable word trigram.
func indexableSearchTerms(phrase string, terms []string) bool {
	patterns := []string{phrase}
	if len(terms) > 1 {
		patterns = append(patterns, terms...)
	}
	for _, pattern := range patterns {
		run, longest := 0, 0
		for _, r := range foldText(pattern) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				run++
				longest = max(longest, run)
			} else {
				run = 0
			}
		}
		if longest < 3 {
			return false
		}
	}
	return true
}
