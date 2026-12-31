package handler

import (
	"cmp"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// agentToolUseRuns is how many finished runs the counts look back on.
const agentToolUseRuns = 20

// AgentToolUseItem is a skill or MCP server and the number of runs that used it.
// ID is empty for a server the agent has from outside the workspace library.
type AgentToolUseItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Runs int    `json:"runs"`
}

// AgentToolUseResponse lists visible, enabled skills and configured servers,
// plus any other server the runs called. Zero means no use was recorded: a tool that
// does not report how it opens skills or servers looks the same as no use.
type AgentToolUseResponse struct {
	Runs    int                `json:"runs"`
	Skills  []AgentToolUseItem `json:"skills"`
	Servers []AgentToolUseItem `json:"servers"`
}

var (
	toolUseSkillFile   = regexp.MustCompile(`([^/\\"'\s]+)/SKILL\.md`)
	toolUseNonSlug     = regexp.MustCompile(`[^a-z0-9]+`)
	toolUseSlugVariant = regexp.MustCompile(`-multica(-\d+)?$`)
)

// toolUseSlug makes names comparable. The daemon writes a skill under this slug,
// with a "-multica" suffix when the machine already has a skill of that name.
func toolUseSlug(name string) string {
	slug := strings.Trim(toolUseNonSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")
	return toolUseSlugVariant.ReplaceAllString(slug, "")
}

// toolUseCounts maps a slug to the runs that used it.
type toolUseCounts map[string]map[string]bool

func (c toolUseCounts) add(name, run string) {
	slug := toolUseSlug(name)
	if slug == "" {
		return
	}
	if c[slug] == nil {
		c[slug] = map[string]bool{}
	}
	c[slug][run] = true
}

// GetAgentToolUse handles GET /api/agents/{id}/tool-use. It reads run logs, so
// it answers only the people who may read the agent's tool details.
func (h *Handler) GetAgentToolUse(w http.ResponseWriter, r *http.Request) {
	a, ok := h.loadAgentForUser(w, r, chi.URLParam(r, "id"))
	if !ok || !h.canManageAgent(w, r, a) {
		return
	}
	fail := func(err error) {
		if writeQueryCancellation(w, r, err) {
			return
		}
		slog.Error("GetAgentToolUse failed", "error", err, "agent_id", uuidToString(a.ID))
		writeError(w, http.StatusInternalServerError, "failed to load what the agent uses")
	}
	calls, err := h.Queries.ListAgentToolUse(r.Context(), db.ListAgentToolUseParams{AgentID: a.ID, RunLimit: agentToolUseRuns})
	if err != nil {
		fail(err)
		return
	}
	servers, err := h.Queries.ListAgentMcpServers(r.Context(), a.ID)
	if err != nil {
		fail(err)
		return
	}

	runs, usedSkills, usedServers := map[string]bool{}, toolUseCounts{}, toolUseCounts{}
	serverNames := map[string]string{}
	for _, call := range calls {
		run := uuidToString(call.TaskID)
		runs[run] = true
		usedSkills.add(call.Skill, run)
		for _, file := range toolUseSkillFile.FindAllStringSubmatch(call.Reads, -1) {
			usedSkills.add(file[1], run)
		}
		usedServers.add(call.Server, run)
		serverNames[toolUseSlug(call.Server)] = call.Server
	}

	out := AgentToolUseResponse{Runs: len(runs), Skills: []AgentToolUseItem{}, Servers: []AgentToolUseItem{}}
	if h.canReadSkillSetup(r, a.WorkspaceID) {
		skills, err := h.Queries.ListAgentSkillSummaries(r.Context(), a.ID)
		if err != nil {
			fail(err)
			return
		}
		viewer, err := h.skillViewerFor(r, a.WorkspaceID)
		if err != nil {
			fail(err)
			return
		}
		for _, s := range skills {
			if s.Enabled && viewer.canViewSkill(skillAccessOfSummary(s.ID, s.CreatedBy, s.Visibility, s.VisibleTo)) {
				out.Skills = append(out.Skills, AgentToolUseItem{ID: uuidToString(s.ID), Name: s.Name, Runs: len(usedSkills[toolUseSlug(s.Name)])})
			}
		}
	}
	for _, s := range servers {
		slug := toolUseSlug(s.Name)
		if s.Enabled {
			out.Servers = append(out.Servers, AgentToolUseItem{ID: uuidToString(s.ID), Name: s.Name, Runs: len(usedServers[slug])})
			delete(usedServers, slug)
		}
	}
	for slug, used := range usedServers {
		out.Servers = append(out.Servers, AgentToolUseItem{Name: serverNames[slug], Runs: len(used)})
	}
	mostUsedFirst := func(x, y AgentToolUseItem) int {
		return cmp.Or(cmp.Compare(y.Runs, x.Runs), strings.Compare(x.Name, y.Name))
	}
	slices.SortFunc(out.Skills, mostUsedFirst)
	slices.SortFunc(out.Servers, mostUsedFirst)
	writeJSON(w, http.StatusOK, out)
}
