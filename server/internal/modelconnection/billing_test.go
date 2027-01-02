package modelconnection

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestRelayModelResponseSettlesOnlyCompleteUsage(t *testing.T) {
	message := fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10,"cache_read_input_tokens":9}}`, Sonnet)
	start := fmt.Sprintf("data: {\"type\":\"message_start\",\"message\":{\"model\":%q,\"usage\":{\"input_tokens\":100}}}\n\n", Sonnet)
	delta := "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":10}}\n\n"
	stop := "data: {\"type\":\"message_stop\"}\n\n"
	for _, tc := range []struct {
		name, body string
		stream     bool
		want       int
	}{
		{"JSON", message, false, 301},
		{"JSON with cache breakdown only", strings.Replace(message, `"cache_read_input_tokens":9`, `"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":3}`, 1), false, 340},
		{"JSON over profile", fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":1000,"cache_creation_input_tokens":600000,"output_tokens":10}}`, Sonnet), false, 2_402_100},
		{"over profile with a low observed charge", strings.Replace(message, "100", "200001", 1), false, 1_120_000},
		{"JSON saturated charge", strings.Replace(message, "100", "9223372036854775807", 1), false, 2_147_483_647},
		{"SSE over profile", strings.Replace(start, "100", "600000", 1) + delta + stop, true, 1_200_100},
		{"truncated JSON", message[:len(message)-1], false, 1120000},
		{"missing usage", fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn"}`, Sonnet), false, 1120000},
		{"unexpected model", strings.Replace(message, Sonnet, "foreign", 1), false, 1120000},
		{"invalid token count", strings.Replace(message, "100", "-100", 1), false, 1120000},
		{"SSE", start + delta + stop, true, 300},
		{"SSE drops after final usage", start + delta, true, 1120000},
		{"SSE malformed termination", start + delta + strings.TrimSpace(stop), true, 1120000},
		{"SSE error", start + delta + "data: {\"type\":\"error\"}\n\n" + stop, true, 1120000},
		{"SSE wrong order", start + stop + delta, true, 1120000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var relayed bytes.Buffer
			actual := relayModelResponse(strings.NewReader(tc.body), tc.stream, models[Sonnet], func(data []byte) error {
				_, err := relayed.Write(data)
				return err
			}, new(int))
			if actual != tc.want || relayed.String() != tc.body {
				t.Fatalf("settled %d, want %d, forwarded intact: %v", actual, tc.want, relayed.String() == tc.body)
			}
		})
	}
	if got := relayModelResponse(strings.NewReader(start+delta+stop), true, models[Sonnet], func([]byte) error {
		return io.ErrClosedPipe
	}, new(int)); got != 1120000 {
		t.Fatalf("interrupted relay settled %d, want original reservation", got)
	}
}

func TestRelayModelResponseConfirmsCacheWriteCharge(t *testing.T) {
	for _, tc := range []struct {
		model, ttl, breakdown string
		wantConfirmed         int
	}{
		{Sonnet, "5m", `,"cache_creation":{"ephemeral_5m_input_tokens":1000}`, 2800},
		{Sonnet, "1h", `,"cache_creation":{"ephemeral_1h_input_tokens":1000}`, 4300},
		{Sonnet, "missing TTL", "", -1},
		{Opus, "5m", `,"cache_creation":{"ephemeral_5m_input_tokens":1000}`, 5600},
		{Opus, "1h", `,"cache_creation":{"ephemeral_1h_input_tokens":1000}`, 8600},
		{Opus, "missing TTL", "", -1},
	} {
		t.Run(tc.model+"/"+tc.ttl, func(t *testing.T) {
			body := fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10,"cache_creation_input_tokens":1000%s}}`, tc.model, tc.breakdown)
			confirmed := -1
			relayModelResponse(strings.NewReader(body), false, models[tc.model], func([]byte) error { return nil }, &confirmed)
			if confirmed != tc.wantConfirmed {
				t.Fatalf("confirmed charge = %d microusd, want %d", confirmed, tc.wantConfirmed)
			}
		})
	}
}
