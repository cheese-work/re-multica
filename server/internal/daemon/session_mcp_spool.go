package daemon

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/multica-ai/multica/server/internal/tooloutput"
)

// serveSpooled serves a managed MCP request through next and keeps a large
// tool result out of the model context, spooling it into the task's dir.
func serveSpooled(w http.ResponseWriter, r *http.Request, dir string, next http.HandlerFunc) {
	if r.Method != http.MethodPost || dir == "" {
		next(w, r)
		return
	}
	buffered := &bufferedResponse{ResponseWriter: w, status: http.StatusOK}
	next(buffered, r)
	if buffered.streaming {
		return
	}
	body, changed := tooloutput.BoundMCPResponse(dir, buffered.body.Bytes())
	if changed {
		w.Header().Del("Content-Length")
	}
	w.WriteHeader(buffered.status)
	_, _ = w.Write(body)
}

// bufferedResponse holds a response until its size is known. Both kinds of
// session proxy route already bound what they write. An event stream is passed
// on as it arrives and is not bounded.
type bufferedResponse struct {
	http.ResponseWriter
	status    int
	body      bytes.Buffer
	streaming bool
}

func (b *bufferedResponse) WriteHeader(status int) {
	b.status = status
	if strings.HasPrefix(strings.ToLower(b.Header().Get("Content-Type")), "text/event-stream") {
		b.streaming = true
		b.ResponseWriter.WriteHeader(status)
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if !b.streaming {
		return b.body.Write(p)
	}
	n, err := b.ResponseWriter.Write(p)
	_ = http.NewResponseController(b.ResponseWriter).Flush()
	return n, err
}
