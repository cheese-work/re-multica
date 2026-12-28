//go:build !darwin && !linux

package localenv

import (
	"context"
	"net/netip"
)

func listListeners(context.Context) ([]Listener, error) { return nil, nil }

func inspectProcesses(context.Context, []int) map[int]Process { return nil }

func focusApp(context.Context, int, string) error { return ErrFocusUnsupported }

func inspectBridgePeer(context.Context, Listener, netip.AddrPort, netip.AddrPort) (bool, bool) {
	return false, false
}
