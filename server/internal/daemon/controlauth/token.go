package controlauth

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The profile directory is host-only state, excluded from the run sandbox.
const tokenFile = "daemon-control.token"

func LoadOrCreate(profileDir string) (string, error) {
	token, err := read(profileDir)
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		return "", err
	}
	token = rand.Text()
	tmp, err := os.CreateTemp(profileDir, ".daemon-control-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(token)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return "", err
	}
	// Publish a complete token without replacing an existing profile token.
	if err := os.Link(tmp.Name(), filepath.Join(profileDir, tokenFile)); errors.Is(err, os.ErrExist) {
		return read(profileDir)
	} else if err != nil {
		return "", err
	}
	return token, nil
}

func read(profileDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(profileDir, tokenFile))
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(data))
	if len(token) < 26 || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("invalid daemon control credential")
	}
	return token, nil
}

func Authorize(req *http.Request, profileDir string) error {
	if profileDir == "" {
		return nil
	}
	token, err := read(profileDir)
	if errors.Is(err, os.ErrNotExist) {
		// Older daemons do not create this file.
		return nil
	}
	if err != nil {
		return err
	}
	if !net.ParseIP(req.URL.Hostname()).IsLoopback() {
		return errors.New("daemon control requires a loopback address")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return nil
}

func Protect(token string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "daemon control credential required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func Client() http.Client {
	return http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
