package main

import "fmt"

// heldQueues lists the providers the daemon stopped claiming for (RC-328).
func heldQueues(health map[string]any) []string {
	held, _ := health["held_providers"].([]any)
	out := make([]string, len(held))
	for i, h := range held {
		out[i] = fmt.Sprint(h)
	}
	return out
}
