package handler

import (
	"encoding/json"
	"net/http"
	"os"
)

// ServerPackage contains deployment data served only to authenticated users.
type ServerPackage struct {
	InstallerURL    string `json:"installer_url"`
	InstallerSHA256 string `json:"installer_sha256"`
	PackageURL      string `json:"package_url"`
	PackageSHA256   string `json:"package_sha256"`
	ServerURL       string `json:"server_url"`
	AppURL          string `json:"app_url"`
	GatewayURL      string `json:"gateway_url"`
}

func (h *Handler) GetServerPackage(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireUserID(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var pkg *ServerPackage
	if raw := os.Getenv("MULTICA_SERVER_PACKAGE"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &pkg); err != nil {
			writeError(w, http.StatusServiceUnavailable, "server package unavailable")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"server_package": pkg})
}
