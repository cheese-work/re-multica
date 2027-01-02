package localenv

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/multica-ai/multica/server/pkg/protocol"
)

const (
	KindAndroidScreen = protocol.EnvironmentKindAndroidScreen
	KindAndroidATD    = protocol.EnvironmentKindAndroidATD
)

var screenSignature = []byte("\x89PNG\r\n\x1a\n")

type screenSource struct {
	serial  string
	started int64
}

func androidScreenPort(args string, listeners []Listener) int {
	ports := make(map[int]bool)
	for _, l := range listeners {
		if !l.address.Addr().Unmap().IsLoopback() {
			return 0
		}
		ports[l.Port] = true
	}
	fields := strings.Fields(args)
	for i := 1; i+1 < len(fields); i++ {
		switch fields[i] {
		case "-port", "-ports":
			console, adb, pair := strings.Cut(fields[i+1], ",")
			first, err := strconv.Atoi(console)
			if err != nil {
				return 0
			}
			second := first + 1
			if fields[i] == "-ports" {
				second, err = strconv.Atoi(adb)
				if !pair || err != nil {
					return 0
				}
			}
			if first >= 5554 && first <= 5682 && first != second && ports[first] && ports[second] {
				return first
			}
			return 0
		}
	}
	console := 0
	for port := 5554; port <= 5682; port += 2 {
		if ports[port] && ports[port+1] {
			if console != 0 {
				return 0
			}
			console = port
		}
	}
	return console
}

func androidATD(avd string) bool {
	if !filepath.IsLocal(avd) || filepath.Base(avd) != avd || strings.ContainsAny(avd, `/\`) {
		return false
	}
	dir := os.Getenv("ANDROID_AVD_HOME")
	if dir == "" {
		home := os.Getenv("ANDROID_USER_HOME")
		if home == "" {
			user, err := os.UserHomeDir()
			if err != nil {
				return false
			}
			home = filepath.Join(user, ".android")
		}
		dir = filepath.Join(home, "avd")
	}
	path := filepath.Join(dir, avd+".avd", "config.ini")
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, tag, _ := strings.Cut(line, "=")
		if strings.TrimSpace(key) == "tag.id" {
			tag = strings.TrimSpace(tag)
			return tag == "aosp_atd" || tag == "google_atd"
		}
	}
	return false
}

// ScreenFrame captures one PNG from the detected process generation. A caller
// must obtain env from its task's current detector snapshot.
func (d *Detector) ScreenFrame(ctx context.Context, env Environment) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	current := func() bool {
		listeners, err := d.list(ctx)
		if err != nil {
			return false
		}
		var owned []Listener
		for _, l := range listeners {
			if l.PID == env.pid {
				if l.started != env.screen.started || !l.address.Addr().Unmap().IsLoopback() {
					return false
				}
				owned = append(owned, l)
			}
		}
		if len(owned) == 0 {
			return false
		}
		proc := d.inspect(ctx, []int{env.pid})[env.pid]
		return env.screen.serial == screenSerial(owned, proc)
	}
	if env.Kind != KindAndroidScreen || env.screen.started == 0 || !current() {
		return nil, ErrUnknown
	}
	adb, err := screenADB()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, adb, "-H", "127.0.0.1", "-P", "5037", "-s", env.screen.serial, "exec-out", "screencap", "-p")
	frame, err := readScreenPNG(cmd)
	if err != nil {
		return nil, err
	}
	if !current() {
		return nil, ErrUnknown
	}
	return frame, nil
}

func screenADB() (string, error) {
	home, _ := os.UserHomeDir()
	for _, sdk := range []string{os.Getenv("ANDROID_HOME"), os.Getenv("ANDROID_SDK_ROOT"), filepath.Join(home, "Android", "Sdk")} {
		if !filepath.IsAbs(sdk) {
			continue
		}
		if adb, err := exec.LookPath(filepath.Join(sdk, "platform-tools", "adb")); err == nil {
			return adb, nil
		}
	}
	return exec.LookPath("adb")
}

func isAPKSIM(command, args string) bool {
	switch strings.ToLower(command) {
	case "apksim":
		return true
	case "java":
		// The bundled JVM owns the listener on macOS.
		return strings.Contains(args, "/work/jre/bin/java ") &&
			strings.Contains(args, "/work/apksim.jar:") && strings.Contains(args, " dev.apksim.Main ")
	default:
		return false
	}
}

func screenSerial(owned []Listener, proc Process) string {
	first := owned[0]
	if isAPKSIM(first.Command, proc.Args) {
		if port := androidScreenPort("", owned); port != 0 {
			return fmt.Sprintf("emulator-%d", port)
		}
		for _, l := range owned {
			if l.Port != first.Port || !l.address.Addr().Unmap().IsLoopback() {
				return ""
			}
		}
		return fmt.Sprintf("127.0.0.1:%d", first.Port)
	}
	if androidEmulatorName(first.Command, proc.Args) != "" {
		if port := androidScreenPort(proc.Args, owned); port != 0 {
			return fmt.Sprintf("emulator-%d", port)
		}
	}
	return ""
}

func readScreenPNG(cmd *exec.Cmd) ([]byte, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	frame, readErr := io.ReadAll(io.LimitReader(stdout, protocol.MaxScreenFrame+1))
	if readErr != nil || len(frame) > protocol.MaxScreenFrame {
		_ = cmd.Process.Kill()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || len(frame) > protocol.MaxScreenFrame || !bytes.HasPrefix(frame, screenSignature) {
		return nil, errors.New("device did not return a bounded PNG frame")
	}
	return frame, nil
}
