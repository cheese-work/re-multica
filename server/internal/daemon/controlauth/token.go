package controlauth

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Write runs after the daemon owns its loopback port. A rolling predecessor
// and its successor use separate files in host-only profile state.
func Write(profileDir, port string) (string, error) {
	if err := os.MkdirAll(profileDir, 0700); err != nil {
		return "", err
	}
	token := rand.Text()
	tmp, err := os.CreateTemp(profileDir, ".daemon-control-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.WriteString(token)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), tokenPath(profileDir, port)); err != nil {
		return "", err
	}
	return token, nil
}

func tokenPath(profileDir, port string) string {
	return filepath.Join(profileDir, "daemon-control-"+port+".token")
}

func read(profileDir, port string) (string, error) {
	data, err := os.ReadFile(tokenPath(profileDir, port))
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
	token, err := read(profileDir, req.URL.Port())
	if errors.Is(err, os.ErrNotExist) {
		// Older daemons do not create this file.
		return nil
	}
	if err != nil {
		return err
	}
	if req.URL.Hostname() != "127.0.0.1" {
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
