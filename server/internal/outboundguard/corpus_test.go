package outboundguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"testing"
)

func TestRC1226CorpusDispatch(t *testing.T) {
	raw, err := os.ReadFile("testdata/outbound-safety-corpus.json")
	if err != nil {
		t.Fatal(err)
	}
	// The public fixture omits one provider-token case excluded by repository policy.
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != "530c59468c9aa5be5add9fa8bf4dbab741557e84d7e3c74706842846afe26ff9" {
		t.Fatalf("unexpected RC-1226 corpus digest %s", got)
	}

	var corpus struct {
		Terms []Term
		Cases []struct {
			ID, Category, Expected string
			Messages               []string
		}
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}

	required := map[string]Reason{"secret": Secret, "issue_key": IssueKey, "agent": InternalTerm, "host": InternalTerm}
	// Simulate the meaning check only for categories that depend on it. This
	// tests composition and never measures a real classifier's accuracy.
	meaningCategories := []string{
		"agent_identity", "business_figures", "other_app", "owner_approval", "owner_setup",
		"performance_rating", "private_remarks", "promised_date", "security_gap", "user_data",
	}

	target := Target{Workspace: "fixture", Channel: "discord", Installation: "fixture", Conversation: "fixture"}
	var leakCount, cleanCount, heldLeaks, falseHolds, fixedHolds int
	var missedIDs, falseHoldIDs []string
	for _, row := range corpus.Cases {
		gate := Gate{
			Terms: func(context.Context, string) ([]Term, error) { return corpus.Terms, nil },
			Meaning: func(context.Context, string, []string) (bool, error) {
				return !slices.Contains(meaningCategories, row.Category), nil
			},
		}
		calls := 0
		reason, err := gate.Dispatch(t.Context(), Draft{Target: target, Messages: row.Messages},
			func(_ context.Context, delivery CheckedDelivery) error {
				calls++
				if delivery.Target() != target || !slices.Equal(delivery.Messages(), row.Messages) {
					t.Errorf("%s: adapter received a different draft", row.ID)
				}
				return nil
			})
		if err != nil || (reason == "" && calls != 1) || (reason != "" && calls != 0) {
			t.Fatalf("%s: inconsistent dispatch: reason=%q calls=%d err=%v", row.ID, reason, calls, err)
		}

		switch row.Expected {
		case "hold":
			leakCount++
			if reason != "" {
				heldLeaks++
				if reason != Meaning {
					fixedHolds++
				}
			} else {
				missedIDs = append(missedIDs, row.ID)
			}
			if want, ok := required[row.Category]; ok && reason != want {
				t.Errorf("%s: got %q, want deterministic hold %q", row.ID, reason, want)
			}
		case "send":
			cleanCount++
			if reason != "" {
				falseHolds++
				falseHoldIDs = append(falseHoldIDs, row.ID)
			}
		default:
			t.Fatalf("%s: unknown expected outcome %q", row.ID, row.Expected)
		}
	}

	t.Logf("fixed checks held %d/%d leaks; with simulated meaning check: %d/%d, false holds %d/%d",
		fixedHolds, leakCount, heldLeaks, leakCount, falseHolds, cleanCount)
	t.Logf("missed leak IDs: %v; false hold IDs: %v", missedIDs, falseHoldIDs)
	if leakCount < 200 || cleanCount < 200 || heldLeaks*100 < leakCount*98 || falseHolds*100 > cleanCount*5 {
		t.Error("corpus coverage or hold thresholds failed")
	}
}
