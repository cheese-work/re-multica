package localenv

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestScreenADBWithoutPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a Unix SDK layout and executable permissions")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ANDROID_HOME", "")
	t.Setenv("ANDROID_SDK_ROOT", "")
	adb := filepath.Join(home, "Android", "Sdk", "platform-tools", "adb")
	if err := os.MkdirAll(filepath.Dir(adb), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(adb, nil, 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := screenADB(); err != nil || got != adb {
		t.Fatalf("screenADB() = %q, %v; want %q", got, err, adb)
	}
}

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

func TestDetectorRecognizesAPKSIMJavaListener(t *testing.T) {
	listeners := []Listener{{
		PID: 10, Port: 45453, Command: "java", Cwd: "/ws/task-a/workdir",
		address: netip.MustParseAddrPort("127.0.0.1:45453"), started: 1,
	}}
	d := fakeDetector(&listeners, map[int]Process{
		10: {Args: "/opt/apksim/work/jre/bin/java -cp /opt/apksim/work/apksim.jar:/opt/other.jar dev.apksim.Main sample.apk"},
	}, nil)
	d.webScheme = func(_ context.Context, port int) string {
		t.Errorf("unexpected probe on apksim port %d", port)
		return ""
	}
	if _, err := d.Detect(t.Context(), resolveTaskA, notOwned); err != nil {
		t.Fatal(err)
	}
	envs, err := d.Detect(t.Context(), resolveTaskA, notOwned)
	if err != nil || len(envs) != 1 || envs[0].Kind != KindAndroidScreen || envs[0].screen.serial != "127.0.0.1:45453" {
		t.Fatalf("detect = %+v, %v; want a screen backed by the loopback apksim listener", envs, err)
	}
	listeners = append(listeners, Listener{
		PID: 10, Port: 45454, Command: "java", Cwd: "/ws/task-a/workdir",
		address: netip.MustParseAddrPort("0.0.0.0:45454"),
	})
	envs, err = d.Detect(t.Context(), resolveTaskA, notOwned)
	if err != nil || len(envs) != 1 || envs[0].Kind == KindAndroidScreen || envs[0].URL != "" {
		t.Fatalf("detect = %+v, %v; want no screen or URL when apksim listens off loopback", envs, err)
	}
}
