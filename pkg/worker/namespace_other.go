//go:build !linux

// Package worker provides stubs for namespace isolation on non-Linux systems.
//
// Linux namespaces are not available on non-Linux systems (macOS, Windows, etc.).
// This file provides no-op implementations that allow the code to compile and run
// without namespace isolation on these platforms.
package worker

import (
	"syscall"
)

// configureSysProcAttr returns the SysProcAttr configured for process isolation.
// On non-Linux systems, namespaces are not available, so only process groups
// are configured for signal delivery.
//
// The enableNamespaces parameter is ignored since namespaces are not supported.
func configureSysProcAttr(enableNamespaces bool) *syscall.SysProcAttr {
	// Namespaces are not supported on non-Linux systems
	// Only configure process groups for signal delivery
	return &syscall.SysProcAttr{
		Setpgid: true, // Create new process group
	}
}

// namespacesSupported returns false on non-Linux systems.
func namespacesSupported() bool {
	return false
}
