package util

import "errors"

// StripJSONC rewrites JSONC into strict JSON: `//` and `/* */` comments become
// spaces and a single trailing comma before `}` / `]` is dropped. String
// literals are copied verbatim, so a `//` or a comma inside a command argument
// survives.
//
// Output is always the same length as the input — comments and the dropped
// comma are blanked, never deleted — so a parse-error offset still points at
// the byte the user actually wrote.
//
// Only the last comma before a closer is blanked. Unterminated block comments
// are reported so callers can distinguish malformed configuration.
func StripJSONC(raw []byte) ([]byte, error) {
	out := make([]byte, 0, len(raw))
	// Offset into out of the one comma still eligible for removal, or -1.
	// Reset by any value token, so only a genuinely trailing comma is dropped.
	lastComma := -1
	inString := false
	escaped := false

	for i := 0; i < len(raw); i++ {
		c := raw[i]

		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}

		switch {
		case c == '"':
			inString = true
			lastComma = -1
			out = append(out, c)
		case c == '/' && i+1 < len(raw) && raw[i+1] == '/':
			// Blank through end of line, preserving the newline itself.
			for i < len(raw) && raw[i] != '\n' {
				out = append(out, ' ')
				i++
			}
			if i < len(raw) {
				out = append(out, raw[i])
			}
		case c == '/' && i+1 < len(raw) && raw[i+1] == '*':
			// Consume the opener first so `/*/` cannot reuse its own `*` as the
			// closer's, then blank the body, newlines included, so line numbers
			// and the total byte count both survive.
			out = append(out, ' ', ' ')
			i += 2
			closed := false
			for i < len(raw) {
				if raw[i] == '*' && i+1 < len(raw) && raw[i+1] == '/' {
					out = append(out, ' ', ' ')
					i++ // consume '*'; the loop's i++ consumes '/'
					closed = true
					break
				}
				if raw[i] == '\n' {
					out = append(out, '\n')
				} else {
					out = append(out, ' ')
				}
				i++
			}
			if !closed {
				return nil, errors.New("unterminated block comment")
			}
		case c == ',':
			lastComma = len(out)
			out = append(out, c)
		case c == '}' || c == ']':
			if lastComma >= 0 {
				out[lastComma] = ' '
			}
			lastComma = -1
			out = append(out, c)
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			out = append(out, c)
		default:
			lastComma = -1
			out = append(out, c)
		}
	}
	return out, nil
}
