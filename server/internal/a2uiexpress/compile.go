package a2uiexpress

import (
	"fmt"
	"strconv"
	"strings"
	"text/scanner"
)

type Surface struct {
	Version       string        `json:"version"`
	CreateSurface CreateSurface `json:"createSurface"`
}

type CreateSurface struct {
	SurfaceID  string      `json:"surfaceId"`
	CatalogID  string      `json:"catalogId"`
	Components []Component `json:"components"`
}

type Component struct {
	ID        string   `json:"id"`
	Component string   `json:"component"`
	Title     string   `json:"title,omitempty"`
	Query     string   `json:"query,omitempty"`
	Children  []string `json:"children,omitempty"`
}

type expressionReader struct {
	lexer scanner.Scanner
	token rune
	err   error
}

func (r *expressionReader) reject(message string) {
	if r.err == nil {
		r.err = fmt.Errorf("line %d: %s", r.lexer.Line, message)
	}
}

func (r *expressionReader) take(token rune) string {
	if r.err != nil {
		return ""
	}
	if r.token != token {
		r.reject("expected " + scanner.TokenString(token))
		return ""
	}
	value := r.lexer.TokenText()
	r.token = r.lexer.Scan()
	return value
}

// Compile accepts card declarations followed by a root Column. The caller
// authorizes every query, including queries on declarations outside the root.
func Compile(source string, authorize func(string) error) (Surface, error) {
	if authorize == nil {
		return Surface{}, fmt.Errorf("dashboard query policy is required")
	}
	var r expressionReader
	r.lexer.Init(strings.NewReader(source))
	r.lexer.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	r.lexer.Error = func(_ *scanner.Scanner, message string) { r.reject(message) }
	r.token = r.lexer.Scan()
	declarations := map[string]Component{}
	for r.err == nil && r.token != scanner.EOF {
		name := r.take(scanner.Ident)
		r.take('=')
		kind := r.take(scanner.Ident)
		if name == "root" {
			return r.column(kind, declarations, authorize)
		}
		if _, exists := declarations[name]; exists {
			r.reject("duplicate card " + name)
		}
		declarations[name] = r.readCard(name, kind, authorize)
		if r.token == ';' {
			r.take(';')
		}
	}
	r.reject("expected root Column")
	return Surface{}, r.err
}

func (r *expressionReader) readCard(id, kind string, authorize func(string) error) Component {
	switch kind {
	case "Number", "Line", "Bar", "Table", "Status":
	default:
		r.reject("unknown component " + strconv.Quote(kind))
	}
	r.take('(')
	fields := make(map[string]string, 2)
	for _, positional := range []string{"title", "query"} {
		field := positional
		if r.token == scanner.Ident {
			field = r.take(scanner.Ident)
			r.take('=')
		}
		if field != "title" && field != "query" || fields[field] != "" {
			r.reject("expected distinct title and query")
		}
		value, err := strconv.Unquote(r.take(scanner.String))
		if err != nil || strings.TrimSpace(value) == "" {
			r.reject("expected a nonempty string for " + field)
		}
		fields[field] = value
		if positional == "title" {
			r.take(',')
		}
	}
	r.take(')')
	if r.err == nil {
		if err := authorize(fields["query"]); err != nil {
			r.err = fmt.Errorf("line %d: %w", r.lexer.Line, err)
		}
	}
	return Component{ID: id, Component: kind, Title: fields["title"], Query: fields["query"]}
}

func (r *expressionReader) column(kind string, declared map[string]Component, authorize func(string) error) (Surface, error) {
	if kind != "Column" {
		r.reject("root must be a Column")
	}
	r.take('(')
	r.take('[')
	components := []Component{{ID: "root", Component: "Column"}}
	used := make(map[string]bool)
	for r.err == nil && r.token != ']' {
		if len(components) > 20 {
			r.reject("expected 1 to 20 cards")
			break
		}
		name := r.take(scanner.Ident)
		card, found := declared[name]
		if r.token == '(' {
			id := fmt.Sprintf("inline_%d", len(components))
			for declared[id].ID != "" || used[id] {
				id += "_"
			}
			card = r.readCard(id, name, authorize)
		} else if !found {
			r.reject("unknown card " + strconv.Quote(name))
		}
		if used[card.ID] {
			r.reject("card is referenced twice: " + card.ID)
		}
		used[card.ID] = true
		components[0].Children = append(components[0].Children, card.ID)
		components = append(components, card)
		if r.token != ',' {
			break
		}
		r.take(',')
	}
	r.take(']')
	r.take(')')
	if r.token == ';' {
		r.take(';')
	}
	if r.token != scanner.EOF || len(components) < 2 {
		r.reject("expected root Column with 1 to 20 cards and no trailing declarations")
	}
	if r.err != nil {
		return Surface{}, r.err
	}
	return Surface{
		Version:       "1.0",
		CreateSurface: CreateSurface{SurfaceID: "dashboard", CatalogID: "multica.ai:dashboard_v1", Components: components},
	}, nil
}
