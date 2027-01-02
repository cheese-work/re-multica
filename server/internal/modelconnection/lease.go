package modelconnection

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// Selected reports whether a run must use the workspace default. Health and
// key availability are checked after selection so a broken connection cannot
// silently expose the run to the machine's provider account.
func (s *Service) Selected(ctx context.Context, workspace, runtime pgtype.UUID) (bool, error) {
	if s == nil {
		return false, nil
	}
	var selected bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM model_connection WHERE workspace_id=$1 AND runtime_id=$2 AND enabled)`,
		workspace, runtime).Scan(&selected)
	return selected, err
}

func tokenDigest(token string) []byte {
	digest := sha256.Sum256([]byte(token))
	return digest[:]
}

// Open authorizes inference for an already-started claim. A consumed claim
// cannot be reopened, including after expiration or a lost response.
func (s *Service) Open(ctx context.Context, workspace, runtime, task pgtype.UUID, claim time.Time, workspaceID string) (string, error) {
	if s.upstream == "" || !s.keys.HasKey() {
		return "", errors.New("model connection is unavailable")
	}
	var revision int64
	var sealed []byte
	err := s.db.QueryRow(ctx, `
		SELECT c.revision, c.credential FROM model_connection c JOIN agent_runtime r
		  ON r.id=c.runtime_id AND r.workspace_id=c.workspace_id AND r.pilot_generation=c.pilot_generation
		WHERE c.workspace_id=$1 AND c.runtime_id=$2 AND c.enabled AND r.profile_id IS NULL AND r.provider='claude'
		  AND (c.key_saved_at IS NULL OR (`+passedChecks+`))`,
		workspace, runtime).Scan(&revision, &sealed)
	if err != nil {
		return "", err
	}
	key, err := s.keys.Open(s.aad(workspaceID), sealed)
	if err != nil {
		return "", err
	}
	clear(key)
	token := rand.Text()
	var opened pgtype.UUID
	err = s.db.QueryRow(ctx, `
		WITH RECURSIVE lineage AS (
			SELECT id, COALESCE(retry_of_task_id, rerun_of_task_id) AS parent
			FROM agent_task_queue WHERE id=$1 AND runtime_id=$3 AND dispatched_at=$4 AND status='running'
			UNION
			SELECT t.id, COALESCE(t.retry_of_task_id, t.rerun_of_task_id)
			FROM lineage l JOIN agent_task_queue t ON t.id=l.parent
		), budget AS (
			INSERT INTO model_run_budget (run_id, workspace_id)
			SELECT id, $2 FROM lineage WHERE parent IS NULL
			ON CONFLICT (run_id) DO NOTHING
		)
		INSERT INTO model_run_lease (task_id, workspace_id, runtime_id, claim_at,
			connection_revision, budget_id, token_digest, expires_at)
		SELECT $1, $2, $3, $4, $5, id, $6, clock_timestamp()+interval '2 minutes'
		FROM lineage WHERE parent IS NULL
		ON CONFLICT (task_id) DO UPDATE
		SET workspace_id=EXCLUDED.workspace_id, runtime_id=EXCLUDED.runtime_id, claim_at=EXCLUDED.claim_at,
		    connection_revision=EXCLUDED.connection_revision, token_digest=EXCLUDED.token_digest,
		    budget_id=EXCLUDED.budget_id,
		    issued_at=clock_timestamp(), expires_at=EXCLUDED.expires_at, closed=false
		WHERE model_run_lease.claim_at < EXCLUDED.claim_at
		RETURNING task_id`, task, workspace, runtime, claim, revision, tokenDigest(token)).Scan(&opened)
	if err != nil {
		return "", err
	}
	if _, err := s.active(ctx, tokenDigest(token)); err != nil {
		return "", err
	}
	return token, nil
}

// Both the authenticated supervisor and every inference dispatch check the
// current task claim and pilot enrollment in the database. Revoke and expiry
// therefore also apply across replicas.
const activeLease = `
	FROM model_run_lease l
	JOIN agent_task_queue t ON t.id=l.task_id AND t.runtime_id=l.runtime_id
	  AND t.dispatched_at=l.claim_at AND t.status='running'
	JOIN model_connection c ON c.workspace_id=l.workspace_id AND c.runtime_id=l.runtime_id
	  AND c.revision=l.connection_revision AND c.enabled
	JOIN agent_runtime r ON r.id=l.runtime_id AND r.workspace_id=c.workspace_id
	  AND r.pilot_generation=c.pilot_generation
	WHERE l.token_digest=$1 AND NOT l.closed AND l.expires_at>clock_timestamp()
	  AND l.issued_at+interval '8 hours'>clock_timestamp()`

type lease struct {
	workspace  string
	credential []byte
	budget     pgtype.UUID
	task       pgtype.UUID
	claim      time.Time
}

func (s *Service) active(ctx context.Context, digest []byte) (lease, error) {
	var l lease
	err := s.db.QueryRow(ctx, `SELECT l.workspace_id::text, c.credential, l.budget_id, l.task_id, l.claim_at`+activeLease,
		digest).Scan(&l.workspace, &l.credential, &l.budget, &l.task, &l.claim)
	return l, err
}

func (s *Service) Renew(ctx context.Context, task, runtime pgtype.UUID, claim time.Time, token string) error {
	tag, err := s.db.Exec(ctx, `
		UPDATE model_run_lease SET expires_at=LEAST(clock_timestamp()+interval '2 minutes', issued_at+interval '8 hours')
		WHERE task_id=$2 AND runtime_id=$3 AND claim_at=$4 AND token_digest=$1 AND NOT closed
		  AND expires_at>clock_timestamp() AND EXISTS (SELECT 1`+activeLease+` AND l.task_id=$2)`,
		tokenDigest(token), task, runtime, claim)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Service) Close(ctx context.Context, task, runtime pgtype.UUID, claim time.Time, token string) error {
	_, err := s.db.Exec(ctx, `
		UPDATE model_run_lease SET closed=true WHERE token_digest=$1 AND task_id=$2 AND runtime_id=$3 AND claim_at=$4`,
		tokenDigest(token), task, runtime, claim)
	return err
}

func (s *Service) RecordAttempt(ctx context.Context, task pgtype.UUID, claim time.Time, model string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO model_run_attempt (task_id, claim_at, model)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, task, claim, model)
	return err
}

type RunModelSource struct {
	Source   string  `json:"source"`
	Model    *string `json:"model"`
	Requests *int    `json:"requests"`
	Charge   *int64  `json:"charge_microusd"`
}

func (s *Service) Source(ctx context.Context, task pgtype.UUID) (RunModelSource, error) {
	var source RunModelSource
	if s == nil {
		return source, nil
	}
	err := s.db.QueryRow(ctx, `SELECT 'multica', a.model,
		CASE WHEN a.pending=0 THEN a.requests END, CASE WHEN a.pending=0 THEN a.charge_microusd END
		FROM agent_task_queue t LEFT JOIN model_run_attempt a ON a.task_id=t.id AND a.claim_at=t.dispatched_at
		WHERE t.id=$1 AND (a.task_id IS NOT NULL OR EXISTS (
			SELECT 1 FROM model_run_lease l WHERE l.task_id=t.id AND l.claim_at=t.dispatched_at))`, task).
		Scan(&source.Source, &source.Model, &source.Requests, &source.Charge)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return source, err
}
