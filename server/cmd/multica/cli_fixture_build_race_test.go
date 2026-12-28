//go:build race

package main

// Match the parent's instrumentation to reuse its compiled dependency objects.
var cliFixtureBuildFlags = []string{"-race"}
