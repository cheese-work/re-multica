package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

func TestDiscordDisabledEndpoints(t *testing.T) {
	h := &Handler{}
	w := httptest.NewRecorder()
	h.ListDiscordInstallations(w, httptest.NewRequest(http.MethodGet, "/", nil))
	var response struct {
		Configured       bool  `json:"configured"`
		InstallSupported bool  `json:"install_supported"`
		Installations    []any `json:"installations"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusOK || response.Configured || response.InstallSupported || len(response.Installations) != 0 {
		t.Fatalf("unexpected disabled listing: %d, %+v", w.Code, response)
	}
	for _, tt := range []struct {
		name    string
		method  string
		handler http.HandlerFunc
	}{
		{"register", http.MethodPost, h.RegisterDiscordBot},
		{"disconnect", http.MethodDelete, h.RevokeDiscordInstallation},
		{"redeem", http.MethodPost, h.RedeemDiscordBindingToken},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			tt.handler(w, httptest.NewRequest(tt.method, "/", nil))
			if w.Code < 400 {
				t.Fatalf("disabled Discord endpoint accepted the request: %d", w.Code)
			}
		})
	}
}

func TestDiscordInstallationResponseExcludesCredential(t *testing.T) {
	row := db.ChannelInstallation{
		Config: []byte(`{"app_id":"synthetic-bot-id","bot_username":"example","bot_token_encrypted":"sealed-test-value"}`),
	}
	response, err := json.Marshal(discordInstallationToResponse(row))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(response, []byte("synthetic-bot-id")) {
		t.Fatal("public bot identity missing")
	}
	if bytes.Contains(response, []byte("sealed-test-value")) || bytes.Contains(response, []byte("token")) {
		t.Fatal("installation response exposed a credential")
	}
}
