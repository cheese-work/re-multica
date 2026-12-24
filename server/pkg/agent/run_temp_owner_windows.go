package agent

import "os"

// Windows gives each user a private temp dir.
func ownedByThisUser(os.FileInfo) bool { return true }
