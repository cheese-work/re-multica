package daemon

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/multica-ai/multica/server/internal/daemon/localenv"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

func (d *Daemon) handleEnvironmentScreen(ctx context.Context, runtimeID, hint string) {
	s := d.environments
	fields := strings.Split(hint, "/")
	if s == nil {
		return
	}
	if len(fields) == 3 && fields[1] == "cancel" {
		if cancel, ok := s.screenRequests.Load(runtimeID + "/" + fields[2]); ok {
			cancel.(context.CancelFunc)()
		}
		return
	}
	if len(fields) != 6 {
		return
	}
	requestID, err := uuid.Parse(fields[1])
	if err != nil {
		return
	}
	millis, err := strconv.ParseInt(fields[5], 10, 64)
	deadline := time.UnixMilli(millis)
	if err != nil || time.Until(deadline) > protocol.ScreenRequestTimeout || !time.Now().Before(deadline) {
		return
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	requestKey := runtimeID + "/" + requestID.String()
	if _, exists := s.screenRequests.LoadOrStore(requestKey, cancel); exists {
		return
	}
	defer s.screenRequests.Delete(requestKey)
	data := s.captureScreen(ctx, fields[2], fields[3], fields[4])
	_ = d.client.postJSON(ctx, "/api/daemon/runtimes/"+runtimeID+"/environment-screen/"+requestID.String(), data, nil)
}

func (s *environmentService) captureScreen(ctx context.Context, issueID, taskID, key string) []byte {
	started := time.Now()
	env, ok := s.beginScreenCapture(ctx, issueID, taskID, key)
	if !ok {
		return nil
	}
	defer func() {
		s.mu.Lock()
		// The capture has finished. Allow the next one at 2 fps at most.
		s.screenCapture[key] = started.Add(500 * time.Millisecond)
		s.mu.Unlock()
	}()
	data, err := s.detector.ScreenFrame(ctx, env)
	if err != nil {
		return nil
	}
	return data
}

func (s *environmentService) beginScreenCapture(ctx context.Context, issueID, taskID, key string) (localenv.Environment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() != nil || time.Now().Before(s.screenCapture[key]) {
		return localenv.Environment{}, false
	}
	for _, env := range s.detected {
		// The reported owner remains sticky when a later run reuses the checkout.
		owner := s.sticky[key]
		if owner == "" {
			owner = env.TaskID
		}
		if env.Key == key && owner == taskID && env.IssueID == issueID && env.Kind == localenv.KindAndroidScreen {
			if s.screenCapture == nil {
				s.screenCapture = make(map[string]time.Time)
			}
			// Protect against overlapping capture even with multiple viewers.
			s.screenCapture[key] = time.Now().Add(protocol.ScreenRequestTimeout)
			return env, true
		}
	}
	return localenv.Environment{}, false
}
