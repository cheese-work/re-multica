package handler

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type repositoryProject struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Repo   string `json:"repo"`
	Linked bool   `json:"linked"`
}

func (h *Handler) CreateProjectFromRepo(w http.ResponseWriter, r *http.Request) {
	h.createProject(w, r, true)
}

func (h *Handler) RepositoryProjects(w http.ResponseWriter, r *http.Request) {
	workspace, ok := parseUUIDOrBadRequest(w, h.resolveWorkspaceID(r), "workspace_id")
	if !ok {
		return
	}
	tx, err := h.TxStarter.Begin(r.Context())
	if err != nil {
		writeError(w, 500, "could not look up projects")
		return
	}
	defer tx.Rollback(r.Context())
	projects, ok := h.repositoryProjects(w, r, tx, workspace, r.URL.Query().Get("repo"))
	if ok {
		writeJSON(w, 200, projects)
	}
}

// The workspace and canonical GitHub identity are the durable retry key.
// Serialize checks with the existing create transaction, including reconciliation
// after a lost response. Manual creation may intentionally attach multiple links.
func (h *Handler) repositoryProjects(w http.ResponseWriter, r *http.Request, tx pgx.Tx, ws pgtype.UUID, source string) ([]repositoryProject, bool) {
	ctx := r.Context()
	user, ok := parseUUIDOrBadRequest(w, requestUserID(r), "user id")
	if !ok {
		return nil, false
	}
	q := h.Queries.WithTx(tx)
	owner, name, valid := parseGitHubOwnerRepo(source)
	if !valid || !canProposeWorkspaceRepo(ctx, q, ws, user) {
		writeError(w, 403, "workspace repository unavailable")
		return nil, false
	}
	fail := func() ([]repositoryProject, bool) {
		writeError(w, 500, "could not look up repository projects")
		return nil, false
	}
	// Also serialize competing titles for different repositories in this workspace.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "project-from-repo:"+uuidToString(ws)); err != nil {
		return fail()
	}
	var listed bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM workspace
 WHERE id=$1 AND repos @> jsonb_build_array(jsonb_build_object('url',$2::text)))`, ws, source).Scan(&listed); err != nil {
		return fail()
	}
	if !listed {
		writeError(w, 403, "workspace repository unavailable")
		return nil, false
	}
	rows, err := tx.Query(ctx, `SELECT p.id::text,p.title,COALESCE(rr.resource_ref->>'url','')
 FROM project p LEFT JOIN project_resource rr ON rr.workspace_id=p.workspace_id
 AND rr.project_id=p.id AND rr.resource_type='github_repo'
 WHERE p.workspace_id=$1 AND p.archived_at IS NULL AND (p.visibility='workspace' OR EXISTS (
 SELECT 1 FROM project_member m WHERE m.workspace_id=$1 AND m.project_id=p.id AND m.user_id=$2))
 ORDER BY p.id,rr.position`, ws, user)
	if err != nil {
		return fail()
	}
	defer rows.Close()
	projects := []repositoryProject{}
	for rows.Next() {
		var id, title, url string
		if rows.Scan(&id, &title, &url) != nil {
			return fail()
		}
		if len(projects) == 0 || projects[len(projects)-1].ID != id {
			projects = append(projects, repositoryProject{ID: id, Title: title})
		}
		p := &projects[len(projects)-1]
		if o, n, valid := parseGitHubOwnerRepo(url); valid && !p.Linked {
			p.Repo = o + "/" + n
			p.Linked = o == owner && n == name
		}
	}
	if rows.Err() != nil {
		return fail()
	}
	return projects, true
}

func (h *Handler) allowRepositoryCreate(w http.ResponseWriter, r *http.Request, tx pgx.Tx, ws pgtype.UUID, req CreateProjectRequest) bool {
	var repo githubRepoRef
	if len(req.Resources) != 1 || req.Resources[0].ResourceType != "github_repo" || json.Unmarshal(req.Resources[0].ResourceRef, &repo) != nil || strings.TrimSpace(req.Title) == "" {
		writeError(w, 400, "choose one GitHub repository and a project name")
		return false
	}
	projects, ok := h.repositoryProjects(w, r, tx, ws, repo.URL)
	if !ok {
		return false
	}
	for _, p := range projects {
		if p.Linked || strings.EqualFold(strings.TrimSpace(p.Title), strings.TrimSpace(req.Title)) {
			writeError(w, 409, "open the linked project or choose another name")
			return false
		}
	}
	return true
}
