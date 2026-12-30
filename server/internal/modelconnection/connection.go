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
	Available  bool   `json:"available"`
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	RuntimeID  string `json:"runtime_id,omitempty"`
}

func (s *Service) Get(ctx context.Context, workspace pgtype.UUID) (Connection, error) {
	if s == nil {
		return Connection{}, nil
	}
	c := Connection{Available: s.upstream != "" && s.keys.HasKey()}
	err := s.db.QueryRow(ctx, `SELECT runtime_id::text, enabled FROM model_connection WHERE workspace_id=$1`, workspace).Scan(&c.RuntimeID, &c.Enabled)
	c.Configured = err == nil
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return c, err
}

func (s *Service) aad(workspace string) []byte {
	return []byte("model_connection:" + workspace + ":" + s.upstream + ":" + credentialContext)
}

func (s *Service) Save(ctx context.Context, workspace, runtime pgtype.UUID, workspaceID, credential string, enabled bool) error {
	if s.upstream == "" || !s.keys.HasKey() {
		return datakey.ErrNoKey
	}
	if credential == "" {
		tag, err := s.db.Exec(ctx, `
			UPDATE model_connection c SET enabled=$3,
				revision=revision + CASE WHEN c.enabled <> $3 THEN 1 ELSE 0 END
			FROM agent_runtime r WHERE c.workspace_id=$1 AND c.runtime_id=$2 AND r.id=$2
			  AND r.workspace_id=$1 AND r.provider='claude' AND r.profile_id IS NULL
			  AND r.pilot_generation=c.pilot_generation`, workspace, runtime, enabled)
		if err == nil && tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return err
	}
	sealed, err := s.keys.Seal(s.aad(workspaceID), []byte(credential))
	if err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `
		WITH locked_workspace AS (SELECT id FROM workspace WHERE id=$1 FOR KEY SHARE)
		INSERT INTO model_connection (workspace_id, runtime_id, pilot_generation, credential, enabled)
		SELECT w.id, r.id, r.pilot_generation, $3, $4
		FROM locked_workspace w JOIN agent_runtime r ON r.workspace_id=w.id
		WHERE r.id=$2 AND r.provider='claude' AND r.profile_id IS NULL
		  AND r.pilot_generation IS NOT NULL
		ON CONFLICT (workspace_id) DO UPDATE
		SET runtime_id=EXCLUDED.runtime_id, credential=EXCLUDED.credential, enabled=EXCLUDED.enabled,
		    pilot_generation=EXCLUDED.pilot_generation, revision=model_connection.revision+1`, workspace, runtime, sealed, enabled)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

func (s *Service) Disable(ctx context.Context, workspace pgtype.UUID) error {
	_, err := s.db.Exec(ctx, `UPDATE model_connection SET enabled=false, revision=revision+1 WHERE workspace_id=$1 AND enabled`, workspace)
	return err
}

func (s *Service) Test(ctx context.Context, workspace pgtype.UUID, workspaceID string) bool {
	if s.upstream == "" || !s.keys.HasKey() {
		return false
	}
	var sealed []byte
	if err := s.db.QueryRow(ctx, `SELECT credential FROM model_connection WHERE workspace_id=$1`, workspace).Scan(&sealed); err != nil {
		return false
	}
	key, err := s.keys.Open(s.aad(workspaceID), sealed)
	if err != nil {
		return false
	}
	defer clear(key)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := s.request(ctx, http.MethodGet, "models", key, nil)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	var result struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result) != nil {
		return false
	}
	available := make(map[string]bool, len(result.Data))
	for _, entry := range result.Data {
		available[entry.ID] = true
	}
	return available[Sonnet] && available[Opus]
}
