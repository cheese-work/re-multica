//go:build linux || darwin

package daemon

import (
	"golang.org/x/sys/unix"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

func init() {
	sampleDisk = func(s protocol.Resources, root string) {
		var st unix.Statfs_t
		if unix.Statfs(root, &st) == nil {
			s["host_disk_total_bytes"] = float64(st.Blocks) * float64(st.Bsize)
			s["host_disk_free_bytes"] = float64(st.Bavail) * float64(st.Bsize)
		}
	}
}
