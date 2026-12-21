package cli

import (
	"context"
	"errors"
	"time"
)

type MirrorAsset struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

type MirrorManifest struct {
	Version string        `json:"version"`
	Source  string        `json:"source"`
	Assets  []MirrorAsset `json:"assets"`
}

var resolveUpdateExecutable = func() (string, error) { return "", errors.New("stub") }

func FetchMirrorManifest(ctx context.Context, serverURL, token string) (*MirrorManifest, error) {
	return &MirrorManifest{}, nil
}

func UpdateViaMirror(ctx context.Context, serverURL, token, targetVersion string, timeout time.Duration) (string, error) {
	return "", nil
}

func IsNewerMirrorVersion(latest, current string) bool { return false }
