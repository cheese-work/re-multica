package agent

import (
	"bufio"
	"errors"
	"strings"
	"testing"
)

func TestCodexStreamEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, record string
		notification bool
	}{
		{"notification", `{"method":"turn/diff/updated","params":{"diff":"quoted \\\" brace }","id":1}}`, true},
		{"method last", `{"params":{"diff":"x"},"method":"turn/diff/updated"}`, true},
		{"response", `{"result":{},"id":2}`, false},
		{"request late id", `{"method":"approval","params":{},"id":3}`, false},
		{"escaped late id", `{"method":"approval","params":{},"\u0069d":3}`, false},
		{"truncated", `{"method":"turn/diff/updated","params":{"diff":"x`, false},
		{"huge method", `{"method":"` + strings.Repeat("x", 1024) + `"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var e codexStreamEnvelope
			for i := 0; i < len(tc.record); i++ {
				e.observe([]byte(tc.record[i : i+1]))
			}
			if e.notification() != tc.notification {
				t.Fatalf("notification=%v, envelope=%+v", e.notification(), e)
			}
			if e.bytes != int64(len(tc.record)) {
				t.Fatalf("wrong byte count: %d", e.bytes)
			}
		})
	}
}

func TestCodexStreamEnvelopeOversizedLateID(t *testing.T) {
	for _, suffix := range []string{`}`, `,"id":7}`, `,"\u0069d":7}`} {
		record := `{"method":"approval","params":{"text":"` + strings.Repeat("x", agentStreamMaxLineBytes) + `"}` + suffix + "\n"
		var e codexStreamEnvelope
		line, err := readAgentStreamLineObserved(bufio.NewReaderSize(strings.NewReader(record+"after\n"), 4096), e.observe)
		if line != nil || !errors.Is(err, bufio.ErrTooLong) {
			t.Fatalf("expected oversized line, got %d bytes, %v", len(line), err)
		}
		if e.bytes != int64(len(record)) || e.notification() != (suffix == `}`) {
			t.Fatalf("incorrect envelope: %+v", e)
		}
	}
}
