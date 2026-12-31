package daemon

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

var readMachineIDOnce = sync.OnceValue(readMachineID)
var macMachineID = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)

func readMachineID() string {
	switch runtime.GOOS {
	case "linux":
		data, err := os.ReadFile("/etc/machine-id")
		if err == nil {
			return string(data)
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		data, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
		if match := macMachineID.FindSubmatch(data); err == nil && len(match) == 2 {
			return string(match[1])
		}
	}
	return ""
}

// The raw OS identity stays on the host. The grouping hint is stable across
// daemon accounts in a workspace and differs across workspaces.
func runtimeHostID(machineID, workspaceID string) string {
	id, err := uuid.Parse(strings.TrimSpace(machineID))
	if err != nil || id == uuid.Nil || workspaceID == "" {
		return ""
	}
	mac := hmac.New(sha256.New, id[:])
	mac.Write([]byte("multica/runtime-host/v1:" + workspaceID))
	return hex.EncodeToString(mac.Sum(nil))
}
