package protocol

type ClaimPause string

const (
	LowDisk    ClaimPause = "low_disk"
	LowMemory  ClaimPause = "low_memory"
	UpdateHold ClaimPause = "update_hold"
)

// RestartInstance is advertised only by standalone CLI processes. ID is
// generated once per boot and stays the same across network reconnects.
type RestartInstance struct {
	Checkouts     *CheckoutReports `json:"checkouts,omitempty"`
	Reason        ClaimPause       `json:"claims_paused_reason,omitempty"`
	PausedSeconds int64            `json:"claims_paused_seconds,omitempty"`

	ID          string `json:"id"`
	Profile     string `json:"profile"`
	PID         int    `json:"pid"`
	ActiveTasks int64  `json:"active_tasks"`
	// MaxTasks is the daemon's live task slot limit; zero from a daemon that
	// cannot change it without a restart.
	MaxTasks int `json:"max_concurrent_tasks,omitempty"`
	// Distinguishes a modern daemon that reports no hold from a legacy heartbeat.
	ClaimPauseReported bool `json:"claim_pause_reported,omitempty"`
}

// MaxDaemonConcurrentTasks bounds a daemon's live task slot limit.
const MaxDaemonConcurrentTasks = 100

// A restart carries no command, arguments, target version or environment.
type PendingRestart struct {
	ID          string `json:"id"`
	InstanceID  string `json:"instance_id"`
	WorkspaceID string `json:"workspace_id"`
	OwnerID     string `json:"owner_id"`
}

// RestartRegistration describes the requesting workspace only. Never send
// local paths, the config file, or diagnostics from other workspaces.
type RestartRegistration struct {
	Registered int      `json:"registered"`
	Failed     []string `json:"failed,omitempty"`
	Fallback   []string `json:"fallback,omitempty"`
	Incomplete bool     `json:"incomplete"`
}

type RestartReport struct {
	Status       string               `json:"status"`
	Instance     RestartInstance      `json:"instance"`
	Receipt      string               `json:"receipt,omitempty"`
	Registration *RestartRegistration `json:"registration,omitempty"`
}

type RestartGrant struct {
	ID      string `json:"id"`
	Receipt string `json:"receipt"`
}

// CheckoutProbe binds one pending run to one prior checkout.
type CheckoutProbe struct {
	TaskID  string `json:"task_id"`
	Key     string `json:"key"`
	WorkDir string `json:"work_dir"`
	URL     string `json:"url"`
}
type CheckoutProof struct {
	RemoteVerified bool   `json:"remote_verified,omitempty"`
	Key            string `json:"key"`
	Branch         string `json:"branch"`
	SHA            string `json:"sha"`
}

// A machine can host multiple runtimes. Advance each cursor even if its
// checkout was dirty. A missing proof never permits a move.
type CheckoutReports map[string]CheckoutProgress
type CheckoutProgress struct {
	After string         `json:"after"`
	Proof *CheckoutProof `json:"proof,omitempty"`
}

func (reports *CheckoutReports) For(runtime string) CheckoutProgress {
	if reports == nil {
		return CheckoutProgress{}
	}
	return (*reports)[runtime]
}
