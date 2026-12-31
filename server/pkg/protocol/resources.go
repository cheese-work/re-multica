package protocol

// Resources is one sample of a daemon's host, process and folders, keyed by
// ResourceGauges names. It carries numbers only, never a path.
type Resources map[string]float64

const (
	HostCPUPercent     = "host_cpu_percent"
	HostGPUPercent     = "host_gpu_percent"
	HostGPUUsed        = "host_gpu_memory_used_bytes"
	HostGPUTotal       = "host_gpu_memory_total_bytes"
	HostGPUTemperature = "host_gpu_temperature_celsius"
)

// ResourceGauges is every value the server accepts, with its metric help. A
// daemon leaves out what its platform does not measure.
var ResourceGauges = map[string]string{
	"host_cpus":                     "Logical CPUs of the host.",
	"host_cpu_busy_seconds_total":   "CPU seconds the host spent busy, over all CPUs (Linux only).",
	"host_load1":                    "One-minute load average of the host.",
	"host_memory_total_bytes":       "Physical memory of the host.",
	"host_memory_available_bytes":   "Memory the host can still hand out without swapping.",
	"host_swap_total_bytes":         "Swap space of the host.",
	"host_swap_used_bytes":          "Swap space in use on the host.",
	"host_disk_total_bytes":         "Size of the volume that holds the workspaces root.",
	"host_disk_free_bytes":          "Free bytes on the volume that holds the workspaces root.",
	"process_memory_bytes":          "Memory of the daemon process, without its children.",
	"process_goroutines":            "Goroutines of the daemon process.",
	"folder_children_truncated":     "Folder entries too large to size fully; their bytes are a lower bound.",
	"folder_workspaces_bytes":       "Allocated bytes of the task workspaces.",
	"folder_repo_cache_bytes":       "Allocated bytes of the bare repository cache.",
	"folder_trash_bytes":            "Allocated bytes waiting for deletion.",
	"folder_task_temp_bytes":        "Allocated bytes of the per-task temp folders.",
	"folder_codex_sessions_bytes":   "Allocated bytes of the per-issue Codex session stores.",
	"folder_claude_projects_bytes":  "Allocated bytes of Claude Code project transcripts.",
	"folder_profile_sessions_bytes": "Allocated bytes of the Hermes, DSH, Reasonix and Pi sessions.",
}
