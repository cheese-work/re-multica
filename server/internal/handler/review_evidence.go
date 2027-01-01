package handler

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

const (
	reviewEvidenceUnused = time.Hour
	// A merge that could not be proven clean is checked again, because a local
	// failure or a signature GitHub verifies late can refuse a clean merge.
	reviewEvidenceRefused = 30 * time.Minute
)

// reviewEvidenceUse says how old confirmed evidence may be, and whether the
// caller has time to read GitHub.
type reviewEvidenceUse struct {
	maxAge time.Duration
	read   bool
}

var (
	// Queue routing confirms head, base and labels with one read when needed.
	reviewEvidenceForSweep = reviewEvidenceUse{maxAge: 2 * time.Minute, read: true}
	// A claim shares a few seconds with other claims, so it never reads GitHub.
	reviewEvidenceForClaim = reviewEvidenceUse{maxAge: 5 * time.Minute}
	// The start is the last gate, so it always confirms the live pull request.
	reviewEvidenceForStart = reviewEvidenceUse{read: true}
)

var errReviewEvidencePending = errors.New("review evidence is not read yet")

type reviewMergeKey struct {
	prID         pgtype.UUID
	commit, base string
}

type reviewMergeProof struct {
	clean  bool
	readAt time.Time
}

type keptReviewSource struct {
	agentReviewSource
	readAt, confirmedAt time.Time
}

// reviewEvidenceStore keeps what GitHub returned for the pull requests under
// review. A source is used only for its exact head, base and item counts, and a
// merge proof only for its exact commit and base. Errors are never kept. Author
// labs are not kept: they are resolved from the runs at each decision. A nil
// store keeps nothing.
type reviewEvidenceStore struct {
	mu        sync.Mutex
	sources   map[pgtype.UUID]keptReviewSource
	merges    map[reviewMergeKey]reviewMergeProof
	preparing map[pgtype.UUID]bool
}

func newReviewEvidenceStore() *reviewEvidenceStore {
	return &reviewEvidenceStore{sources: map[pgtype.UUID]keptReviewSource{}, merges: map[reviewMergeKey]reviewMergeProof{},
		preparing: map[pgtype.UUID]bool{}}
}

// recent returns evidence for head that GitHub confirmed within maxAge.
func (s *reviewEvidenceStore) recent(prID pgtype.UUID, head string, maxAge time.Duration) (agentReviewSource, bool) {
	if s == nil {
		return agentReviewSource{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept, ok := s.sources[prID]
	return kept.agentReviewSource, ok && kept.meta.Head.SHA == head && time.Since(kept.confirmedAt) < maxAge
}

// confirm returns the kept evidence with the labels of a live read that still
// has the same head and base.
func (s *reviewEvidenceStore) confirm(prID pgtype.UUID, live agentReviewPRMeta) (agentReviewSource, bool) {
	if s == nil {
		return agentReviewSource{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	kept, ok := s.sources[prID]
	if !ok || kept.meta.Head != live.Head || kept.meta.Base != live.Base || kept.meta.Commits != live.Commits || kept.meta.Changed != live.Changed ||
		(kept.refused && time.Since(kept.readAt) >= reviewEvidenceRefused) {
		return agentReviewSource{}, false
	}
	kept.meta, kept.confirmedAt = live, time.Now()
	s.sources[prID] = kept
	return kept.agentReviewSource, true
}

func (s *reviewEvidenceStore) keep(prID pgtype.UUID, source agentReviewSource) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, kept := range s.sources {
		if now.Sub(kept.confirmedAt) >= reviewEvidenceUnused {
			delete(s.sources, id)
		}
	}
	for key, proof := range s.merges {
		if _, used := s.sources[key.prID]; !used && now.Sub(proof.readAt) >= reviewEvidenceUnused {
			delete(s.merges, key)
		}
	}
	s.sources[prID] = keptReviewSource{source, now, now}
}

func (s *reviewEvidenceStore) merge(key reviewMergeKey) (clean, known bool) {
	if s == nil {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	proof, known := s.merges[key]
	return proof.clean, known && (proof.clean || time.Since(proof.readAt) < reviewEvidenceRefused)
}

func (s *reviewEvidenceStore) keepMerge(key reviewMergeKey, clean bool) {
	if s == nil || !agentReviewSHA.MatchString(key.commit) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merges[key] = reviewMergeProof{clean, time.Now()}
}

// prepareOnce reports whether the caller may read evidence for this review in
// the background. Without a free place the next sweep reads it.
func (s *reviewEvidenceStore) prepareOnce(taskID pgtype.UUID) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preparing[taskID] || len(s.preparing) >= 2*reviewSweepWorkers {
		return false
	}
	s.preparing[taskID] = true
	return true
}

func (s *reviewEvidenceStore) prepared(taskID pgtype.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.preparing, taskID)
}

func (h *Handler) reviewSource(ctx context.Context, pr db.GithubPullRequest, head string, use reviewEvidenceUse) (agentReviewSource, error) {
	if source, ok := h.reviewEvidence.recent(pr.ID, head, use.maxAge); ok {
		return source, nil
	}
	if !use.read {
		return agentReviewSource{}, errReviewEvidencePending
	}
	return readAgentReviewSource(ctx, h.PRRefresh.Client(), pr, h.reviewEvidence)
}
