package daemon

import (
	"encoding/json"
	"net/http"
	"net/url"
)

// appScopePolicyHandler relays only the canonical policy for the bearer-bound
// active task. It never goes through repository credential resolution.
func (d *Daemon) appScopePolicyHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	task, bearer, authResult := d.activeRepoCheckoutTaskWithToken(r)
	if authResult == repoCheckoutAuthOK && !d.isActiveRepoCheckoutTask(bearer, task.TaskID) {
		authResult = repoCheckoutAuthUnknownCredential
	}
	if authResult != repoCheckoutAuthOK {
		d.writeRepoCheckoutAuthError(w, authResult)
		return
	}
	var policy json.RawMessage
	endpoint := "/api/daemon/workspaces/" + url.PathEscape(task.WorkspaceID) +
		"/github/app-scope-policy?task_id=" + url.QueryEscape(task.TaskID)
	if d.client == nil || d.client.getJSON(r.Context(), endpoint, &policy) != nil {
		http.Error(w, "app scope policy unavailable", http.StatusBadGateway)
		return
	}
	if !d.isActiveRepoCheckoutTask(bearer, task.TaskID) {
		d.writeRepoCheckoutAuthError(w, repoCheckoutAuthUnknownCredential)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(policy)
}
