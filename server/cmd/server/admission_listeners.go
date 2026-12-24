package main

import (
	"context"

	"github.com/multica-ai/multica/server/internal/events"
	"github.com/multica-ai/multica/server/internal/issuestatus"
	"github.com/multica-ai/multica/server/internal/service"
	"github.com/multica-ai/multica/server/pkg/protocol"
)

// registerAdmissionListeners frees a WIP slot when an issue closes (RC-329).
// Built-in keys other than done and cancelled skip the issue read.
func registerAdmissionListeners(bus *events.Bus, svc *service.TaskService) {
	bus.Subscribe(protocol.EventIssueUpdated, func(e events.Event) {
		payload, _ := e.Payload.(map[string]any)
		changed, _ := payload["status_changed"].(bool)
		issueID, status, ok := autopilotIssueIDAndStatus(payload["issue"])
		if changed && ok && (!issuestatus.IsBuiltIn(status) || status == issuestatus.Done || status == issuestatus.Cancelled) {
			svc.PullNextTodo(context.Background(), parseUUID(issueID))
		}
	})
}
