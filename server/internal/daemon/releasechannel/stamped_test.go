//go:build unix

package releasechannel

import (
	"errors"
	"testing"
)

// Fork builds are stamped x.y.z-YYYYMMDD-HHMM. A later stamp on the same base is
// newer. The server's stamp does not count against the plain range bounds, so a
// stamped server at ServerMax's base is inside the range.
func TestStageStampedVersions(t *testing.T) {
	const installed = "0.17.3-20261226-1312"
	const later = "0.17.3-20261227-0900"
	cases := []struct {
		name                      string
		current, target, server   string
		min, max                  string
		wantNoUpdate, wantRefused bool
	}{
		{name: "later stamp, stamped server", current: installed, target: later, server: "0.17.1-20261222-0940"},
		{name: "plain installed, stamped target on the same base", current: "0.17.3", target: installed},
		{name: "stamped installed, plain target on a higher base", current: installed, target: "0.17.4"},
		{name: "stamped server at ServerMax base", current: installed, target: later, server: "0.18.0-20261226-1312"},
		{name: "stamped server at ServerMin base", current: installed, target: later, server: "0.17.0-20261226-1312"},
		{name: "equal stamp", current: installed, target: installed, server: "0.17.1-20261222-0940", wantNoUpdate: true},
		{name: "older stamp", current: later, target: installed, wantNoUpdate: true},
		{name: "plain target under a stamp of the same base", current: installed, target: "0.17.3", wantNoUpdate: true},
		{name: "stamped server above ServerMax base", current: installed, target: later, server: "0.18.1-20261226-1312", wantRefused: true},
		{name: "stamped server below ServerMin base", current: installed, target: later, server: "0.16.9-20261226-1312", wantRefused: true},
		{name: "malformed target stamp", current: installed, target: "0.17.4-20261332-0900", wantRefused: true},
		{name: "short target stamp", current: installed, target: "0.17.4-20261227", wantRefused: true},
		{name: "describe target", current: installed, target: "0.17.4-3-gabc1234", wantRefused: true},
		{name: "dirty stamped installed", current: installed + "-dirty", target: later, wantRefused: true},
		{name: "describe installed", current: "0.17.3-3-gabc1234", target: later, wantRefused: true},
		{name: "dev installed", current: "dev", target: later, wantRefused: true},
		{name: "malformed server stamp", current: installed, target: later, server: "0.17.1-20261222", wantRefused: true},
		{name: "describe server", current: installed, target: later, server: "0.17.1-3-gabc1234", wantRefused: true},
		{name: "dev server", current: installed, target: later, server: "dev", wantRefused: true},
		{name: "stamped ServerMax", current: installed, target: later, max: "0.18.0-20261226-1312", wantRefused: true},
		{name: "stamped ServerMin", current: installed, target: later, min: "0.17.0-20261226-1312", wantRefused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.binary = []byte("#!/bin/sh\necho 'multica " + tc.target + " (commit: x)'\n")
			f.cfg.CurrentVersion, f.p.Version = tc.current, tc.target
			if tc.server != "" {
				f.cfg.ServerVersion = tc.server
			}
			f.p.ServerMin, f.p.ServerMax = "0.17.0", "0.18.0"
			if tc.min != "" {
				f.p.ServerMin = tc.min
			}
			if tc.max != "" {
				f.p.ServerMax = tc.max
			}
			f.publish()
			_, _, err := f.stage()
			switch {
			case tc.wantNoUpdate:
				if !errors.Is(err, ErrNoUpdate) {
					t.Fatalf("Stage error = %v, want ErrNoUpdate", err)
				}
			case tc.wantRefused:
				if !errors.Is(err, ErrRejected) || errors.Is(err, ErrNoUpdate) {
					t.Fatalf("Stage error = %v, want a refusal", err)
				}
			default:
				if err != nil {
					t.Fatalf("Stage: %v", err)
				}
			}
		})
	}
}
