package agentquestion

import (
	"fmt"
	"slices"
	"strings"
)

// Gates are the decisions that stay with a person. "product" is any other real
// product, risk or direction choice. Merging reviewed work and picking the next
// step are deliberately not among them.
var Gates = []string{"design", "preview", "spend", "production_deploy", "client_release", "access", "permissions", "destructive", "product", "secrets", "unclear_request"}

// setGate stores a card's gate on the normalized payload. An empty gate is
// valid: only a workspace whose ask guard blocks requires one.
func (p *Payload) setGate(gate string) error {
	p.Gate = strings.TrimSpace(gate)
	if p.Gate != "" && !slices.Contains(Gates, p.Gate) {
		return fmt.Errorf("gate: must be one of %s", strings.Join(Gates, ", "))
	}
	return nil
}
