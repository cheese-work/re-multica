package agent

import "os"

// There is no owner check on Windows, and accounts can share a temp dir, so the
// sweep takes nothing.
func ownedByThisUser(os.FileInfo) bool { return false }
