// Package daemonmirror serves pinned daemon release binaries and their
// SHA-256 digests from server-hosted storage.
package daemonmirror

import (
	"errors"
	"net/http"
)

// ManifestFile is the pin file read from the mirror directory.
const ManifestFile = "manifest.json"

type Manifest struct{}

type Mirror struct{ dir string }

func New(dir string) *Mirror { return &Mirror{dir: dir} }

func LoadManifest(dir string) (*Manifest, error) { return nil, errors.New("not implemented") }

func (m *Mirror) ServeManifest(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotImplemented)
}

func (m *Mirror) ServeAsset(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNotImplemented)
}
