package daemon

import (
	"cmp"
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
	now := time.Now()
	deadline := time.UnixMilli(millis)
	if err != nil || !now.Before(deadline) {
		return
	}
	// A server clock ahead of this daemon must not extend the capture budget.
	localLimit := now.Add(protocol.ScreenRequestTimeout)
	if deadline.After(localLimit) {
		deadline = localLimit
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	requestKey := runtimeID + "/" + requestID.String()
	if _, exists := s.screenRequests.LoadOrStore(requestKey, cancel); exists {
		return
	}
	defer s.screenRequests.Delete(requestKey)
	data := s.captureScreen(ctx, fields[2], fields[3], fields[4], s.detector.ScreenFrame)
	_ = d.client.postJSON(ctx, "/api/daemon/runtimes/"+runtimeID+"/environment-screen/"+requestID.String(), data, nil)
}

type screenSlot struct {
	next time.Time
	done chan struct{}
}

func (s *environmentService) captureScreen(ctx context.Context, issueID, taskID, key string, capture func(context.Context, localenv.Environment) ([]byte, error)) []byte {
	for ctx.Err() == nil {
		s.mu.Lock()
		slot := s.screenCapture[key]
		if slot.done == nil && !time.Now().Before(slot.next) {
			env, ok := s.screenEnvironment(issueID, taskID, key)
			if !ok {
				s.mu.Unlock()
				return nil
			}
			slot = screenSlot{next: time.Now().Add(500 * time.Millisecond), done: make(chan struct{})}
			if s.screenCapture == nil {
				s.screenCapture = make(map[string]screenSlot)
			}
			s.screenCapture[key] = slot
			s.mu.Unlock()
			data, err := capture(ctx, env)
			s.mu.Lock()
			s.screenCapture[key] = screenSlot{next: slot.next}
			close(slot.done)
			s.mu.Unlock()
			if err == nil {
				return data
			}
			return nil
		}
		s.mu.Unlock()
		var ready <-chan time.Time
		if slot.done == nil {
			ready = time.After(time.Until(slot.next))
		}
		select {
		case <-ctx.Done():
		case <-slot.done:
		case <-ready:
		}
	}
	return nil
}

// screenEnvironment requires s.mu so ownership is checked after waiting.
func (s *environmentService) screenEnvironment(issueID, taskID, key string) (localenv.Environment, bool) {
	for _, env := range s.detected {
		if env.Key == key && env.IssueID == issueID && env.Kind == localenv.KindAndroidScreen &&
			cmp.Or(s.sticky[key], env.TaskID) == taskID {
			return env, true
		}
	}
	return localenv.Environment{}, false
}
