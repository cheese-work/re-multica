package execenv

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// Read the persisted thread across daemon restarts. Never retain prompt text
// or use cumulative usage as the post-compaction context size.
func CodexNeedsFreshThread(home, id string) bool {
	for _, path := range findCodexRollouts(filepath.Join(home, "sessions"), id) {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		rotate := codexCompactionLoop(bufio.NewScanner(f))
		f.Close()
		if rotate {
			return true
		}
	}
	return false
}

func codexCompactionLoop(s *bufio.Scanner) bool {
	s.Buffer(make([]byte, 65536), 32<<20)
	var previous time.Time
	awaiting := false
	for s.Scan() {
		line := s.Bytes()
		if !bytes.Contains(line, []byte(`"compacted"`)) && !(awaiting && bytes.Contains(line, []byte(`"token_count"`))) {
			continue
		}
		var e struct {
			Timestamp time.Time
			Type      string
			Payload   struct {
				Type string
				Info struct {
					Last struct {
						Input int `json:"input_tokens"`
					} `json:"last_token_usage"`
				}
			}
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if e.Type == "compacted" {
			if delta := e.Timestamp.Sub(previous); !previous.IsZero() && delta >= 0 && delta <= 10*time.Minute {
				return true
			}
			previous = e.Timestamp
			awaiting = true
		} else if awaiting && e.Type == "event_msg" && e.Payload.Type == "token_count" && e.Payload.Info.Last.Input > 0 {
			if e.Payload.Info.Last.Input > 120000 {
				return true
			}
			awaiting = false
		}
	}
	// Oversized records can hide the compaction itself.
	return s.Err() != nil
}
