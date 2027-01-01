package localenv

import (
	"net/netip"
	"testing"
)

func TestAndroidScreenPort(t *testing.T) {
	listener := func(address string) Listener {
		a := netip.MustParseAddrPort(address)
		return Listener{Port: int(a.Port()), address: a}
	}
	ports := []Listener{listener("127.0.0.1:5582"), listener("[::1]:5582"), listener("127.0.0.1:5583"), listener("127.0.0.1:8554")}
	if got := androidScreenPort("qemu -avd Pixel", ports); got != 5582 {
		t.Fatalf("console port = %d, want 5582", got)
	}
	if got := androidScreenPort("qemu -avd Pixel -ports 5582,5583", append(ports, listener("127.0.0.1:5584"), listener("127.0.0.1:5585"))); got != 5582 {
		t.Fatalf("explicit console port = %d, want 5582", got)
	}
	if got := androidScreenPort("qemu -avd Pixel", append(ports, listener("0.0.0.0:8554"))); got != 0 {
		t.Fatalf("non-loopback device listener returned console port %d", got)
	}
}
