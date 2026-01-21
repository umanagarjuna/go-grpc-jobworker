//go:build linux

// Package worker provides Linux namespace support for process isolation.
//
// This file contains Linux-specific code for namespace isolation.
// It provides PID, mount, and network namespace isolation using clone flags.
package worker

import (
	"syscall"
)

// configureSysProcAttr returns the SysProcAttr configured for process isolation.
// On Linux, this includes:
//   - Setpgid: Create new process group for signal delivery
//   - Cloneflags (if namespaces enabled): Create isolated namespaces
//
// Namespace isolation creates:
//   - CLONE_NEWPID: Process ID namespace (isolated PID numbers, job sees PID 1)
//   - CLONE_NEWNS: Mount namespace (isolated filesystem view)
//   - CLONE_NEWNET: Network namespace (isolated network stack, no network by default)
//
// Note: Using namespaces requires root/CAP_SYS_ADMIN privileges.
func configureSysProcAttr(enableNamespaces bool) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{
		Setpgid: true, // Create new process group
	}

	if enableNamespaces {
		// Enable namespace isolation for stronger process isolation
		attr.Cloneflags = syscall.CLONE_NEWPID | syscall.CLONE_NEWNS | syscall.CLONE_NEWNET
	}

	return attr
}

// namespacesSupported returns true on Linux where namespaces are available.
func namespacesSupported() bool {
	return true
}
