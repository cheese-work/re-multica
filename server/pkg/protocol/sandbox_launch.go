package protocol

// SandboxLaunch is the launcher-confirmed state of a single execution.
type SandboxLaunch struct {
	State           string `json:"state"`
	HostMaintenance bool   `json:"host_maintenance,omitempty"`
}

func (r SandboxLaunch) Valid() bool {
	return r.State == "off" || (r.State == "on" && !r.HostMaintenance)
}
