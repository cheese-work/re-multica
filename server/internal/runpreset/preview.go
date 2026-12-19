// Package runpreset previews one agent's approved settings without changing
// the agent, dispatching a task, or loading server credentials.
package runpreset

import (
	"errors"
	"sort"
	"strings"
)

type Tier string

const (
	Eco      Tier = "eco"
	Balanced Tier = "balanced"
	Deep     Tier = "deep"
)

type Mode string

const (
	Read  Mode = "read"
	Write Mode = "write"
)

type Compute struct {
	Revision string
	Model    string
	Effort   string
}

// Policy comes from the trusted catalog. Allowed contains only combinations
// eligible for this caller, agent, runtime and budget. Servers is the
// intersection of workspace approvals and agent grants.
type Policy struct {
	Workspace, Agent, Runtime, Revision string
	Allowed                             map[Tier]Compute
	Limits                              Limits
	Servers                             map[string]Mode
	Required                            []string
}

type Selection struct {
	Workspace, Agent, Runtime, ExpectedPolicy string
	Tier                                      Tier
	Revision                                  string
}

type Server struct {
	ID   string `json:"id"`
	Mode Mode   `json:"mode"`
}

// Change describes one trusted preset layer. A nil Exact inherits, whereas
// a non-nil empty slice clears all optional servers.
type Change struct {
	Exact  []Server `json:"exact"`
	Add    []Server `json:"+add"`
	Remove []string `json:"-remove"`
}

type Result struct {
	Selection Selection
	Compute   Compute
	Servers   []Server
}

var (
	errSelection = errors.New("preset unavailable for this policy")
	errConflict  = errors.New("ambiguous server operation")
	errServer    = errors.New("server operation outside preset policy")
)

// Preview evaluates pinned layers in precedence order. The caller loads the
// immutable revision and its layers together after checking selection rights.
// The result is descriptive only. Claim must revalidate the current policy.
func Preview(p Policy, s Selection, base []Server, layers ...Change) (Result, error) {
	if !p.permits(s) {
		return Result{}, errSelection
	}
	c := p.Allowed[s.Tier]
	current := make(map[string]Mode, len(base))
	if err := p.apply(current, Change{Exact: base}); err != nil {
		return Result{}, err
	}
	for _, layer := range layers {
		if err := p.apply(current, layer); err != nil {
			return Result{}, err
		}
	}
	servers := make([]Server, 0, len(current))
	for id, mode := range current {
		servers = append(servers, Server{id, mode})
	}
	sort.Slice(servers, func(i, j int) bool { return servers[i].ID < servers[j].ID })
	return Result{Selection: s, Compute: c, Servers: servers}, nil
}

func (p Policy) permits(s Selection) bool {
	c, ok := p.Allowed[s.Tier]
	for _, id := range []string{p.Workspace, p.Agent, p.Runtime, p.Revision, c.Revision, c.Model, c.Effort} {
		if id == "" || strings.TrimSpace(id) != id {
			return false
		}
	}
	return ok && (s.Tier == Eco || s.Tier == Balanced || s.Tier == Deep) &&
		s.Workspace == p.Workspace && s.Agent == p.Agent && s.Runtime == p.Runtime &&
		s.ExpectedPolicy == p.Revision && s.Revision == c.Revision
}

func (p Policy) apply(current map[string]Mode, layer Change) error {
	add := layer.Add
	if layer.Exact != nil {
		if add != nil || layer.Remove != nil {
			return errConflict
		}
		clear(current)
		add = layer.Exact
	}
	seen := make(map[string]bool)
	for _, id := range layer.Remove {
		if id == "" || strings.TrimSpace(id) != id || seen[id] {
			return errConflict
		}
		seen[id] = true
		// A shared layer may remove a server absent on this agent.
		delete(current, id)
	}
	for _, server := range add {
		id := server.ID
		if id == "" || strings.TrimSpace(id) != id || seen[id] {
			return errConflict
		}
		seen[id] = true
		cap := p.Servers[id]
		if (cap != Read && cap != Write) || (server.Mode != Read && server.Mode != cap) {
			return errServer
		}
		current[id] = server.Mode
	}
	for _, id := range p.Required {
		if _, ok := current[id]; !ok {
			return errServer
		}
	}
	return nil
}
