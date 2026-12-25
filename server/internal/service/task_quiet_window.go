package service

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// MaxCommentQuietWait bounds how long follow-up comments can keep restarting
// one run's quiet window, counted from the run's creation.
const MaxCommentQuietWait = time.Minute

// CommentQuietSecs is the quiet window a comment at this task priority asks
// for. It is NULL (claim at once) for urgent work or when the window is off.
func (s *TaskService) CommentQuietSecs(priority string) pgtype.Float8 {
	window := min(s.CommentQuietWindow, MaxCommentQuietWait)
	if window <= 0 || priority == "urgent" {
		return pgtype.Float8{}
	}
	return pgtype.Float8{Float64: window.Seconds(), Valid: true}
}

// WakeAfterQuietWindow tells the runtime's daemon about a waiting run once its
// window ends; the wakeup sent at enqueue arrives while the run is still held.
// The timer lives in this process only: after a restart the daemon's next poll
// claims the run. A follow-up that restarts the window arms its own timer.
func (s *TaskService) WakeAfterQuietWindow(task db.AgentTaskQueue) {
	if !task.NotBefore.Valid {
		return
	}
	// The window is measured from after the write, so the timer cannot fire
	// before the database's not_before.
	time.AfterFunc(min(s.CommentQuietWindow, MaxCommentQuietWait), func() { s.notifyTaskAvailable(task) })
}
