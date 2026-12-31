// Package modelconnection serves the operator-pinned Claude inference connection.
package modelconnection

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/datakey"
)

const (
	// Keep this literal for ciphertext created by the original connection.
	credentialContext = "claude-haiku-4-5-20251001"
	Capability        = "claude-model-connection-v2"
	ProxyPath         = "/api/model-connection/claude"
	Budget            = 5000000
)

type Database interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

type Service struct {
	db       Database
	keys     *datakey.Keyring
	upstream string
	client   *http.Client
}

func FromEnvironment(db Database, keys *datakey.Keyring) (*Service, error) {
	upstream := strings.TrimRight(strings.TrimSpace(os.Getenv("MULTICA_MODEL_CONNECTION_UPSTREAM")), "/")
	if upstream == "" {
		return &Service{db: db}, nil
	}
	if os.Getenv("MULTICA_MODEL_CONNECTION_PROFILE") != "sonnet-opus-5-6-200k-standard-single-dispatch" {
		return &Service{db: db}, errors.New("model connections require a verified upstream billing profile")
	}
	address, err := url.Parse(upstream)
	if err != nil || address.Scheme != "https" || address.Hostname() == "" ||
		address.User != nil || address.RawQuery != "" || address.ForceQuery || address.Fragment != "" {
		return &Service{db: db}, errors.New("model connections require an operator-pinned HTTPS upstream")
	}
	if file := os.Getenv("MULTICA_MODEL_CONNECTION_KEYS_FILE"); file != "" {
		keys, err = readKeys(file)
		if err != nil {
			return &Service{db: db}, err
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableCompression = true
	transport.ResponseHeaderTimeout = 45 * time.Second
	return &Service{db: db, keys: keys, upstream: upstream, client: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func readKeys(path string) (*datakey.Keyring, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("could not open model connection keys")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0177 != 0 || info.Size() > 16384 {
		return nil, errors.New("model connection keys must be a private regular file (0400 or 0600)")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 16385))
	if err != nil {
		return nil, errors.New("could not read model connection keys")
	}
	defer clear(raw)
	var keys map[uint32][]byte
	if json.Unmarshal(raw, &keys) != nil || len(keys) == 0 {
		return nil, errors.New("model connection keys must map positive versions to base64 data keys")
	}
	defer func() {
		for _, key := range keys {
			clear(key)
		}
	}()
	return datakey.NewStaticKeyring(keys)
}

type Connection struct {
	Available   bool       `json:"available"`
	Configured  bool       `json:"configured"`
	Enabled     bool       `json:"enabled"`
	RuntimeID   string     `json:"runtime_id,omitempty"`
	Revision    int64      `json:"revision"`
	KeySavedAt  *time.Time `json:"key_saved_at,omitempty"`
	KeySavedBy  string     `json:"key_saved_by,omitempty"`
	EnabledAt   *time.Time `json:"enabled_at,omitempty"`
	ActiveRuns  int        `json:"active_runs"`
	EligibleIDs []string   `json:"eligible_runtime_ids"`
	ModelChecks
}

const eligibleRuntime = `r.provider='claude' AND r.profile_id IS NULL AND r.pilot_generation IS NOT NULL`
const currentChecks = `c.tested_credential_digest=sha256(c.credential)`
const passedChecks = currentChecks + ` AND c.sonnet_check='passed' AND c.opus_check='passed'`

func (s *Service) Get(ctx context.Context, workspace pgtype.UUID) (Connection, error) {
	c := Connection{EligibleIDs: []string{}}
	if s == nil {
		return c, nil
	}
	c.Available = s.upstream != "" && s.keys.HasKey()
	err := s.db.QueryRow(ctx, `
		SELECT COALESCE(c.runtime_id::text, ''), COALESCE(c.enabled, false), COALESCE(c.revision, 0),
		  c.key_saved_at, COALESCE(u.name, ''), c.enabled_at,
		  COALESCE(CASE WHEN `+currentChecks+` THEN c.sonnet_check END, ''),
		  COALESCE(CASE WHEN `+currentChecks+` THEN c.opus_check END, ''),
		  CASE WHEN `+currentChecks+` THEN c.tested_at END,
		  ARRAY(SELECT r.id::text FROM agent_runtime r WHERE r.workspace_id=$1 AND `+eligibleRuntime+`),
		  (SELECT count(*) FROM model_run_lease l
		   JOIN agent_task_queue t ON t.id=l.task_id AND t.runtime_id=l.runtime_id
		     AND t.dispatched_at=l.claim_at AND t.status='running'
		   WHERE l.workspace_id=$1 AND l.runtime_id=c.runtime_id AND l.connection_revision=c.revision
		     AND c.enabled AND NOT l.closed AND l.expires_at>clock_timestamp()
		     AND l.issued_at+interval '8 hours'>clock_timestamp())
		FROM (SELECT $1::uuid AS id) w
		LEFT JOIN model_connection c ON c.workspace_id=w.id
		LEFT JOIN "user" u ON u.id=c.key_saved_by`, workspace).
		Scan(&c.RuntimeID, &c.Enabled, &c.Revision, &c.KeySavedAt, &c.KeySavedBy, &c.EnabledAt,
			&c.Sonnet, &c.Opus, &c.TestedAt, &c.EligibleIDs, &c.ActiveRuns)
	c.Configured = c.Revision != 0
	return c, err
}

func (s *Service) aad(workspace string) []byte {
	return []byte("model_connection:" + workspace + ":" + s.upstream + ":" + credentialContext)
}

type Update struct {
	Credential string
	Enabled    bool
	Revision   *int64
	Actor      pgtype.UUID
}

func (s *Service) Save(ctx context.Context, workspace, runtime pgtype.UUID, workspaceID string, input Update) error {
	if s.upstream == "" || !s.keys.HasKey() {
		return datakey.ErrNoKey
	}
	if input.Credential == "" {
		tag, err := s.db.Exec(ctx, `
			UPDATE model_connection c SET enabled=$3,
			  enabled_at=CASE WHEN NOT $3 THEN NULL WHEN NOT c.enabled THEN clock_timestamp() ELSE c.enabled_at END,
			  revision=revision + CASE WHEN c.enabled <> $3 THEN 1 ELSE 0 END
			FROM agent_runtime r WHERE c.workspace_id=$1 AND c.runtime_id=$2 AND r.id=$2
			  AND r.workspace_id=$1 AND `+eligibleRuntime+`
			  AND r.pilot_generation=c.pilot_generation AND ($4::bigint IS NULL OR c.revision=$4)
			  AND (NOT $3 OR c.enabled OR (`+passedChecks+`))`, workspace, runtime, input.Enabled, input.Revision)
		return mutationResult(tag, err)
	}
	sealed, err := s.keys.Seal(s.aad(workspaceID), []byte(input.Credential))
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `
		WITH locked_workspace AS (SELECT id FROM workspace WHERE id=$1 FOR KEY SHARE)
		INSERT INTO model_connection AS c
		  (workspace_id, runtime_id, pilot_generation, credential, key_saved_at, key_saved_by)
		SELECT w.id, r.id, r.pilot_generation, $3, clock_timestamp(), $4
		FROM locked_workspace w JOIN agent_runtime r ON r.workspace_id=w.id
		WHERE r.id=$2 AND `+eligibleRuntime+`
		  AND (COALESCE($5::bigint, 0)=0 OR EXISTS (SELECT 1 FROM model_connection WHERE workspace_id=$1 AND revision=$5))
		ON CONFLICT (workspace_id) DO UPDATE
		SET runtime_id=EXCLUDED.runtime_id, credential=EXCLUDED.credential,
		    pilot_generation=EXCLUDED.pilot_generation, revision=c.revision+1,
		    key_saved_at=EXCLUDED.key_saved_at, key_saved_by=EXCLUDED.key_saved_by,
		    sonnet_check=NULL, opus_check=NULL, tested_at=NULL, tested_credential_digest=NULL
		WHERE ($5 IS NULL OR c.revision=$5) AND (NOT c.enabled OR c.runtime_id=EXCLUDED.runtime_id)`,
		workspace, runtime, sealed, input.Actor, input.Revision)
	return mutationResult(tag, err)
}

func mutationResult(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Service) Disable(ctx context.Context, workspace pgtype.UUID, revision *int64) error {
	tag, err := s.db.Exec(ctx, `UPDATE model_connection SET enabled=false, enabled_at=NULL,
		revision=revision+CASE WHEN enabled THEN 1 ELSE 0 END WHERE workspace_id=$1 AND ($2::bigint IS NULL OR revision=$2)`, workspace, revision)
	if revision == nil || *revision == 0 {
		return err
	}
	return mutationResult(tag, err)
}
