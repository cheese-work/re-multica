package agent

import "encoding/json"

// codexStreamEnvelope inspects only top-level keys while the bounded line
// reader drains a record. An id anywhere (even after a huge params value)
// makes it an RPC, which must fail closed rather than lose its reply.
// No payload text is retained or logged. Escaped keys use JSON decoding.
type codexStreamEnvelope struct {
	bytes                                                 int64
	depth                                                 int
	inString, escaped, keyNext, stringKey, hasID, invalid bool
	token                                                 []byte
	key, method                                           string
}

func (e *codexStreamEnvelope) observe(chunk []byte) {
	e.bytes += int64(len(chunk))
	for _, b := range chunk {
		if e.inString {
			if e.depth == 1 {
				// Only envelope strings matter. A huge key or method is unclassifiable.
				if len(e.token) < 1024 {
					e.token = append(e.token, b)
				} else {
					e.invalid = true
				}
			}
			if e.escaped {
				e.escaped = false
				continue
			}
			if b == '\\' {
				e.escaped = true
				continue
			}
			if b != '"' {
				continue
			}
			e.inString = false
			if e.depth != 1 {
				continue
			}
			var value string
			if json.Unmarshal(e.token, &value) != nil {
				e.invalid = true
				continue
			}
			if e.stringKey {
				e.key = value
				if value == "id" {
					e.hasID = true
				}
				e.keyNext = false
			} else if e.key == "method" {
				e.method = value
			}
			continue
		}
		switch b {
		case '"':
			e.inString = true
			e.stringKey = e.keyNext
			if e.depth == 1 {
				e.token = append(e.token[:0], b)
			}
		case '{', '[':
			if e.depth == 0 && b != '{' {
				e.invalid = true
			}
			e.depth++
			if e.depth == 1 {
				e.keyNext = true
			}
		case '}', ']':
			e.depth--
			if e.depth < 0 {
				e.invalid = true
			}
		case ',':
			if e.depth == 1 {
				e.keyNext = true
			}
		}
	}
}

func (e *codexStreamEnvelope) notification() bool {
	return !e.invalid && !e.inString && e.depth == 0 && !e.hasID && e.method != ""
}
