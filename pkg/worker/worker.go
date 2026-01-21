// Package worker provides a library for managing job execution on Linux systems.
//
// This package implements the core job worker functionality:
//   - Starting jobs with optional resource limits (CPU, memory, I/O)
//   - Stopping jobs with proper child process termination
//   - Monitoring job status and exit codes
//   - Streaming job output to multiple concurrent clients
//
// Jobs are isolated using:
//   - Process groups (for reliable SIGTERM/SIGKILL delivery to children)
//   - Cgroups v2 (for resource limits and comprehensive process tracking)
//   - Linux namespaces (PID, mount, network) for process isolation (Linux only)
//
// Example usage:
//
//	worker := worker.NewWorker(nil)
//	jobID, _ := worker.Start(&StartRequest{
//	    Command: []string{"echo", "hello"},
//	    Owner:   "alice",
//	})
//	worker.Wait(jobID)
//	output, _ := worker.GetOutput(jobID)
//	fmt.Println(string(output))
package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/teleport-jobworker/internal/buffer"
	"github.com/teleport-jobworker/pkg/cgroup"
)

// State represents the current lifecycle state of a job.
type State string

const (
	// StateRunning indicates the job is currently executing.
	StateRunning State = "running"

	// StateCompleted indicates the job finished successfully (exit code 0).
	StateCompleted State = "completed"

	// StateFailed indicates the job finished with a non-zero exit code.
	StateFailed State = "failed"

	// StateStopped indicates the job was terminated by a stop request.
	StateStopped State = "stopped"
)

var (
	// ErrJobNotFound is returned when operations reference a non-existent job ID.
	ErrJobNotFound = errors.New("job not found")

	// ErrJobNotRunning is returned when trying to stop a job that isn't running.
	ErrJobNotRunning = errors.New("job is not running")

	// ErrInvalidCommand is returned when the command array is empty.
	ErrInvalidCommand = errors.New("command cannot be empty")
)

// Job represents a job (running or completed) managed by the Worker.
// Public fields contain the job's metadata and can be safely read.
// Internal fields are used for process management and synchronization.
type Job struct {
	// Public metadata (safe to read after job creation)
	ID         string         // Unique job identifier (e.g., "job-a1b2c3d4")
	Command    []string       // Command and arguments that were executed
	State      State          // Current lifecycle state
	PID        int            // Process ID (0 after process exits)
	ExitCode   int            // Exit code (-1 while running)
	Owner      string         // Username who started the job
	Limits     *cgroup.Limits // Resource limits applied to this job
	StartedAt  time.Time      // When the job was started
	FinishedAt time.Time      // When the job finished (zero if still running)

	// Internal fields for process management (not exported)
	cmd      *exec.Cmd                 // The underlying process
	output   *buffer.TimestampedBuffer // Output capture buffer
	cancel   context.CancelFunc        // Cancels the command context
	done     chan struct{}             // Closed when job completes
	doneMu   sync.Mutex                // Protects done channel
	doneOnce sync.Once                 // Ensures done is closed exactly once
}

// Config holds configuration options for the Worker.
type Config struct {
	// CgroupManager for resource control.
	// If nil, NewWorker will attempt to create a real Manager,
	// falling back to NullManager if cgroups are unavailable.
	CgroupManager cgroup.CgroupManager

	// StopTimeout is the duration to wait for graceful shutdown (SIGTERM)
	// before sending SIGKILL. Default is 5 seconds.
	StopTimeout time.Duration

	// EnableNamespaces enables Linux namespace isolation for jobs.
	// When true, jobs run in isolated PID, mount, and network namespaces.
	// This provides stronger isolation but requires Linux and root privileges.
	// Default is false (disabled) for compatibility with non-Linux systems.
	EnableNamespaces bool
}

// DefaultConfig returns a Config with sensible production defaults.
func DefaultConfig() *Config {
	return &Config{
		StopTimeout: 5 * time.Second,
	}
}

// Worker manages the lifecycle of jobs.
// It handles starting, stopping, monitoring, and output streaming for jobs.
//
// Thread Safety: All Worker methods are safe for concurrent use.
type Worker struct {
	mu      sync.RWMutex             // Protects the jobs map
	jobs    map[string]*Job          // All jobs indexed by ID
	cgroups cgroup.CgroupManager     // For resource control
	config  *Config                  // Worker configuration
}

// NewWorker creates a new Worker with the given configuration.
// If config is nil, DefaultConfig() is used.
// If config.CgroupManager is nil, attempts to use real cgroups,
// falling back to NullManager on systems without cgroup support.
func NewWorker(config *Config) *Worker {
	if config == nil {
		config = DefaultConfig()
	}

	// Set up cgroup manager
	cgm := config.CgroupManager
	if cgm == nil {
		// Try to create a real cgroup manager for Linux systems
		var err error
		cgm, err = cgroup.NewManager()
		if err != nil {
			// Fall back to NullManager for non-Linux or non-root
			cgm = cgroup.NewNullManager()
		}
	}

	return &Worker{
		jobs:    make(map[string]*Job),
		cgroups: cgm,
		config:  config,
	}
}

// StartRequest contains parameters for starting a new job.
type StartRequest struct {
	// Command is the executable and arguments to run.
	// First element is the executable, remaining elements are arguments.
	// Example: []string{"ls", "-la", "/tmp"}
	Command []string

	// Owner identifies who started the job (usually from certificate CN).
	// Used for authorization checks on subsequent operations.
	Owner string

	// Limits specifies optional resource constraints for the job.
	// If nil, the job runs without resource limits.
	Limits *cgroup.Limits
}

// Start begins execution of a new job and returns its unique ID.
//
// The job execution process:
//  1. Generate unique job ID
//  2. Create cgroup with resource limits (if available)
//  3. Start the process in a new process group
//  4. Add the process to the cgroup
//  5. Begin capturing output to the buffer
//  6. Start a goroutine to monitor completion
//
// Returns the job ID on success, or an error if the process fails to start.
// Cgroup creation failures are non-fatal (job runs without limits).
func (w *Worker) Start(req *StartRequest) (string, error) {
	if len(req.Command) == 0 {
		return "", ErrInvalidCommand
	}

	// Generate unique job ID using first 8 chars of UUID
	jobID := fmt.Sprintf("job-%s", uuid.New().String()[:8])

	// Create cgroup for resource isolation (non-fatal if it fails)
	if err := w.cgroups.CreateCgroup(jobID, req.Limits); err != nil {
		// Continue without cgroup - allows testing on non-Linux systems
		// In production, you might want to log this
	}

	// Create the job struct with initial state
	ctx, cancel := context.WithCancel(context.Background())
	job := &Job{
		ID:        jobID,
		Command:   req.Command,
		State:     StateRunning,
		Owner:     req.Owner,
		Limits:    req.Limits,
		StartedAt: time.Now(),
		ExitCode:  -1, // -1 indicates "not yet exited"
		output:    buffer.NewTimestampedBuffer(),
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	// Create the command with context for cancellation support
	cmd := exec.CommandContext(ctx, req.Command[0], req.Command[1:]...)

	// Configure process isolation using platform-specific implementation
	// On Linux: process groups + optional namespaces (PID, mount, network)
	// On other platforms: process groups only (namespaces not supported)
	cmd.SysProcAttr = configureSysProcAttr(w.config.EnableNamespaces)

	// Capture both stdout and stderr to the same buffer
	// This preserves the interleaved ordering as it would appear on a terminal
	cmd.Stdout = job.output
	cmd.Stderr = job.output

	// Start the process
	if err := cmd.Start(); err != nil {
		// Clean up on failure
		job.output.Close()
		w.cgroups.RemoveCgroup(jobID)
		return "", fmt.Errorf("starting process: %w", err)
	}

	job.cmd = cmd
	job.PID = cmd.Process.Pid

	// Add process to cgroup for resource limits (non-fatal if it fails)
	if err := w.cgroups.AddProcess(jobID, job.PID); err != nil {
		// Process will run without cgroup limits
	}

	// Store the job in our registry
	w.mu.Lock()
	w.jobs[jobID] = job
	w.mu.Unlock()

	// Start a goroutine to wait for process completion and update state
	go w.waitForCompletion(job)

	return jobID, nil
}

// waitForCompletion runs in a goroutine and handles job completion.
// It waits for the process to exit, updates the job state, and cleans up resources.
// All job state updates happen under the worker's mutex to prevent data races.
func (w *Worker) waitForCompletion(job *Job) {
	// Ensure the done channel is closed exactly once when we return
	defer func() {
		job.doneOnce.Do(func() {
			close(job.done)
		})
	}()

	// Wait for the process to exit
	err := job.cmd.Wait()

	// Capture the finish time immediately after wait returns
	finishedAt := time.Now()

	// Close output buffer to signal EOF to all readers
	job.output.Close()

	// Clean up the cgroup (must be done after process exits)
	w.cgroups.RemoveCgroup(job.ID)

	// Update job state based on how the process exited
	// IMPORTANT: All job field updates must happen under the lock to prevent
	// data races with Status(), List(), and other readers.
	w.mu.Lock()
	defer w.mu.Unlock()

	// Set finish time under lock to prevent race with Status()
	job.FinishedAt = finishedAt

	if err != nil {
		// Process exited with error - determine the type
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			job.ExitCode = exitErr.ExitCode()

			// Check if process was killed by a signal (e.g., our stop request)
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok {
				if status.Signaled() {
					job.State = StateStopped
					return
				}
			}
		}
		// Non-zero exit code without signal = failed
		job.State = StateFailed
	} else {
		// Clean exit with code 0
		job.ExitCode = 0
		job.State = StateCompleted
	}
}

// Stop terminates a running job and all its child processes.
//
// The termination process:
//  1. Send SIGTERM to the process group (allows graceful shutdown)
//  2. Wait up to StopTimeout for the process to exit
//  3. If still running, use cgroup.kill or SIGKILL to force termination
//  4. Wait for the process to fully exit
//
// Returns ErrJobNotFound if the job doesn't exist, or ErrJobNotRunning
// if the job has already completed.
func (w *Worker) Stop(jobID string) error {
	w.mu.RLock()
	job, exists := w.jobs[jobID]
	w.mu.RUnlock()

	if !exists {
		return ErrJobNotFound
	}

	if job.State != StateRunning {
		return ErrJobNotRunning
	}

	// Cancel the context (this will interrupt blocking I/O in the process)
	job.cancel()

	// Send SIGTERM to the process group for graceful shutdown
	// Using negative PID sends the signal to all processes in the group
	if job.cmd.Process != nil {
		syscall.Kill(-job.PID, syscall.SIGTERM)
	}

	// Wait for graceful shutdown or timeout
	select {
	case <-job.done:
		return nil // Process exited gracefully
	case <-time.After(w.config.StopTimeout):
		// Process didn't exit in time, escalate to SIGKILL
	}

	// Force kill using cgroup.kill (most reliable, kills all descendants)
	if err := w.cgroups.KillAll(jobID); err != nil {
		// Fall back to SIGKILL on process group
		if job.cmd.Process != nil {
			syscall.Kill(-job.PID, syscall.SIGKILL)
		}
	}

	// Wait for the process to actually exit after SIGKILL
	select {
	case <-job.done:
		// Process has exited
	case <-time.After(2 * time.Second):
		// Last resort - direct kill on the process
		if job.cmd.Process != nil {
			job.cmd.Process.Kill()
		}
	}

	return nil
}

// Status returns the current state of a job.
// Returns a copy of the Job struct to avoid race conditions.
// Returns ErrJobNotFound if the job doesn't exist.
func (w *Worker) Status(jobID string) (*Job, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	job, exists := w.jobs[jobID]
	if !exists {
		return nil, ErrJobNotFound
	}

	// Return a copy of the public fields to avoid race conditions
	return &Job{
		ID:         job.ID,
		Command:    job.Command,
		State:      job.State,
		PID:        job.PID,
		ExitCode:   job.ExitCode,
		Owner:      job.Owner,
		Limits:     job.Limits,
		StartedAt:  job.StartedAt,
		FinishedAt: job.FinishedAt,
	}, nil
}

// StreamOutput returns a reader for streaming the job's output.
//
// The reader:
//   - Starts from the beginning of the output (position 0)
//   - Blocks efficiently when caught up to the writer
//   - Receives EOF when the job completes and all output is read
//
// Multiple clients can stream output concurrently; each gets their own reader.
// Returns ErrJobNotFound if the job doesn't exist.
func (w *Worker) StreamOutput(jobID string) (*buffer.ChunkReader, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()

	job, exists := w.jobs[jobID]
	if !exists {
		return nil, ErrJobNotFound
	}

	return job.output.ChunkReader(), nil
}

// List returns all jobs, optionally filtered by owner.
//
// If ownerOnly is true, only returns jobs where Owner matches the given owner.
// If ownerOnly is false, returns all jobs regardless of owner.
//
// Returns copies of Job structs to avoid race conditions.
func (w *Worker) List(owner string, ownerOnly bool) []*Job {
	w.mu.RLock()
	defer w.mu.RUnlock()

	var jobs []*Job
	for _, job := range w.jobs {
		// Filter by owner if requested
		if ownerOnly && job.Owner != owner {
			continue
		}
		// Return copies to avoid race conditions
		jobs = append(jobs, &Job{
			ID:         job.ID,
			Command:    job.Command,
			State:      job.State,
			PID:        job.PID,
			ExitCode:   job.ExitCode,
			Owner:      job.Owner,
			Limits:     job.Limits,
			StartedAt:  job.StartedAt,
			FinishedAt: job.FinishedAt,
		})
	}

	return jobs
}

// Wait blocks until the specified job completes (any terminal state).
// This is useful for synchronous job execution patterns.
// Returns ErrJobNotFound if the job doesn't exist.
func (w *Worker) Wait(jobID string) error {
	w.mu.RLock()
	job, exists := w.jobs[jobID]
	w.mu.RUnlock()

	if !exists {
		return ErrJobNotFound
	}

	// Block until the done channel is closed (job completed)
	<-job.done
	return nil
}

// GetOutput returns all output from a job as a single byte slice.
// This is a convenience method for jobs where you want all output at once
// rather than streaming. Typically used for completed jobs.
//
// For long-running jobs, prefer StreamOutput to avoid memory issues.
// Returns ErrJobNotFound if the job doesn't exist.
func (w *Worker) GetOutput(jobID string) ([]byte, error) {
	reader, err := w.StreamOutput(jobID)
	if err != nil {
		return nil, err
	}

	// Read all chunks and concatenate them
	var output []byte
	for {
		chunk, err := reader.ReadChunkContext(context.Background())
		if err == io.EOF {
			break
		}
		if err != nil {
			return output, err
		}
		output = append(output, chunk.Data...)
	}

	return output, nil
}

// Shutdown gracefully stops all running jobs and waits for them to exit.
// This should be called before the process exits to ensure clean termination.
//
// The context can be used to set a deadline for the shutdown.
// If the context is cancelled before all jobs complete, returns ctx.Err().
func (w *Worker) Shutdown(ctx context.Context) error {
	// Get a snapshot of running jobs
	w.mu.RLock()
	runningJobs := make([]*Job, 0)
	for _, job := range w.jobs {
		if job.State == StateRunning {
			runningJobs = append(runningJobs, job)
		}
	}
	w.mu.RUnlock()

	// Send stop signal to all running jobs
	for _, job := range runningJobs {
		w.Stop(job.ID)
	}

	// Wait for all jobs to complete (or context timeout)
	for _, job := range runningJobs {
		select {
		case <-job.done:
			// Job completed
		case <-ctx.Done():
			// Context timeout - some jobs may still be running
			return ctx.Err()
		}
	}

	return nil
}
