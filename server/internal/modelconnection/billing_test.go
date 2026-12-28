package modelconnection

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestRelayModelResponseSettlesOnlyCompleteUsage(t *testing.T) {
	message := fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":10,"cache_read_input_tokens":9}}`, Model)
	start := fmt.Sprintf("data: {\"type\":\"message_start\",\"message\":{\"model\":%q,\"usage\":{\"input_tokens\":100}}}\n\n", Model)
	delta := "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":10}}\n\n"
	stop := "data: {\"type\":\"message_stop\"}\n\n"
	for _, tc := range []struct {
		name, body string
		stream     bool
		want       int
	}{
		{"JSON", message, false, 151},
		{"JSON with cache breakdown only", strings.Replace(message, `"cache_read_input_tokens":9`, `"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":3}`, 1), false, 170},
		{"truncated JSON", message[:len(message)-1], false, Reservation},
		{"missing usage", fmt.Sprintf(`{"type":"message","model":%q,"stop_reason":"end_turn"}`, Model), false, Reservation},
		{"unexpected model", strings.Replace(message, Model, "foreign", 1), false, Reservation},
		{"invalid token count", strings.Replace(message, "100", "-100", 1), false, Reservation},
		{"SSE", start + delta + stop, true, 150},
		{"SSE drops after final usage", start + delta, true, Reservation},
		{"SSE malformed termination", start + delta + strings.TrimSpace(stop), true, Reservation},
		{"SSE error", start + delta + "data: {\"type\":\"error\"}\n\n" + stop, true, Reservation},
		{"SSE wrong order", start + stop + delta, true, Reservation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var relayed bytes.Buffer
			actual := relayModelResponse(strings.NewReader(tc.body), tc.stream, func(data []byte) error {
				_, err := relayed.Write(data)
				return err
			})
			if actual != tc.want || relayed.String() != tc.body {
				t.Fatalf("settled %d, want %d, forwarded intact: %v", actual, tc.want, relayed.String() == tc.body)
			}
		})
	}
	if got := relayModelResponse(strings.NewReader(start+delta+stop), true, func([]byte) error {
		return io.ErrClosedPipe
	}); got != Reservation {
		t.Fatalf("interrupted relay settled %d, want original reservation", got)
	}
}
