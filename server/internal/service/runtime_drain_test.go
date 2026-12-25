package service

import (
	"testing"

	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// An insert may decline with no row and no error (RC-329). The run must not be
// asked to finish when nothing takes over from it.
func TestCreateTakeoverAsksNothingWhenTheInsertIsDeclined(t *testing.T) {
	f := newFallbackFixture(t, true)
	taskID := f.queue("running", nil)
	h := &handOver{run: db.AgentTaskQueue{ID: util.MustParseUUID(taskID)}, ask: func(q *db.Queries) error {
		_, err := q.LockRunForHandOver(t.Context(), util.MustParseUUID(taskID))
		return err
	}}
	_, err := f.svc.createTakeover(t.Context(), h, func(*db.Queries) (db.AgentTaskQueue, error) {
		return db.AgentTaskQueue{}, nil
	})
	if err == nil {
		t.Fatal("a declined takeover must fail, so that the request to finish rolls back")
	}
}
