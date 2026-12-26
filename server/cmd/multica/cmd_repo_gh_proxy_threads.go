package main

import (
	"strconv"
	"strings"
)

// Recognize only self-contained thread resolution documents. Unsupported
// syntax keeps the existing credential path, including every other mutation.
func graphQLReviewThreadIDs(args []string) []string {
	fields, ok := ghGraphQLFields(args)
	if !ok {
		return nil
	}
	var ts []string
	for _, t := range graphQLToken.FindAllString(fields["query"], -1) {
		if !strings.HasPrefix(t, "#") {
			ts = append(ts, t)
		}
	}
	i := 0
	take := func(s string) bool {
		if i < len(ts) && ts[i] == s {
			i++
			return true
		}
		return false
	}
	if !take("mutation") {
		return nil
	}
	if i < len(ts) && ts[i] != "(" && ts[i] != "{" {
		i++
	} // operation name
	if take("(") {
		for i < len(ts) && ts[i] != ")" {
			if !strings.HasPrefix(ts[i], "$") {
				return nil
			}
			i++
			if !take(":") || !take("ID") {
				return nil
			}
			take("!")
		}
		if !take(")") {
			return nil
		}
	}
	if !take("{") {
		return nil
	}
	var ids []string
	for i < len(ts) && ts[i] != "}" {
		if i+1 < len(ts) && ts[i+1] == ":" {
			i += 2
		} // field alias
		if !take("resolveReviewThread") && !take("unresolveReviewThread") {
			return nil
		}
		if !take("(") || !take("input") || !take(":") || !take("{") || !take("threadId") || !take(":") || i >= len(ts) {
			return nil
		}
		value := ts[i]
		i++
		var id string
		if strings.HasPrefix(value, "$") {
			id = fields[value[1:]]
		} else {
			id, _ = strconv.Unquote(value)
		}
		if id == "" || strings.HasPrefix(id, "@") || strings.ContainsAny(id, "{}\r\n") {
			return nil
		}
		ids = append(ids, id)
		if len(ids) > 20 || !take("}") || !take(")") || !take("{") {
			return nil
		}
		// Only the ordinary scalar result selections; no fragments, directives,
		// arguments or additional root fields can hide another operation.
		for i < len(ts) && ts[i] != "}" {
			if take("clientMutationId") {
				continue
			}
			if !take("thread") || !take("{") {
				return nil
			}
			count := 0
			for take("id") || take("isResolved") {
				count++
			}
			if count == 0 || !take("}") {
				return nil
			}
		}
		if !take("}") {
			return nil
		}
	}
	if !take("}") || i != len(ts) || len(ids) == 0 {
		return nil
	}
	return ids
}
