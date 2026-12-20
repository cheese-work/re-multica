//go:build !unix

package releasechannel

import "errors"

func sameFilesystem(string, string) (bool, error) {
	return false, errors.New("filesystem identity is not supported on this platform")
}
