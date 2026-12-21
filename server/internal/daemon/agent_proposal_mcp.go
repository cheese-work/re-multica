package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
)

// startTaskAgentProposalMCP is not implemented yet (RC-286 red step).
func startTaskAgentProposalMCP(lifetimeCtx context.Context, task Task, serverURL string, logger *slog.Logger) (json.RawMessage, *pluginHookMCPSet, error) {
	return nil, nil, errors.New("not implemented")
}
