// Package cgroup tests verify both the real cgroup Manager and the NullManager fallback.
//
// These tests cover:
//   - NullManager no-op behavior (always works, useful for testing)
//   - Limits struct validation
//   - Real cgroup operations (skipped on systems without cgroups v2)
//   - Interface compliance
//
// The integration tests require:
//   - Linux with cgroups v2
//   - Root privileges (or appropriate cgroup permissions)
//
// Run with: go test -v ./pkg/cgroup/
package cgroup

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNullManager_Operations verifies that NullManager is a safe no-op.
// All operations should succeed without doing anything.
// This is important for running tests and on non-Linux systems.
func TestNullManager_Operations(t *testing.T) {
	m := NewNullManager()

	// All operations should succeed silently (no errors)
	if err := m.CreateCgroup("test-job", &Limits{CPUPercent: 50}); err != nil {
		t.Errorf("CreateCgroup failed: %v", err)
	}

	if err := m.AddProcess("test-job", 12345); err != nil {
		t.Errorf("AddProcess failed: %v", err)
	}

	pids, err := m.GetProcesses("test-job")
	if err != nil {
		t.Errorf("GetProcesses failed: %v", err)
	}
	if len(pids) != 0 {
		t.Errorf("Expected empty pids from NullManager, got %v", pids)
	}

	if err := m.KillAll("test-job"); err != nil {
		t.Errorf("KillAll failed: %v", err)
	}

	if err := m.RemoveCgroup("test-job"); err != nil {
		t.Errorf("RemoveCgroup failed: %v", err)
	}

	// Path should return empty string since no cgroup exists
	if m.Path("test-job") != "" {
		t.Error("Expected empty path from NullManager")
	}

	// Exists should always return false
	if m.Exists("test-job") {
		t.Error("Expected Exists to return false from NullManager")
	}
}

// TestLimits_Struct verifies that the Limits struct correctly stores values.
// This is a basic sanity check for the struct's field types.
func TestLimits_Struct(t *testing.T) {
	limits := &Limits{
		CPUPercent:  50,
		MemoryBytes: 512 * 1024 * 1024, // 512 MB
		IOReadBPS:   10 * 1024 * 1024,  // 10 MB/s
		IOWriteBPS:  5 * 1024 * 1024,   // 5 MB/s
	}

	if limits.CPUPercent != 50 {
		t.Errorf("Expected CPU 50%%, got %d", limits.CPUPercent)
	}
	if limits.MemoryBytes != 512*1024*1024 {
		t.Errorf("Expected memory 512MB, got %d", limits.MemoryBytes)
	}
	if limits.IOReadBPS != 10*1024*1024 {
		t.Errorf("Expected IO read 10MB/s, got %d", limits.IOReadBPS)
	}
	if limits.IOWriteBPS != 5*1024*1024 {
		t.Errorf("Expected IO write 5MB/s, got %d", limits.IOWriteBPS)
	}
}

// TestManager_Integration tests the real cgroup manager against the kernel.
// This test is automatically skipped on systems without cgroups v2 support
// or without the necessary permissions (usually requires root).
//
// The test verifies:
//   - Cgroup creation with resource limits
//   - Duplicate creation detection
//   - Process listing (empty when no processes added)
//   - Cgroup removal
func TestManager_Integration(t *testing.T) {
	// Check if cgroups v2 is available by looking for the controllers file
	controllersPath := filepath.Join(CgroupBasePath, "cgroup.controllers")
	if _, err := os.Stat(controllersPath); os.IsNotExist(err) {
		t.Skip("Cgroups v2 not available, skipping integration test")
	}

	// Check if we have write permissions by attempting to create the parent cgroup
	testPath := filepath.Join(CgroupBasePath, JobWorkerCgroup)
	if err := os.MkdirAll(testPath, 0755); err != nil {
		t.Skipf("Cannot create cgroup directory (need root?): %v", err)
	}
	os.Remove(testPath) // Clean up - NewManager will recreate it

	// Create the manager
	m, err := NewManager()
	if err != nil {
		if err == ErrCgroupNotSupported {
			t.Skip("Cgroups v2 not supported")
		}
		t.Skipf("Cannot create cgroup manager: %v", err)
	}

	jobID := "test-integration-job"

	// Clean up any existing test cgroup from previous test runs
	m.RemoveCgroup(jobID)

	// Create cgroup with limits
	limits := &Limits{
		CPUPercent:  50,                // 50% CPU
		MemoryBytes: 100 * 1024 * 1024, // 100 MB
	}

	if err := m.CreateCgroup(jobID, limits); err != nil {
		t.Fatalf("CreateCgroup failed: %v", err)
	}
	defer m.RemoveCgroup(jobID) // Clean up even if test fails

	// Verify cgroup was created
	if !m.Exists(jobID) {
		t.Error("Cgroup should exist after creation")
	}

	// Verify the path is correct
	expectedPath := filepath.Join(CgroupBasePath, JobWorkerCgroup, jobID)
	if m.Path(jobID) != expectedPath {
		t.Errorf("Expected path %s, got %s", expectedPath, m.Path(jobID))
	}

	// Attempt to create duplicate - should fail with ErrCgroupExists
	if err := m.CreateCgroup(jobID, limits); err != ErrCgroupExists {
		t.Errorf("Expected ErrCgroupExists for duplicate, got: %v", err)
	}

	// Get processes - should be empty since we haven't added any
	pids, err := m.GetProcesses(jobID)
	if err != nil {
		t.Fatalf("GetProcesses failed: %v", err)
	}
	if len(pids) != 0 {
		t.Errorf("Expected empty process list, got %v", pids)
	}

	// Remove the cgroup
	if err := m.RemoveCgroup(jobID); err != nil {
		t.Fatalf("RemoveCgroup failed: %v", err)
	}

	// Verify cgroup is gone
	if m.Exists(jobID) {
		t.Error("Cgroup should not exist after removal")
	}
}

// TestCgroupManager_Interface verifies that both Manager and NullManager
// implement the CgroupManager interface. This is a compile-time check.
func TestCgroupManager_Interface(t *testing.T) {
	// These assignments will fail to compile if the types don't implement the interface
	var _ CgroupManager = (*Manager)(nil)
	var _ CgroupManager = (*NullManager)(nil)
}
