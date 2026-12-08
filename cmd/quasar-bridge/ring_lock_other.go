//go:build !unix

package main

// ringLocked: led-painter only exists on the speaker, which runs Linux.
func ringLocked(string) bool { return false }
