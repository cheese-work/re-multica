//go:build !unix

// Package updatetx has no managed installations on this platform.
package updatetx

// Exclusive runs write; nothing else owns the installation here.
func Exclusive(_ string, write func() error) error { return write() }
