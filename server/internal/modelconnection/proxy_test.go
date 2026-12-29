package modelconnection

import "testing"

func TestAllowedRequest(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
	}{
		{`{"model":"claude-haiku-4-5-20251001","messages":[{"role":"user","content":"fixture"}],"max_tokens":32,"stream":true}`, true},
		{`{"model":"claude-opus-4-6","messages":[],"max_tokens":32}`, false},
		{`{"model":"claude-haiku-4-5-20251001","messages":[{"role":"user","content":[{"type":"image"}]}],"max_tokens":32}`, false},
		{`{"model":"claude-haiku-4-5-20251001","messages":[],"tools":[{"type":"web_search_20250305","name":"web_search"}],"max_tokens":32}`, false},
		{`{"model":"claude-haiku-4-5-20251001","model":"claude-opus-4-6","messages":[],"max_tokens":32}`, false},
	} {
		if _, err := ValidateRequest("messages", []byte(tc.body)); (err == nil) != tc.ok {
			t.Errorf("allowed = %v, want %v for %s", err == nil, tc.ok, tc.body)
		}
	}
}
