//go:build unix

package daemon

import "github.com/multica-ai/multica/server/internal/daemon/updatetx"

var pendingUpdate = updatetx.Pending
