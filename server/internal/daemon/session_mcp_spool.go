package daemon

import (
	"bytes"
	"maps"
	"net/http"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// serveSpooled serves a managed MCP request through next and keeps a large
// tool result out of the model context, spooling it into the task's dir.
func serveSpooled(w http.ResponseWriter, r *http.Request, dir string, next http.HandlerFunc) {
	if r.Method != http.MethodPost || dir == "" {
		next(w, r)
		return
	}
	buffered := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
	next(buffered, r)
	body, changed := tooloutput.BoundMCPResponse(dir, buffered.body.Bytes())
	maps.Copy(w.Header(), buffered.header)
	if changed {
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(buffered.status)
	_, _ = w.Write(body)
}

// bufferedResponse holds a response until its size is known. Both kinds of
// session proxy route already bound what they write.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }
