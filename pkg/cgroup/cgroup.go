// Package cgroup provides cgroups v2 integration for job resource control.
//
// This package implements resource limits for jobs using Linux cgroups v2
// (the unified hierarchy). It supports:
//   - CPU limits via cpu.max (percentage of CPU time)
//   - Memory limits via memory.max (hard limit in bytes)
//   - Disk I/O limits via io.max (read/write bandwidth)
//
// Cgroups v2 Requirements:
//   - Linux kernel 4.15+ (5.14+ for cgroup.kill)
//   - Unified cgroup hierarchy mounted at /sys/fs/cgroup
//   - Appropriate permissions (usually root) to create cgroups
//
// Each job gets its own cgroup under /sys/fs/cgroup/jobworker/{job-id}/,
// which provides:
//   - Process isolation (children inherit the cgroup)
//   - Resource accounting (usage stats available)
//   - Clean termination (cgroup.kill terminates all processes)
//
// For systems without cgroup support, use NullManager as a fallback.
package cgroup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TODO: Add configuration for cgroup base path.
// Consider making this configurable via environment variable JOBWORKER_CGROUP_PATH.

const (
	// CgroupBasePath is the standard mount point for cgroups v2 on Linux.
	// This is where the unified cgroup hierarchy is mounted.
	CgroupBasePath = "/sys/fs/cgroup"

	// JobWorkerCgroup is the parent cgroup directory for all job worker jobs.
	// All jobs are created as subdirectories under this path.
	JobWorkerCgroup = "jobworker"
)

var (
	// ErrCgroupNotSupported is returned when cgroups v2 is not available.
	// This typically means the system is using cgroups v1 or cgroups is not mounted.
	ErrCgroupNotSupported = errors.New("cgroups v2 not supported on this system")

	// ErrCgroupExists is returned when attempting to create a cgroup
	// for a job ID that already has an existing cgroup.
	ErrCgroupExists = errors.New("cgroup already exists")

	// ErrCgroupNotFound is returned when operations are attempted
	// on a cgroup that doesn't exist (job not started or already cleaned up).
	ErrCgroupNotFound = errors.New("cgroup not found")
)

// Limits defines resource constraints for a job.
// All limits are optional - a zero value means "no limit" (unlimited).
//
// These limits are enforced by the Linux kernel via cgroups v2,
// providing hard guarantees that processes cannot exceed them.
type Limits struct {
	// CPUPercent is the CPU limit as a percentage (1-100).
	// For example, 50 means the job can use at most 50% of one CPU core.
	// 0 means unlimited CPU usage.
	CPUPercent uint32

	// MemoryBytes is the memory limit in bytes.
	// If the job exceeds this limit, the OOM killer will terminate it.
	// 0 means unlimited memory usage.
	MemoryBytes uint64

	// IOReadBPS is the disk I/O read limit in bytes per second.
	// Applies to the root filesystem device.
	// 0 means unlimited read bandwidth.
	IOReadBPS uint64

	// IOWriteBPS is the disk I/O write limit in bytes per second.
	// Applies to the root filesystem device.
	// 0 means unlimited write bandwidth.
	IOWriteBPS uint64
}

// Manager handles cgroup lifecycle operations for jobs.
// It creates, configures, and removes cgroups under the jobworker hierarchy.
//
// Thread Safety: Manager methods are safe for concurrent use.
type Manager struct {
	basePath string // Path to the jobworker parent cgroup
}

// NewManager creates a new cgroup manager and verifies cgroups v2 support.
//
// This function:
//  1. Checks for cgroups v2 by looking for cgroup.controllers
//  2. Creates the jobworker parent cgroup if it doesn't exist
//  3. Enables cpu, memory, and io controllers for child cgroups
//
// Returns ErrCgroupNotSupported if cgroups v2 is not available.
// Requires appropriate permissions (usually root) to create cgroups.
func NewManager() (*Manager, error) {
	basePath := filepath.Join(CgroupBasePath, JobWorkerCgroup)

	// Check if cgroups v2 is available by looking for cgroup.controllers
	// This file only exists in the cgroups v2 unified hierarchy
	controllersPath := filepath.Join(CgroupBasePath, "cgroup.controllers")
	if _, err := os.Stat(controllersPath); err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCgroupNotSupported
		}
		return nil, fmt.Errorf("checking cgroups v2 support: %w", err)
	}

	// Create the jobworker parent cgroup if it doesn't exist
	// This is where all job cgroups will be created
	if err := os.MkdirAll(basePath, 0755); err != nil {
		return nil, fmt.Errorf("creating jobworker cgroup: %w", err)
	}

	// Enable controllers for the parent cgroup so children can use them
	if err := enableControllers(basePath); err != nil {
		// Non-fatal: controllers might already be enabled or not available
		// In production, this should be logged but we continue anyway
	}

	return &Manager{basePath: basePath}, nil
}

// enableControllers enables cpu, memory, and io controllers for child cgroups.
// This is done by writing "+controller" to the parent's cgroup.subtree_control file.
//
// In cgroups v2, controllers must be explicitly enabled in the parent before
// they can be used by children. This function enables all controllers we might need.
func enableControllers(path string) error {
	// Find the parent cgroup to enable controllers for this subtree
	parentPath := filepath.Dir(path)
	controllersFile := filepath.Join(parentPath, "cgroup.subtree_control")

	// Try to enable each controller we need
	// Failures are ignored because:
	// 1. Controller might not be available on this system
	// 2. Controller might already be enabled
	// 3. We might not have permission (non-root)
	controllers := []string{"cpu", "memory", "io"}
	for _, ctrl := range controllers {
		content := fmt.Sprintf("+%s", ctrl)
		if err := os.WriteFile(controllersFile, []byte(content), 0644); err != nil {
			// Controller might not be available, continue with others
			continue
		}
	}

	return nil
}

// CreateCgroup creates a new cgroup directory for a job and applies resource limits.
//
// The cgroup is created at /sys/fs/cgroup/jobworker/{jobID}/ with the specified
// resource limits written to the appropriate control files.
//
// Returns ErrCgroupExists if a cgroup for this job ID already exists.
// If limit application fails, the cgroup directory is cleaned up.
func (m *Manager) CreateCgroup(jobID string, limits *Limits) error {
	cgroupPath := filepath.Join(m.basePath, jobID)

	// Prevent duplicate cgroups for the same job
	if _, err := os.Stat(cgroupPath); err == nil {
		return ErrCgroupExists
	}

	// Create the cgroup directory - this is how cgroups are created in v2
	if err := os.Mkdir(cgroupPath, 0755); err != nil {
		return fmt.Errorf("creating cgroup directory: %w", err)
	}

	// Apply resource limits by writing to control files
	if limits != nil {
		if err := m.applyLimits(cgroupPath, limits); err != nil {
			// Clean up on failure to avoid orphaned cgroups
			os.Remove(cgroupPath)
			return fmt.Errorf("applying limits: %w", err)
		}
	}

	return nil
}

// applyLimits writes resource limits to the appropriate cgroup control files.
// Each limit type has its own control file with a specific format.
func (m *Manager) applyLimits(cgroupPath string, limits *Limits) error {
	// CPU limit: cpu.max format is "$QUOTA $PERIOD" in microseconds
	// Example: "50000 100000" means 50ms quota per 100ms period = 50% CPU
	// We use a fixed period of 100ms (100000us) and calculate quota from percentage
	if limits.CPUPercent > 0 && limits.CPUPercent <= 100 {
		quota := limits.CPUPercent * 1000 // Convert percentage to microseconds per 100ms
		content := fmt.Sprintf("%d 100000", quota)
		if err := writeFile(filepath.Join(cgroupPath, "cpu.max"), content); err != nil {
			return fmt.Errorf("setting CPU limit: %w", err)
		}
	}

	// Memory limit: memory.max is simply the limit in bytes
	// When exceeded, the OOM killer terminates processes in the cgroup
	if limits.MemoryBytes > 0 {
		content := strconv.FormatUint(limits.MemoryBytes, 10)
		if err := writeFile(filepath.Join(cgroupPath, "memory.max"), content); err != nil {
			return fmt.Errorf("setting memory limit: %w", err)
		}
	}

	// I/O limits: io.max format is "$MAJ:$MIN rbps=$READ wbps=$WRITE"
	// We need to specify the block device by major:minor numbers
	// rbps = read bytes per second, wbps = write bytes per second
	if limits.IOReadBPS > 0 || limits.IOWriteBPS > 0 {
		// Get the root device major:minor numbers
		majMin, err := getRootDeviceMajMin()
		if err != nil {
			// Non-fatal: I/O limits might not work on all systems (e.g., containers)
			return nil
		}

		// Build the io.max content string
		var parts []string
		parts = append(parts, majMin)
		if limits.IOReadBPS > 0 {
			parts = append(parts, fmt.Sprintf("rbps=%d", limits.IOReadBPS))
		}
		if limits.IOWriteBPS > 0 {
			parts = append(parts, fmt.Sprintf("wbps=%d", limits.IOWriteBPS))
		}

		content := strings.Join(parts, " ")
		if err := writeFile(filepath.Join(cgroupPath, "io.max"), content); err != nil {
			// Non-fatal: I/O controller might not be available
			return nil
		}
	}

	return nil
}

// getRootDeviceMajMin returns the major:minor device numbers for the root filesystem.
// This is needed for I/O limits which are applied per-device.
//
// Parses /proc/self/mountinfo to find the device backing the root filesystem.
// Falls back to 8:0 (common for /dev/sda) if detection fails.
func getRootDeviceMajMin() (string, error) {
	// /proc/self/mountinfo contains mount information including device numbers
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", err
	}

	// Parse each line looking for the root mount point
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		fields := strings.Fields(line)
		// Format: ID PARENT MAJ:MIN ROOT MOUNT_POINT ...
		if len(fields) >= 5 && fields[4] == "/" {
			// Field 2 is major:minor
			return fields[2], nil
		}
	}

	// Default to 8:0 (common major:minor for /dev/sda)
	return "8:0", nil
}

// writeFile is a helper that writes content to a file.
// Used for writing to cgroup control files.
func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0644)
}

// AddProcess adds a process to the job's cgroup by writing its PID to cgroup.procs.
// Once added, the process (and all its children) are subject to the cgroup's limits.
//
// This should be called after the process is started but before it does significant work.
// The process must exist and must be allowed to be moved to this cgroup.
func (m *Manager) AddProcess(jobID string, pid int) error {
	cgroupPath := filepath.Join(m.basePath, jobID)

	// Verify the cgroup exists
	if _, err := os.Stat(cgroupPath); os.IsNotExist(err) {
		return ErrCgroupNotFound
	}

	// Write the PID to cgroup.procs to move the process into this cgroup
	procsFile := filepath.Join(cgroupPath, "cgroup.procs")
	content := strconv.Itoa(pid)

	if err := os.WriteFile(procsFile, []byte(content), 0644); err != nil {
		return fmt.Errorf("adding process to cgroup: %w", err)
	}

	return nil
}

// GetProcesses returns all PIDs currently in the job's cgroup.
// This includes the main process and any children that haven't exited.
//
// An empty list means all processes have exited and the cgroup can be removed.
func (m *Manager) GetProcesses(jobID string) ([]int, error) {
	cgroupPath := filepath.Join(m.basePath, jobID)

	// Read the list of PIDs from cgroup.procs
	procsFile := filepath.Join(cgroupPath, "cgroup.procs")
	data, err := os.ReadFile(procsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrCgroupNotFound
		}
		return nil, fmt.Errorf("reading cgroup processes: %w", err)
	}

	// Parse the PID list (one PID per line)
	var pids []int
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, line := range lines {
		if line == "" {
			continue
		}
		pid, err := strconv.Atoi(line)
		if err != nil {
			continue // Skip malformed lines
		}
		pids = append(pids, pid)
	}

	return pids, nil
}

// KillAll terminates all processes in the cgroup using cgroup.kill.
// This is the most reliable way to ensure all processes (including children) are killed.
//
// cgroup.kill is available in Linux kernel 5.14+. For older kernels, falls back
// to manually killing each process via SIGKILL.
func (m *Manager) KillAll(jobID string) error {
	cgroupPath := filepath.Join(m.basePath, jobID)
	killFile := filepath.Join(cgroupPath, "cgroup.kill")

	// cgroup.kill is the preferred method - write "1" to kill all processes atomically
	if err := os.WriteFile(killFile, []byte("1"), 0644); err != nil {
		// cgroup.kill might not be available (requires kernel 5.14+)
		// Fall back to killing processes individually
		return m.killProcessesManually(jobID)
	}

	return nil
}

// killProcessesManually sends SIGKILL to each process in the cgroup individually.
// This is a fallback for systems without cgroup.kill support.
//
// Note: This is less reliable than cgroup.kill because new children could be
// forked between reading the process list and killing them.
func (m *Manager) killProcessesManually(jobID string) error {
	pids, err := m.GetProcesses(jobID)
	if err != nil {
		return err
	}

	// Send SIGKILL to each process
	for _, pid := range pids {
		proc, err := os.FindProcess(pid)
		if err != nil {
			continue // Process might have already exited
		}
		proc.Kill() // Ignore errors - process might have exited
	}

	return nil
}

// RemoveCgroup removes the cgroup directory after all processes have exited.
// The cgroup can only be removed when it contains no processes.
//
// This should be called during job cleanup after the job has terminated.
// Returns nil if the cgroup doesn't exist (already removed or never created).
func (m *Manager) RemoveCgroup(jobID string) error {
	cgroupPath := filepath.Join(m.basePath, jobID)

	// os.Remove will fail if the directory is not empty (has processes)
	// This is the expected kernel behavior for cgroups
	if err := os.Remove(cgroupPath); err != nil {
		if os.IsNotExist(err) {
			return nil // Already removed
		}
		return fmt.Errorf("removing cgroup: %w", err)
	}

	return nil
}

// Path returns the filesystem path for a job's cgroup directory.
// This can be used to directly read cgroup statistics or control files.
func (m *Manager) Path(jobID string) string {
	return filepath.Join(m.basePath, jobID)
}

// Exists returns true if a cgroup directory exists for the given job.
// This can be used to check if a job has been properly initialized.
func (m *Manager) Exists(jobID string) bool {
	cgroupPath := filepath.Join(m.basePath, jobID)
	_, err := os.Stat(cgroupPath)
	return err == nil
}

// NullManager is a no-op cgroup manager that doesn't enforce any limits.
// Use this as a fallback when:
//   - Running on systems without cgroup v2 support (macOS, older Linux)
//   - Running without root privileges
//   - Running unit tests that don't need real resource limits
//
// All operations succeed silently without doing anything.
type NullManager struct{}

// NewNullManager creates a NullManager instance.
// This is useful for testing or running on non-Linux systems.
func NewNullManager() *NullManager {
	return &NullManager{}
}

// CreateCgroup is a no-op that always succeeds.
func (m *NullManager) CreateCgroup(jobID string, limits *Limits) error {
	return nil
}

// AddProcess is a no-op that always succeeds.
func (m *NullManager) AddProcess(jobID string, pid int) error {
	return nil
}

// GetProcesses always returns an empty list.
func (m *NullManager) GetProcesses(jobID string) ([]int, error) {
	return nil, nil
}

// KillAll is a no-op that always succeeds.
// Note: When using NullManager, you must rely on other mechanisms
// to ensure child processes are terminated (e.g., process groups).
func (m *NullManager) KillAll(jobID string) error {
	return nil
}

// RemoveCgroup is a no-op that always succeeds.
func (m *NullManager) RemoveCgroup(jobID string) error {
	return nil
}

// Path returns an empty string since no cgroup exists.
func (m *NullManager) Path(jobID string) string {
	return ""
}

// Exists always returns false since NullManager doesn't create cgroups.
func (m *NullManager) Exists(jobID string) bool {
	return false
}

// CgroupManager defines the interface for cgroup operations.
// This abstraction allows swapping between real cgroups (Manager)
// and no-op (NullManager) implementations.
//
// Both Manager and NullManager implement this interface, allowing
// the worker to work on systems with and without cgroup support.
type CgroupManager interface {
	// CreateCgroup creates a new cgroup for a job with optional resource limits.
	CreateCgroup(jobID string, limits *Limits) error

	// AddProcess adds a running process to the job's cgroup.
	AddProcess(jobID string, pid int) error

	// GetProcesses returns all PIDs currently in the cgroup.
	GetProcesses(jobID string) ([]int, error)

	// KillAll terminates all processes in the cgroup.
	KillAll(jobID string) error

	// RemoveCgroup removes the cgroup directory (must be empty).
	RemoveCgroup(jobID string) error

	// Path returns the filesystem path to the cgroup directory.
	Path(jobID string) string

	// Exists checks if a cgroup exists for the given job.
	Exists(jobID string) bool
}
