// Package worker tests verify job lifecycle management functionality.
//
// These tests cover:
//   - Starting and waiting for simple commands
//   - Handling failed commands (non-zero exit)
//   - Stopping running jobs
//   - Output streaming and multiple readers
//   - Job listing and filtering
//   - Graceful shutdown
//
// Note: These tests use NullManager for cgroups to avoid requiring root
// or Linux cgroups v2. Cgroup-specific tests are in the cgroup package.
//
// Run with: go test -v -race ./pkg/worker/
package worker

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/teleport-jobworker/internal/buffer"
	"github.com/teleport-jobworker/pkg/cgroup"
)

// TestWorker_StartSimpleCommand verifies basic job execution.
// A simple echo command should complete successfully with exit code 0.
func TestWorker_StartSimpleCommand(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	jobID, err := w.Start(&StartRequest{
		Command: []string{"echo", "hello"},
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if jobID == "" {
		t.Fatal("Expected non-empty job ID")
	}

	// Wait for completion
	if err := w.Wait(jobID); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	// Check status
	job, err := w.Status(jobID)
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}

	if job.State != StateCompleted {
		t.Errorf("Expected state %s, got %s", StateCompleted, job.State)
	}
	if job.ExitCode != 0 {
		t.Errorf("Expected exit code 0, got %d", job.ExitCode)
	}

	// Check output
	output, err := w.GetOutput(jobID)
	if err != nil {
		t.Fatalf("GetOutput failed: %v", err)
	}
	if !strings.Contains(string(output), "hello") {
		t.Errorf("Expected output to contain 'hello', got: %s", output)
	}
}

// TestWorker_StartFailingCommand verifies handling of non-zero exit codes.
// The job should be marked as Failed with the correct exit code.
func TestWorker_StartFailingCommand(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	// Run a command that exits with code 42
	jobID, err := w.Start(&StartRequest{
		Command: []string{"sh", "-c", "exit 42"},
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Wait for completion
	if err := w.Wait(jobID); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	// Verify the job failed with the expected exit code
	job, err := w.Status(jobID)
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}

	if job.State != StateFailed {
		t.Errorf("Expected state %s, got %s", StateFailed, job.State)
	}
	if job.ExitCode != 42 {
		t.Errorf("Expected exit code 42, got %d", job.ExitCode)
	}
}

// TestWorker_StartNonExistentCommand verifies error handling for invalid executables.
// Attempting to run a non-existent command should fail at start time.
func TestWorker_StartNonExistentCommand(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	_, err := w.Start(&StartRequest{
		Command: []string{"/nonexistent/command"},
		Owner:   "test",
	})
	if err == nil {
		t.Fatal("Expected error for non-existent command")
	}
}

// TestWorker_StartEmptyCommand verifies that empty commands are rejected.
// This is an input validation check.
func TestWorker_StartEmptyCommand(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	_, err := w.Start(&StartRequest{
		Command: []string{},
		Owner:   "test",
	})
	if err != ErrInvalidCommand {
		t.Fatalf("Expected ErrInvalidCommand, got: %v", err)
	}
}

// TestWorker_StopRunningJob verifies that running jobs can be stopped.
// The job should transition to StateStopped after being terminated.
func TestWorker_StopRunningJob(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
		StopTimeout:   2 * time.Second, // Short timeout for test
	})

	// Start a long-running job that we'll interrupt
	jobID, err := w.Start(&StartRequest{
		Command: []string{"sleep", "60"},
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Give the process time to actually start
	time.Sleep(100 * time.Millisecond)

	// Stop the job
	if err := w.Stop(jobID); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	// Wait for the job to fully terminate
	if err := w.Wait(jobID); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	// Verify it's marked as stopped (not completed or failed)
	job, err := w.Status(jobID)
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}

	if job.State != StateStopped {
		t.Errorf("Expected state %s, got %s", StateStopped, job.State)
	}
}

// TestWorker_StopNonExistentJob verifies error handling for invalid job IDs.
func TestWorker_StopNonExistentJob(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	err := w.Stop("nonexistent-job")
	if err != ErrJobNotFound {
		t.Fatalf("Expected ErrJobNotFound, got: %v", err)
	}
}

// TestWorker_StopCompletedJob verifies that completed jobs cannot be stopped.
// This is a valid edge case - the job finished before we tried to stop it.
func TestWorker_StopCompletedJob(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	// Run a command that completes quickly
	jobID, err := w.Start(&StartRequest{
		Command: []string{"true"}, // Exits immediately with code 0
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Wait for completion
	if err := w.Wait(jobID); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	// Try to stop the already-completed job
	err = w.Stop(jobID)
	if err != ErrJobNotRunning {
		t.Fatalf("Expected ErrJobNotRunning, got: %v", err)
	}
}

// TestWorker_StatusNonExistentJob verifies error handling for invalid job IDs.
func TestWorker_StatusNonExistentJob(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	_, err := w.Status("nonexistent-job")
	if err != ErrJobNotFound {
		t.Fatalf("Expected ErrJobNotFound, got: %v", err)
	}
}

// TestWorker_StreamOutput verifies that job output can be streamed.
// Output should be captured from the beginning and delivered in order.
func TestWorker_StreamOutput(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	// Start a job that produces output over time
	jobID, err := w.Start(&StartRequest{
		Command: []string{"sh", "-c", "echo one; sleep 0.1; echo two; sleep 0.1; echo three"},
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Get output reader
	reader, err := w.StreamOutput(jobID)
	if err != nil {
		t.Fatalf("StreamOutput failed: %v", err)
	}

	// Read all output with a timeout
	var output bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for {
		chunk, err := reader.ReadChunkContext(ctx)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("ReadChunk failed: %v", err)
		}
		output.Write(chunk.Data)
	}

	// Verify all expected output was received
	result := output.String()
	if !strings.Contains(result, "one") || !strings.Contains(result, "two") || !strings.Contains(result, "three") {
		t.Errorf("Expected output to contain one, two, three, got: %s", result)
	}
}

// TestWorker_StreamOutputMultipleReaders verifies that multiple clients can
// stream output from the same job concurrently.
// Each reader should receive all output from the beginning.
func TestWorker_StreamOutputMultipleReaders(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	// Start a job that produces multiple lines of output
	jobID, err := w.Start(&StartRequest{
		Command: []string{"sh", "-c", "for i in 1 2 3 4 5; do echo line$i; sleep 0.05; done"},
		Owner:   "test",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Create multiple readers (simulating multiple clients)
	reader1, _ := w.StreamOutput(jobID)
	reader2, _ := w.StreamOutput(jobID)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Helper to read all chunks from a reader
	readAll := func(reader *buffer.ChunkReader) string {
		var buf bytes.Buffer
		for {
			chunk, err := reader.ReadChunkContext(ctx)
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("Read error: %v", err)
				break
			}
			buf.Write(chunk.Data)
		}
		return buf.String()
	}

	// Read from both readers
	output1 := readAll(reader1)
	output2 := readAll(reader2)

	// Both readers should have received all 5 lines
	for i := 1; i <= 5; i++ {
		expected := "line" + string(rune('0'+i))
		if !strings.Contains(output1, expected) {
			t.Errorf("Reader 1 missing: %s", expected)
		}
		if !strings.Contains(output2, expected) {
			t.Errorf("Reader 2 missing: %s", expected)
		}
	}
}

// TestWorker_List verifies job listing with owner filtering.
// This tests both the full list and owner-filtered views.
func TestWorker_List(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	// Start jobs with different owners
	w.Start(&StartRequest{Command: []string{"sleep", "60"}, Owner: "alice"})
	w.Start(&StartRequest{Command: []string{"sleep", "60"}, Owner: "alice"})
	w.Start(&StartRequest{Command: []string{"sleep", "60"}, Owner: "bob"})

	// Give jobs time to start
	time.Sleep(100 * time.Millisecond)

	// List all jobs (no owner filter)
	allJobs := w.List("", false)
	if len(allJobs) != 3 {
		t.Errorf("Expected 3 jobs, got %d", len(allJobs))
	}

	// List Alice's jobs only (owner filter)
	aliceJobs := w.List("alice", true)
	if len(aliceJobs) != 2 {
		t.Errorf("Expected 2 jobs for Alice, got %d", len(aliceJobs))
	}

	// List Bob's jobs only
	bobJobs := w.List("bob", true)
	if len(bobJobs) != 1 {
		t.Errorf("Expected 1 job for Bob, got %d", len(bobJobs))
	}

	// Clean up - stop all running jobs
	for _, job := range allJobs {
		w.Stop(job.ID)
	}
}

// TestWorker_JobOwner verifies that job owner is correctly stored.
// The owner comes from the StartRequest and is used for authorization.
func TestWorker_JobOwner(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
	})

	jobID, err := w.Start(&StartRequest{
		Command: []string{"true"},
		Owner:   "testuser",
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Wait for the job to complete to avoid any race conditions
	// with the waitForCompletion goroutine
	if err := w.Wait(jobID); err != nil {
		t.Fatalf("Wait failed: %v", err)
	}

	job, err := w.Status(jobID)
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}

	if job.Owner != "testuser" {
		t.Errorf("Expected owner 'testuser', got '%s'", job.Owner)
	}
}

// TestWorker_Shutdown verifies graceful shutdown of all running jobs.
// All jobs should be stopped and transitioned out of Running state.
func TestWorker_Shutdown(t *testing.T) {
	w := NewWorker(&Config{
		CgroupManager: cgroup.NewNullManager(),
		StopTimeout:   1 * time.Second, // Short timeout for test
	})

	// Start some long-running jobs
	for i := 0; i < 3; i++ {
		w.Start(&StartRequest{
			Command: []string{"sleep", "60"},
			Owner:   "test",
		})
	}

	// Give jobs time to start
	time.Sleep(100 * time.Millisecond)

	// Shutdown should stop all jobs
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := w.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown failed: %v", err)
	}

	// Verify all jobs are stopped (not running)
	jobs := w.List("", false)
	for _, job := range jobs {
		if job.State == StateRunning {
			t.Errorf("Job %s still running after shutdown", job.ID)
		}
	}
}

