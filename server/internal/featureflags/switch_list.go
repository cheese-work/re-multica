package featureflags

import "time"

type State string

const (
	On      State = "on"
	Off     State = "off"
	LogOnly State = "log-only"
	Unknown State = "unknown"
	Set     State = "set"
	Empty   State = "empty"
)

type Switch struct {
	Key      string `json:"key"`
	Kind     string `json:"kind"`
	Since    string `json:"since"`
	ReviewOn string `json:"review_on"`
	Issue    string `json:"issue"`
	By       string `json:"by"`
	Why      string `json:"why"`
	Needs    string `json:"needs"`
}

type MachineReport struct {
	Name     string
	Online   bool
	Switches map[string]State
}

type MachineState struct {
	Name  string `json:"name"`
	State State  `json:"state"`
}

type SwitchRow struct {
	Switch
	State    State          `json:"state"`
	Source   string         `json:"source"`
	Overdue  bool           `json:"overdue"`
	Machines []MachineState `json:"machines,omitempty"`
}

type SwitchList struct {
	ServerRows string      `json:"server_rows"`
	Rows       []SwitchRow `json:"rows"`
}

func ProjectSwitches(registry []Switch, operatorOwner bool, read func(Switch) State, machines []MachineReport, now time.Time) SwitchList {
	list := SwitchList{ServerRows: "hidden", Rows: make([]SwitchRow, 0, len(registry))}
	if operatorOwner {
		list.ServerRows = "visible"
	}
	today := now.UTC().Format(time.DateOnly)
	for _, item := range registry {
		if item.Kind == "server" && !operatorOwner {
			continue
		}
		row := SwitchRow{Switch: item, Source: item.Kind}
		if item.Kind == "machine" {
			row.State, row.Machines = projectMachineStates(item.Key, machines)
		} else {
			row.State = publicSwitchState(read(item))
		}
		row.Overdue = row.State != On && item.ReviewOn != "" && item.ReviewOn < today
		list.Rows = append(list.Rows, row)
	}
	return list
}

func projectMachineStates(key string, machines []MachineReport) (State, []MachineState) {
	states := make([]MachineState, 0, len(machines))
	summary := On
	for _, report := range machines {
		state := Unknown
		if report.Online {
			state = machineSwitchState(report.Switches[key])
		}
		switch {
		case state == Off:
			summary = Off
		case state == LogOnly && summary != Off:
			summary = LogOnly
		case state == Unknown && summary == On:
			summary = Unknown
		}
		states = append(states, MachineState{Name: report.Name, State: state})
	}
	if len(states) == 0 {
		summary = Unknown
	}
	return summary, states
}

func machineSwitchState(state State) State {
	switch state {
	case On, Off, LogOnly:
		return state
	default:
		return Unknown
	}
}

func publicSwitchState(state State) State {
	if state == Set || state == Empty {
		return state
	}
	return machineSwitchState(state)
}
