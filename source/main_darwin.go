//go:build darwin

package main

import "runtime"

func init() {
	// macOS AppKit requires [NSApp run] and NSStatusBar UI calls to run on OS Thread 0.
	runtime.LockOSThread()
}
