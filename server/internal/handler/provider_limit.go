package handler

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Full replacement, so a single {"enabled":false} clears both policies.
func validateProviderLimits(raw json.RawMessage) error {
	type limit struct {
		Mode   string    `json:"mode"`
		Until  time.Time `json:"until"`
		Reason string    `json:"reason"`
	}
	var cfg map[string]json.RawMessage
	if json.Unmarshal(raw, &cfg) != nil || (string(cfg["enabled"]) != "true" && string(cfg["enabled"]) != "false") {
		return errors.New("provider_limits requires a boolean enabled")
	}
	delete(cfg, "enabled")
	for provider, data := range cfg {
		var l limit
		var fields map[string]json.RawMessage
		if (provider != "claude" && provider != "codex") || json.Unmarshal(data, &fields) != nil || len(fields) != 3 || fields["mode"] == nil || fields["until"] == nil || fields["reason"] == nil || json.Unmarshal(data, &l) != nil {
			return errors.New("expected claude or codex with mode, until and reason")
		}
		if (l.Mode != "normal" && l.Mode != "saver" && l.Mode != "stop") || !l.Until.After(time.Now()) || strings.TrimSpace(l.Reason) == "" || len([]rune(l.Reason)) > 500 || configProposalHasCredential(l.Reason) {
			return errors.New("each provider needs normal, saver or stop, a future until and a credential-free reason up to 500 characters")
		}
	}
	return nil
}
