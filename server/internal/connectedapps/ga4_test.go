package connectedapps

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGA4Access(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "connector@example.test", "private_key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	const ws = "12345678-1234-4234-8234-123456789abc"
	client := *connectorHTTP
	calls := 0
	body := "{}"
	nextStatus := http.StatusOK
	client.Transport = firebaseRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		reply := body
		if r.URL.String() == "https://oauth2.googleapis.com/token" {
			if r.Method != "POST" {
				t.Fatal("token method")
			}
			parts := strings.Split(r.FormValue("assertion"), ".")
			if len(parts) != 3 {
				t.Fatal("missing assertion")
			}
			data, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var c struct {
				Scope    string
				Exp, Iat int64
			}
			if json.Unmarshal(data, &c) != nil || c.Scope != "https://www.googleapis.com/auth/analytics.readonly" || c.Exp-c.Iat > 3600 {
				t.Fatal("invalid scope or expiry")
			}
			reply = `{"access_token":"ya29.fixture","token_type":"Bearer","expires_in":3600}`
		} else {
			if r.Method != "GET" || r.URL.Scheme != "https" || r.URL.Host != "analyticsadmin.googleapis.com" || r.URL.Path != "/v1beta/accountSummaries" || r.Header.Get("Authorization") != "Bearer ya29.fixture" {
				t.Fatal("unexpected request")
			}
			if r.URL.Query().Get("pageToken") == "next" {
				if nextStatus != http.StatusOK {
					return &http.Response{StatusCode: nextStatus, Body: io.NopCloser(strings.NewReader("{}"))}, nil
				}
				reply = "{}"
			}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	ga := newGA4(ws, string(raw), &client)
	ctx := context.Background()
	if _, err := ga.Check(ctx, "other"); err == nil || calls != 0 {
		t.Fatal("workspace isolation")
	}
	body = `{"accountSummaries":[{"account":"accounts/1","propertySummaries":[{"property":"properties/2","displayName":"Demo","extra":"secret"}]}],"nextPageToken":"next"}`
	out, err := ga.Check(ctx, ws)
	data, _ := json.Marshal(out)
	if err != nil || calls != 3 || string(data) != `{"email":"connector@example.test","properties":[{"account":"accounts/1","property":"properties/2","display_name":"Demo"}]}` {
		t.Fatalf("%s %v calls %d", data, err, calls)
	}
	if got := ga.ViewerEmail(ws); got != "connector@example.test" || ga.ViewerEmail("other") != "" || calls != 3 {
		t.Fatalf("unexpected Viewer email or network request: %q, %d calls", got, calls)
	}
	nextStatus = http.StatusBadGateway
	out, err = ga.Check(ctx, ws)
	if err != nil || !out.Partial || len(out.Properties) != 1 {
		t.Fatalf("expected verified properties from the completed page: %+v, %v", out, err)
	}
	nextStatus = http.StatusOK
	for _, invalid := range []string{strings.Replace(body, "properties/2", "properties/invalid", 1), strings.Replace(body, `:"next"`, `:"repeat"`, 1)} {
		original := body
		body = invalid
		if result, err := ga.Check(ctx, ws); err == nil || result != nil {
			t.Fatal("invalid property or unbounded pagination accepted")
		}
		body = original
	}
	body = strings.Replace(body, "Demo", "ya29.fixture", 1)
	if _, err := ga.Check(ctx, ws); err == nil {
		t.Fatal("secret returned")
	}
	body = "{}"
	out, err = ga.Check(ctx, ws)
	if err != nil || out.Properties == nil || len(out.Properties) != 0 {
		t.Fatal("empty retry")
	}
}
