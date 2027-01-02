package inbox

import (
	"encoding/json"

	"github.com/multica-ai/multica/server/internal/middleware"
)

// ReadVolumeReport contains only workspace totals and metadata about the
// triggering request. The run ID is projected through current access checks.
type ReadVolumeReport struct {
	middleware.ReadVolumeAlert
	ReaderName     string `json:"reader_name"`
	ReaderEmail    string `json:"reader_email"`
	ViewerIsReader bool   `json:"viewer_is_reader"`
	AgentName      string `json:"agent_name,omitempty"`
	IssueKey       string `json:"issue_key,omitempty"`
}

// Details uses the inbox's existing string-valued details contract.
func (report ReadVolumeReport) Details() []byte {
	encoded, _ := json.Marshal(report)
	details, _ := json.Marshal(map[string]string{"read_volume_report": string(encoded)})
	return details
}

func ParseReadVolumeReport(details []byte) (ReadVolumeReport, bool) {
	var outer map[string]string
	var report ReadVolumeReport
	if json.Unmarshal(details, &outer) != nil || json.Unmarshal([]byte(outer["read_volume_report"]), &report) != nil {
		return ReadVolumeReport{}, false
	}
	return report, report.Reads > 0
}
