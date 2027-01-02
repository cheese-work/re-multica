package protocol

type DraftReservationRequest struct {
	Head    string `json:"head,omitempty"`
	Base    string `json:"base,omitempty"`
	Release string `json:"release,omitempty"`
}

type DraftReservationResult struct {
	Checked    bool   `json:"checked"`
	ID         string `json:"id,omitempty"`
	ExistingPR int32  `json:"existing_pr,omitempty"`
}
