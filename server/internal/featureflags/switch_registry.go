package featureflags

import (
	_ "embed"
	"encoding/json"
	"slices"
)

//go:embed switches.json
var switchRegistryJSON []byte

var switchRegistry = func() []Switch {
	var registry []Switch
	if err := json.Unmarshal(switchRegistryJSON, &registry); err != nil {
		panic("invalid embedded switch registry: " + err.Error())
	}
	return registry
}()

func SwitchRegistry() []Switch {
	return slices.Clone(switchRegistry)
}

func BooleanState(enabled bool) State {
	if enabled {
		return On
	}
	return Off
}

func SanitizeMachineSwitches(reported map[string]State) map[string]State {
	result := make(map[string]State)
	for _, item := range switchRegistry {
		if item.Kind != "machine" {
			continue
		}
		switch state := reported[item.Key]; state {
		case On, Off, LogOnly, Unknown:
			result[item.Key] = state
		}
	}
	return result
}
