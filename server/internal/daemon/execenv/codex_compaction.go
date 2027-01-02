package execenv

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const codexCompactionLimitKey = "model_auto_compact_token_limit"

// CodexCompactionLimit returns the lowest visible positive limit and the last CLI override.
func CodexCompactionLimit(home string, args []string) (limit, lastOverride int) {
	type settings struct {
		Limit int `toml:"model_auto_compact_token_limit"`
	}
	var config struct {
		Limit    int                 `toml:"model_auto_compact_token_limit"`
		Profile  string              `toml:"profile"`
		Profiles map[string]settings `toml:"profiles"`
	}
	if home != "" {
		if raw, err := os.ReadFile(filepath.Join(home, "config.toml")); err == nil {
			_ = toml.Unmarshal(raw, &config)
		}
	}
	lower := func(n int) {
		if n > 0 && (limit == 0 || n < limit) {
			limit = n
		}
	}
	profile := config.Profile
	lower(config.Limit)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		var value string
		switch {
		case (arg == "-p" || arg == "--profile") && i+1 < len(args):
			i++
			profile = args[i]
		case strings.HasPrefix(arg, "--profile="):
			profile = strings.TrimPrefix(arg, "--profile=")
		case (arg == "-c" || arg == "--config") && i+1 < len(args):
			i++
			value = args[i]
		case strings.HasPrefix(arg, "--config="):
			value = strings.TrimPrefix(arg, "--config=")
		case strings.HasPrefix(arg, "-c"):
			value = strings.TrimPrefix(arg[2:], "=")
		}
		key, raw, _ := strings.Cut(value, "=")
		if strings.TrimSpace(key) != codexCompactionLimitKey {
			continue
		}
		var override settings
		if toml.Unmarshal([]byte(codexCompactionLimitKey+"="+raw), &override) == nil {
			lastOverride = override.Limit
			lower(lastOverride)
		}
	}
	lower(config.Profiles[profile].Limit)
	return limit, lastOverride
}

// Read the persisted thread across daemon restarts. Never retain prompt text
// or use cumulative usage as the post-compaction context size.
func CodexNeedsFreshThread(home, id string, limit int) bool {
	for _, path := range findCodexRollouts(filepath.Join(home, "sessions"), id) {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		rotate := codexCompactionLoop(bufio.NewScanner(f), limit)
		f.Close()
		if rotate {
			return true
		}
	}
	return false
}

func codexCompactionLoop(s *bufio.Scanner, limit int) bool {
	s.Buffer(make([]byte, 65536), 32<<20)
	var awaiting, compactedWithoutProgress, loop bool
	var latestInput int
	var compactedAt string
	var lastTokens struct{ Input, Total int }
	for s.Scan() {
		line := s.Bytes()
		if !compactedWithoutProgress && !bytes.Contains(line, []byte(`"compacted"`)) && !bytes.Contains(line, []byte(`"token_count"`)) {
			continue
		}
		var e struct {
			Timestamp string
			Type      string
			Payload   struct {
				Type    string
				Role    string
				Content []struct{ Text string }
				Info    struct {
					Last struct {
						Input int `json:"input_tokens"`
					} `json:"last_token_usage"`
					Total struct {
						Tokens int `json:"total_tokens"`
					} `json:"total_token_usage"`
				}
			}
		}
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		switch {
		case e.Type == "compacted":
			if e.Timestamp != "" && e.Timestamp == compactedAt {
				continue
			}
			compactedAt = e.Timestamp
			loop = loop || compactedWithoutProgress
			compactedWithoutProgress, awaiting, latestInput = true, true, 0
		case e.Type == "event_msg":
			switch e.Payload.Type {
			case "token_count":
				input, total := e.Payload.Info.Last.Input, e.Payload.Info.Total.Tokens
				if awaiting && input > 0 && (total == 0 || input != lastTokens.Input || total != lastTokens.Total) {
					latestInput, awaiting = input, false
				}
				lastTokens.Input, lastTokens.Total = input, total
			case "task_started", "task_complete", "turn_aborted":
				compactedWithoutProgress = false
			}
		case e.Type == "response_item":
			switch e.Payload.Type {
			case "function_call_output", "custom_tool_call_output", "mcp_tool_call_output", "web_search_call", "local_shell_call_output":
				compactedWithoutProgress = false
			case "message":
				if e.Payload.Role == "assistant" {
					for _, part := range e.Payload.Content {
						if strings.TrimSpace(part.Text) != "" {
							compactedWithoutProgress = false
						}
					}
				}
			}
		}
	}
	// Divide by five before multiplying to avoid overflow on invalid limits.
	threshold := limit/5*4 + limit%5*4/5
	return loop || (s.Err() == nil && limit > 0 && latestInput > threshold)
}
