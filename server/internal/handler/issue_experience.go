package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/experiencecard"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const experienceCardRequiredCode = "experience_card_required"
const experienceCardRequiredHint = "Save an experience card with multica issue experience-card <issue-id> --file card.json before moving to done."

var errExperienceCardRequired = errors.New(experienceCardRequiredHint)

type experienceWriter struct {
	AgentID string `json:"agent_id"`
	RunID   string `json:"run_id"`
}

type storedExperienceCard struct {
	Card    experiencecard.Card `json:"card"`
	Fresh   bool                `json:"fresh"`
	Writers []experienceWriter  `json:"writers,omitempty"`
}

func experienceExample() experiencecard.Card {
	return experiencecard.Card{
		Kind: "approach", Tried: "Run the focused regression against a disposable database.",
		Expected: "Reproduce the failure before applying the fix.",
		Happened: "The regression failed on the base and passed after the fix.",
		Result:   "works", AppliesTo: []experiencecard.Scope{{Kind: "area", Value: "issue workflow"}},
		Evidence: []string{"https://example.com/issues/42#test-result"}, RecheckOn: "2027-02-01",
	}
}

// The caller supplies the locked issue row (or the current snapshot for a batch
// dry run). Human and system transitions never require a card.
func checkExperienceClose(ctx context.Context, q *db.Queries, prev db.Issue, status string) error {
	actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
	if actor.kind != "agent" || status == "" || status == prev.Status {
		return nil
	}
	workspace, err := q.GetWorkspace(ctx, prev.WorkspaceID)
	if err != nil {
		return err
	}
	var settings struct {
		Enabled bool `json:"experience_close_gate"`
	}
	if json.Unmarshal(workspace.Settings, &settings) != nil || !settings.Enabled {
		return nil
	}
	category, err := issuestatus.CategoryWithError(ctx, q, prev.WorkspaceID, status)
	if err != nil || category != issuestatus.CategoryDone {
		return err
	}
	if prev.Status != "" && issuestatus.Category(ctx, q, prev.WorkspaceID, prev.Status) == issuestatus.CategoryDone {
		return nil
	}
	var stored storedExperienceCard
	if json.Unmarshal(prev.ExperienceCard, &stored) != nil || !stored.Fresh || stored.Card.Validate() != nil {
		return errExperienceCardRequired
	}
	return nil
}

func writeExperienceCloseError(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errExperienceCardRequired) {
		return false
	}
	example := experienceExample()
	raw, _ := json.Marshal(example)
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
		"code": experienceCardRequiredCode, "error": experienceCardRequiredHint + " Example: " + string(raw), "example": example,
	})
	return true
}

func (h *Handler) GetIssueExperienceCard(w http.ResponseWriter, r *http.Request) {
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	if len(issue.ExperienceCard) == 0 {
		writeError(w, http.StatusNotFound, "experience card not found")
		return
	}
	var stored storedExperienceCard
	if err := json.Unmarshal(issue.ExperienceCard, &stored); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to read experience card")
		return
	}
	writeJSON(w, http.StatusOK, stored.Card)
}

func (h *Handler) PutIssueExperienceCard(w http.ResponseWriter, r *http.Request) {
	if !h.allowCheckinWrite(w, r) {
		return
	}
	r = h.withWakeupActor(r)
	issue, ok := h.loadIssueForUser(w, r, chi.URLParam(r, "id"))
	if !ok {
		return
	}
	var card experiencecard.Card
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&card) != nil || decoder.Decode(new(any)) != io.EOF {
		writeError(w, http.StatusBadRequest, "expected one experience card object")
		return
	}
	if err := card.Validate(); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	err := h.storeExperienceCard(r, issue, card)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusNotFound, "issue not found")
	case err != nil:
		slog.ErrorContext(r.Context(), "experience card write failed", "issue_id", issue.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "failed to save experience card")
	default:
		writeJSON(w, http.StatusOK, card)
	}
}

func (h *Handler) storeExperienceCard(r *http.Request, issue db.Issue, card experiencecard.Card) error {
	ctx := r.Context()
	_, err := wakeupWrite(h, r, func(q *db.Queries) (struct{}, error) {
		current, err := q.LockIssueForQuestionStatus(ctx, db.LockIssueForQuestionStatusParams{ID: issue.ID, WorkspaceID: issue.WorkspaceID})
		if err != nil || current.ProjectID != issue.ProjectID {
			if err == nil {
				err = pgx.ErrNoRows
			}
			return struct{}{}, err
		}
		var stored storedExperienceCard
		if len(current.ExperienceCard) > 0 {
			if err := json.Unmarshal(current.ExperienceCard, &stored); err != nil {
				return struct{}{}, err
			}
		}
		category, err := issuestatus.CategoryWithError(ctx, q, current.WorkspaceID, current.Status)
		if err != nil {
			return struct{}{}, err
		}
		actor, _ := ctx.Value(wakeupActorKey{}).(wakeupActor)
		if actor.kind == "agent" {
			writer := experienceWriter{AgentID: actor.id, RunID: actor.task}
			if !slices.Contains(stored.Writers, writer) {
				stored.Writers = append(stored.Writers, writer)
			}
		}
		stored.Card = card
		stored.Fresh = category != issuestatus.CategoryDone
		raw, err := json.Marshal(stored)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, q.SetIssueExperienceCard(ctx, db.SetIssueExperienceCardParams{
			ID: issue.ID, WorkspaceID: issue.WorkspaceID, Card: raw,
		})
	})
	return err
}
