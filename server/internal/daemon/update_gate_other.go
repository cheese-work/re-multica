//go:build !unix

package daemon

import "errors"

// Managed updates need the unix-only helper, so an opted-in install holds claims.
func pendingUpdate(string) (string, error) {
	return "", errors.New("managed updates are not supported on this platform")
}
