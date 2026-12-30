package controlauth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestControlCredentialRotatesAndStaysOnItsPort(t *testing.T) {
	dir := t.TempDir()
	old, err := Write(dir, "19514")
	if err != nil {
		t.Fatal(err)
	}
	current, err := Write(dir, "19514")
	if err != nil {
		t.Fatal(err)
	}
	if old == current {
		t.Fatal("daemon reused its credential")
	}
	handler := Protect(current, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19514/drain", nil)
	request.Header.Set("Authorization", "Bearer "+old)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("old credential returned HTTP %d", rec.Code)
	}
	request.Header.Del("Authorization")
	if err := Authorize(request, dir); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, request)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("new credential returned HTTP %d", rec.Code)
	}
	other := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19515/drain", nil)
	if err := Authorize(other, dir); err != nil || other.Header.Get("Authorization") != "" {
		t.Fatal("attached a credential for a different daemon port")
	}
}
