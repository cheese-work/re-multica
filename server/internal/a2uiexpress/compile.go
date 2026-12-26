// Package a2uiexpress compiles the subset of A2UI Express a dashboard page
// accepts into a standard A2UI v1.0 createSurface message. The subset is a
// Column of cards, each a component with a title and a named query. Data paths,
// functions and literals other than strings are refused.
package a2uiexpress

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/scanner"
)

// CardComponents are the components a card may be.
var CardComponents = []string{"Number", "Line", "Bar", "Table", "Status"}

const (
	maxSource = 8 << 10
	maxCards  = 20
)

// Surface is one A2UI v1.0 createSurface message.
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

type parser struct {
	s     scanner.Scanner
	tok   rune
	err   error
	cards map[string]Component
	root  []string
	anon  int
}

// Compile parses src. check refuses a query the page may not bind to; it runs
// for every card, including one the root does not list.
func Compile(src string, check func(query string) error) (Surface, error) {
	if len(src) > maxSource {
		return Surface{}, fmt.Errorf("the program is too long (%d bytes at most)", maxSource)
	}
	p := &parser{cards: map[string]Component{}}
	p.s.Init(strings.NewReader(src))
	p.s.Mode = scanner.ScanIdents | scanner.ScanStrings | scanner.ScanComments | scanner.SkipComments
	p.s.Whitespace |= 1 << ';'
	p.s.Error = func(_ *scanner.Scanner, msg string) { p.fail("%s", msg) }
	p.next()
	for p.err == nil && p.tok != scanner.EOF {
		p.statement()
	}
	if p.err != nil {
		return Surface{}, p.err
	}
	if len(p.root) == 0 || len(p.root) > maxCards {
		return Surface{}, fmt.Errorf("the program needs root = Column([...]) with 1 to %d cards", maxCards)
	}
	components := []Component{{ID: "root", Component: "Column", Children: p.root}}
	for _, id := range p.root {
		card, ok := p.cards[id]
		if !ok {
			return Surface{}, fmt.Errorf("root lists %q, which is not a card or is listed twice", id)
		}
		if err := check(card.Query); err != nil {
			return Surface{}, err
		}
		delete(p.cards, id)
		components = append(components, card)
	}
	for _, card := range p.cards {
		if err := check(card.Query); err != nil {
			return Surface{}, err
		}
	}
	return Surface{Version: "1.0", CreateSurface: CreateSurface{
		SurfaceID: "dashboard", CatalogID: "multica.ai:dashboard_v1", Components: components,
	}}, nil
}

func (p *parser) fail(format string, args ...any) {
	if p.err == nil {
		p.err = fmt.Errorf("line %d: "+format, append([]any{p.s.Line}, args...)...)
	}
}

func (p *parser) next() { p.tok = p.s.Scan() }

func (p *parser) accept(tok rune) bool {
	if p.tok != tok {
		return false
	}
	p.next()
	return true
}

func (p *parser) expect(tok rune) {
	if !p.accept(tok) {
		p.fail("expected %q, found %q", string(tok), p.s.TokenText())
	}
}

func (p *parser) ident() string {
	name := p.s.TokenText()
	if p.tok != scanner.Ident {
		p.fail("expected a name, found %q", name)
	}
	p.next()
	return name
}

func (p *parser) statement() {
	name := p.ident()
	p.expect('=')
	component := p.ident()
	p.expect('(')
	switch {
	case name != "root":
		p.card(name, component)
	case component != "Column" || p.root != nil:
		p.fail("root must be one Column([...])")
	default:
		p.expect('[')
		p.root = []string{}
		for p.err == nil && !p.accept(']') {
			p.root = append(p.root, p.child())
			if !p.accept(',') {
				p.expect(']')
				break
			}
		}
		p.expect(')')
	}
}

// child is a card's name, or a card written in place.
func (p *parser) child() string {
	name := p.ident()
	if !p.accept('(') {
		return name
	}
	p.anon++
	id := fmt.Sprintf("card%d", p.anon)
	p.card(id, name)
	return id
}

// card reads the arguments after "Component(": title and query, in that order
// or by name.
func (p *parser) card(id, component string) {
	if !slices.Contains(CardComponents, component) {
		p.fail("unknown component %q: use %s", component, strings.Join(CardComponents, ", "))
		return
	}
	var args [2]string
	names := []string{"title", "query"}
	for i := 0; p.err == nil && !p.accept(')'); i++ {
		at := i
		if p.tok == scanner.Ident {
			at = slices.Index(names, p.ident())
			p.expect('=')
		}
		value, err := unquote(p.s.TokenText())
		if p.tok != scanner.String || err != nil || at < 0 || at > 1 || args[at] != "" {
			p.fail("%s takes the strings title and query", component)
			return
		}
		args[at] = value
		p.next()
		if !p.accept(',') {
			p.expect(')')
			break
		}
	}
	if args[0] == "" || args[1] == "" {
		p.fail("%s takes the strings title and query", component)
	}
	if _, taken := p.cards[id]; taken || id == "root" {
		p.fail("%q is defined twice", id)
	}
	p.cards[id] = Component{ID: id, Component: component, Title: args[0], Query: args[1]}
}

func unquote(s string) (string, error) {
	if len(s) < 2 || s[0] != '"' {
		return "", errors.New("not a string")
	}
	return strconv.Unquote(s)
}
