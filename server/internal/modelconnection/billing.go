package modelconnection

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
)

const (
	maxResponse       = 16 << 20
	maxRecordedCharge = math.MaxInt32 // model_run_budget uses a PostgreSQL integer
	// The lowest rate is one tenth of a microusd per token.
	maxMeteredTokens = int64(maxRecordedCharge) * 10
)

type tokenUsage struct {
	Input         *int64 `json:"input_tokens"`
	Output        *int64 `json:"output_tokens"`
	CacheWrite    *int64 `json:"cache_creation_input_tokens"`
	CacheRead     *int64 `json:"cache_read_input_tokens"`
	CacheCreation *struct {
		FiveMinutes int64 `json:"ephemeral_5m_input_tokens"`
		OneHour     int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

func (u tokenUsage) charge(profile modelProfile, confirmed *int) int {
	reserve := profile.reservation()
	if u.Input == nil || u.Output == nil {
		return reserve
	}
	var cacheWrite, cacheRead int64
	if u.CacheWrite != nil {
		cacheWrite = *u.CacheWrite
		if cacheWrite < 0 {
			return reserve
		}
	}
	if detail := u.CacheCreation; detail != nil {
		if detail.FiveMinutes < 0 || detail.OneHour < 0 {
			return reserve
		}
		cacheWrite = max(cacheWrite, min(detail.FiveMinutes, maxMeteredTokens)+min(detail.OneHour, maxMeteredTokens))
	}
	if u.CacheRead != nil {
		cacheRead = *u.CacheRead
	}
	input, output := *u.Input, *u.Output
	if input < 0 || output < 0 || cacheRead < 0 || (input == 0 && output == 0 && cacheWrite == 0 && cacheRead == 0) {
		return reserve
	}
	input, output = min(input, maxMeteredTokens), min(output, maxMeteredTokens)
	cacheWrite, cacheRead = min(cacheWrite, maxMeteredTokens), min(cacheRead, maxMeteredTokens)
	// Value all writes at the one-hour rate and round up to a microusd.
	tenths := input*profile.input + output*profile.output + cacheWrite*profile.cacheWrite + cacheRead*profile.cacheRead
	charge := int(min((tenths+9)/10, maxRecordedCharge))
	if input+cacheWrite+cacheRead > profile.inputLimit || output > profile.outputLimit {
		return max(reserve, charge)
	}
	// Cache writes require the TTL breakdown to prove their charge.
	if cacheWrite == 0 || (u.CacheCreation != nil && cacheWrite == u.CacheCreation.FiveMinutes+u.CacheCreation.OneHour) {
		if u.CacheCreation != nil {
			tenths -= u.CacheCreation.FiveMinutes * (profile.cacheWrite * 3 / 8)
		}
		*confirmed = int((tenths + 9) / 10)
	}
	return charge
}

type modelMessage struct {
	Type       string     `json:"type"`
	Model      string     `json:"model"`
	StopReason string     `json:"stop_reason"`
	Usage      tokenUsage `json:"usage"`
}

type modelStreamUsage struct {
	usage                   tokenUsage
	started, final, stopped bool
	invalid, inEvent        bool
}

func (s *modelStreamUsage) observe(line []byte, model string) {
	line = bytes.TrimRight(line, "\r\n")
	if len(line) == 0 {
		s.inEvent = false
		return
	}
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok || s.invalid {
		return
	}
	var event struct {
		Type    string       `json:"type"`
		Message modelMessage `json:"message"`
		Usage   tokenUsage   `json:"usage"`
		Delta   struct {
			StopReason string `json:"stop_reason"`
		} `json:"delta"`
	}
	if s.inEvent || s.stopped || json.Unmarshal(data, &event) != nil {
		s.invalid = true
		return
	}
	s.inEvent = true
	switch event.Type {
	case "message_start":
		s.invalid = s.started || event.Message.Model != model
		s.started = true
		s.usage = event.Message.Usage
	case "message_delta":
		s.invalid = !s.started || s.final
		for _, field := range []struct {
			total   **int64
			current *int64
		}{
			{&s.usage.Input, event.Usage.Input}, {&s.usage.Output, event.Usage.Output},
			{&s.usage.CacheWrite, event.Usage.CacheWrite}, {&s.usage.CacheRead, event.Usage.CacheRead},
		} {
			if field.current != nil {
				if *field.current < 0 || (*field.total != nil && *field.current < **field.total) {
					s.invalid = true
				}
				*field.total = field.current
			}
		}
		if event.Usage.CacheCreation != nil {
			// A final snapshot must not discard a larger breakdown from the start.
			detail := event.Usage.CacheCreation
			if previous := s.usage.CacheCreation; previous != nil &&
				(detail.FiveMinutes < previous.FiveMinutes || detail.OneHour < previous.OneHour) {
				s.invalid = true
			}
			s.usage.CacheCreation = detail
		}
		if event.Delta.StopReason != "" {
			s.final = event.Usage.Output != nil
			s.invalid = s.invalid || !s.final
		}
	case "message_stop":
		s.invalid = !s.final
		s.stopped = true
	case "", "error":
		s.invalid = true
	}
}

// Relay the complete upstream response with bounded buffering. Only a clean
// completion with trustworthy usage can lower the original reservation.
func relayModelResponse(body io.Reader, stream bool, profile modelProfile, write func([]byte) error, confirmed *int) int {
	reserve := profile.reservation()
	limited := &io.LimitedReader{R: body, N: maxResponse}
	if !stream {
		raw, err := io.ReadAll(limited)
		if err != nil || limited.N == 0 || write(raw) != nil {
			return reserve
		}
		var message modelMessage
		if json.Unmarshal(raw, &message) != nil || message.Type != "message" ||
			message.Model != profile.id || message.StopReason == "" {
			return reserve
		}
		return message.Usage.charge(profile, confirmed)
	}

	reader := bufio.NewReaderSize(limited, 32<<10)
	var meter modelStreamUsage
	for {
		part, err := reader.ReadSlice('\n')
		if len(part) != 0 && write(part) != nil {
			return reserve
		}
		switch err {
		case nil:
			meter.observe(part, profile.id)
		case bufio.ErrBufferFull:
			meter.invalid = true
		case io.EOF:
			if limited.N > 0 && len(part) == 0 && !meter.inEvent && !meter.invalid && meter.stopped {
				return meter.usage.charge(profile, confirmed)
			}
			return reserve
		default:
			return reserve
		}
	}
}
