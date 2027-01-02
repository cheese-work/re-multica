package featureflags

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSwitchListProjection(t *testing.T) {
	registry := []Switch{
		{Key: "SERVER", Kind: "server", ReviewOn: "2027-01-01"},
		{Key: "WORKSPACE", Kind: "workspace", ReviewOn: "2027-01-02"},
		{Key: "MACHINE", Kind: "machine", ReviewOn: "2027-01-01"},
	}
	reader := func(row Switch) State {
		if row.Kind == "server" {
			t.Fatal("read hidden server row")
		}
		return Off
	}
	machines := []MachineReport{
		{Name: "up", Online: true, Switches: map[string]State{"MACHINE": On}},
		{Name: "old", Online: true},
		{Name: "down", Switches: map[string]State{"MACHINE": Off}},
		{Name: "invalid", Online: true, Switches: map[string]State{"MACHINE": "raw-value"}},
	}
	now := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	list := ProjectSwitches(registry, false, reader, machines, now)
	if list.ServerRows != "hidden" || len(list.Rows) != 2 || list.Rows[0].State != Off || list.Rows[0].Overdue {
		t.Fatalf("unexpected workspace response: %+v", list)
	}
	row := list.Rows[1]
	if row.State != Unknown || !row.Overdue || len(row.Machines) != 4 {
		t.Fatalf("unexpected machine row: %+v", row)
	}
	for i, want := range []State{On, Unknown, Unknown, Unknown} {
		if row.Machines[i].State != want {
			t.Errorf("machine %s: want %s, got %s", row.Machines[i].Name, want, row.Machines[i].State)
		}
	}
	body, err := json.Marshal(list)
	if err != nil || strings.Contains(string(body), "raw-value") {
		t.Fatalf("unsafe response: %s (%v)", body, err)
	}
}

func TestSwitchListOnAndSecretStates(t *testing.T) {
	registry := []Switch{
		{Key: "SERVER", Kind: "server", ReviewOn: "2026-12-31"},
		{Key: "MACHINE", Kind: "machine", ReviewOn: "2026-12-31"},
	}
	list := ProjectSwitches(registry, true, func(Switch) State { return Set }, []MachineReport{
		{Name: "up", Online: true, Switches: map[string]State{"MACHINE": On}},
	}, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	if list.ServerRows != "visible" || list.Rows[0].State != Set || !list.Rows[0].Overdue ||
		list.Rows[1].State != On || list.Rows[1].Overdue {
		t.Fatalf("unexpected response: %+v", list)
	}
}

func TestSwitchListMixedMachinePriority(t *testing.T) {
	machines := []MachineReport{
		{Name: "unknown"},
		{Name: "observe", Online: true, Switches: map[string]State{"MACHINE": LogOnly}},
		{Name: "disabled", Online: true, Switches: map[string]State{"MACHINE": Off}},
		{Name: "enabled", Online: true, Switches: map[string]State{"MACHINE": On}},
	}
	for i, want := range []State{Off, LogOnly, Unknown, On} {
		selected := append([]MachineReport(nil), machines...)
		switch i {
		case 1:
			selected = append(selected[:2], selected[3:]...)
		case 2:
			selected = []MachineReport{machines[0], machines[3]}
		case 3:
			selected = machines[3:]
		}
		if got, _ := projectMachineStates("MACHINE", selected); got != want {
			t.Errorf("case %d: got %s, want %s", i, got, want)
		}
	}
}
