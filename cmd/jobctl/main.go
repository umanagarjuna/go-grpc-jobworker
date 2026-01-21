// Package main implements the job worker CLI client (jobctl).
//
// jobctl provides a command-line interface for interacting with the job worker
// service. It supports all operations: start, stop, status, logs, and list.
//
// Security:
//   - Uses mTLS for authentication (client certificate required)
//   - Identity and permissions derived from certificate CN
//
// Usage:
//
//	jobctl --cert client.crt --key client.key --ca ca.crt start echo hello
//	jobctl --cert client.crt --key client.key --ca ca.crt list
//	jobctl --cert client.crt --key client.key --ca ca.crt logs -f <job-id>
//	jobctl --cert client.crt --key client.key --ca ca.crt stop <job-id>
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/teleport-jobworker/pkg/auth"
	"github.com/teleport-jobworker/pkg/proto"
)

// TODO: Add configuration file support for default values.
// Consider using ~/.jobctl/config.yaml or environment variables like:
//   - JOBCTL_SERVER: Server address
//   - JOBCTL_CERT: Client certificate path
//   - JOBCTL_KEY: Client key path
//   - JOBCTL_CA: CA certificate path

// Global flags shared by all commands
var (
	serverAddr string // Server address (host:port)
	certFile   string // Path to client certificate
	keyFile    string // Path to client private key
	caFile     string // Path to CA certificate
)

// main is the entry point for the jobctl CLI.
// It sets up cobra commands and executes the requested operation.
func main() {
	rootCmd := &cobra.Command{
		Use:   "jobctl",
		Short: "Job Worker CLI - manage remote jobs",
		Long: `jobctl is a command line interface for the Job Worker service.
It allows you to start, stop, and monitor jobs running on remote workers.

All commands require mTLS authentication. You must provide:
  --cert: Your client certificate (determines your identity/role)
  --key:  Your client private key
  --ca:   The CA certificate for verifying the server`,
	}

	// Global flags available to all subcommands
	rootCmd.PersistentFlags().StringVar(&serverAddr, "server", "localhost:50051", "Server address (host:port)")
	rootCmd.PersistentFlags().StringVar(&certFile, "cert", "certs/client.crt", "Client certificate file (PEM)")
	rootCmd.PersistentFlags().StringVar(&keyFile, "key", "certs/client.key", "Client private key file (PEM)")
	rootCmd.PersistentFlags().StringVar(&caFile, "ca", "certs/ca.crt", "CA certificate file (PEM)")

	// Register all subcommands
	rootCmd.AddCommand(startCmd())
	rootCmd.AddCommand(stopCmd())
	rootCmd.AddCommand(statusCmd())
	rootCmd.AddCommand(logsCmd())
	rootCmd.AddCommand(listCmd())

	// Execute the command
	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}

// createClient creates a gRPC client with mTLS credentials.
// The client certificate determines the user's identity and permissions.
// Returns the client, connection (for cleanup), and any error.
func createClient() (proto.JobWorkerClient, *grpc.ClientConn, error) {
	tlsConfig, err := auth.LoadClientTLSConfig(&auth.TLSConfig{
		CertFile:   certFile,
		KeyFile:    keyFile,
		CAFile:     caFile,
		ServerName: "jobworker", // Must match server certificate CN
	})
	if err != nil {
		return nil, nil, fmt.Errorf("loading TLS config: %w", err)
	}

	creds := credentials.NewTLS(tlsConfig)
	conn, err := grpc.Dial(serverAddr, grpc.WithTransportCredentials(creds))
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to server: %w", err)
	}

	return proto.NewJobWorkerClient(conn), conn, nil
}

// startCmd creates the "start" subcommand for starting new jobs.
// Usage: jobctl start [flags] <command> [args...]
func startCmd() *cobra.Command {
	var (
		cpuLimit    uint32
		memoryLimit string
		ioReadBPS   string
		ioWriteBPS  string
	)

	cmd := &cobra.Command{
		Use:   "start [command] [args...]",
		Short: "Start a new job",
		Long: `Start a new job with optional resource limits.
		
Examples:
  jobctl start echo hello world
  jobctl start --cpu-limit 50 /usr/bin/heavy-task
  jobctl start --memory-limit 512M ./my-program`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, conn, err := createClient()
			if err != nil {
				return err
			}
			defer conn.Close()

			req := &proto.StartRequest{
				Command: args,
			}

			// Parse resource limits
			if cpuLimit > 0 || memoryLimit != "" || ioReadBPS != "" || ioWriteBPS != "" {
				req.Limits = &proto.ResourceLimits{
					CpuPercent: cpuLimit,
				}

				if memoryLimit != "" {
					bytes, err := parseSize(memoryLimit)
					if err != nil {
						return fmt.Errorf("invalid memory limit: %w", err)
					}
					req.Limits.MemoryBytes = bytes
				}

				if ioReadBPS != "" {
					bytes, err := parseSize(ioReadBPS)
					if err != nil {
						return fmt.Errorf("invalid I/O read limit: %w", err)
					}
					req.Limits.IoReadBps = bytes
				}

				if ioWriteBPS != "" {
					bytes, err := parseSize(ioWriteBPS)
					if err != nil {
						return fmt.Errorf("invalid I/O write limit: %w", err)
					}
					req.Limits.IoWriteBps = bytes
				}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			resp, err := client.Start(ctx, req)
			if err != nil {
				return fmt.Errorf("starting job: %w", err)
			}

			fmt.Printf("Job started: %s\n", resp.JobId)
			return nil
		},
	}

	cmd.Flags().Uint32Var(&cpuLimit, "cpu-limit", 0, "CPU limit as percentage (1-100)")
	cmd.Flags().StringVar(&memoryLimit, "memory-limit", "", "Memory limit (e.g., 512M, 1G)")
	cmd.Flags().StringVar(&ioReadBPS, "io-read-limit", "", "Disk I/O read limit per second (e.g., 10M)")
	cmd.Flags().StringVar(&ioWriteBPS, "io-write-limit", "", "Disk I/O write limit per second (e.g., 10M)")

	return cmd
}

// stopCmd creates the "stop" subcommand for stopping running jobs.
// Usage: jobctl stop <job-id>
func stopCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "stop [job-id]",
		Short: "Stop a running job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, conn, err := createClient()
			if err != nil {
				return err
			}
			defer conn.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			_, err = client.Stop(ctx, &proto.StopRequest{JobId: args[0]})
			if err != nil {
				return fmt.Errorf("stopping job: %w", err)
			}

			fmt.Printf("Job stopped: %s\n", args[0])
			return nil
		},
	}
}

// statusCmd creates the "status" subcommand for getting job details.
// Usage: jobctl status <job-id>
func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status [job-id]",
		Short: "Get job status",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, conn, err := createClient()
			if err != nil {
				return err
			}
			defer conn.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			resp, err := client.Status(ctx, &proto.StatusRequest{JobId: args[0]})
			if err != nil {
				return fmt.Errorf("getting status: %w", err)
			}

			fmt.Printf("Job ID:     %s\n", resp.JobId)
			fmt.Printf("Status:     %s\n", stateString(resp.State))
			fmt.Printf("Command:    %s\n", strings.Join(resp.Command, " "))
			fmt.Printf("Owner:      %s\n", resp.Owner)
			fmt.Printf("PID:        %d\n", resp.Pid)
			fmt.Printf("Exit Code:  %d\n", resp.ExitCode)
			fmt.Printf("Started:    %s\n", resp.StartedAt.AsTime().Format(time.RFC3339))
			if resp.FinishedAt != nil {
				fmt.Printf("Finished:   %s\n", resp.FinishedAt.AsTime().Format(time.RFC3339))
			}
			if resp.Limits != nil {
				fmt.Println("Limits:")
				if resp.Limits.CpuPercent > 0 {
					fmt.Printf("  CPU:      %d%%\n", resp.Limits.CpuPercent)
				}
				if resp.Limits.MemoryBytes > 0 {
					fmt.Printf("  Memory:   %s\n", formatSize(resp.Limits.MemoryBytes))
				}
				if resp.Limits.IoReadBps > 0 {
					fmt.Printf("  I/O Read: %s/s\n", formatSize(resp.Limits.IoReadBps))
				}
				if resp.Limits.IoWriteBps > 0 {
					fmt.Printf("  I/O Write: %s/s\n", formatSize(resp.Limits.IoWriteBps))
				}
			}

			return nil
		},
	}
}

// logsCmd creates the "logs" subcommand for streaming job output.
// Usage: jobctl logs [-f] <job-id>
// The -f flag follows output until the job completes (like tail -f).
func logsCmd() *cobra.Command {
	var follow bool

	cmd := &cobra.Command{
		Use:   "logs [job-id]",
		Short: "Stream job output",
		Long: `Stream the output of a job from the beginning.
Use --follow to continue streaming until the job completes.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, conn, err := createClient()
			if err != nil {
				return err
			}
			defer conn.Close()

			ctx := context.Background()
			if !follow {
				// If not following, use a timeout
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
			}

			stream, err := client.StreamOutput(ctx, &proto.StreamOutputRequest{JobId: args[0]})
			if err != nil {
				return fmt.Errorf("streaming output: %w", err)
			}

			for {
				chunk, err := stream.Recv()
				if err == io.EOF {
					return nil
				}
				if err != nil {
					// Check if context was cancelled (e.g., Ctrl+C)
					if ctx.Err() != nil {
						return nil
					}
					return fmt.Errorf("receiving output: %w", err)
				}

				// Write raw output to stdout
				os.Stdout.Write(chunk.Data)
			}
		},
	}

	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "Follow output stream until job completes")

	return cmd
}

// listCmd creates the "list" subcommand for listing jobs.
// Usage: jobctl list [--owned] [--state <state>]
func listCmd() *cobra.Command {
	var (
		ownedOnly bool
		state     string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List jobs",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, conn, err := createClient()
			if err != nil {
				return err
			}
			defer conn.Close()

			req := &proto.ListRequest{
				OwnedOnly: ownedOnly,
			}

			// Parse state filter
			if state != "" {
				protoState, err := parseState(state)
				if err != nil {
					return err
				}
				req.States = []proto.JobState{protoState}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			resp, err := client.List(ctx, req)
			if err != nil {
				return fmt.Errorf("listing jobs: %w", err)
			}

			if len(resp.Jobs) == 0 {
				fmt.Println("No jobs found")
				return nil
			}

			// Print header
			fmt.Printf("%-16s %-12s %-10s %s\n", "ID", "STATUS", "OWNER", "COMMAND")

			// Print jobs
			for _, job := range resp.Jobs {
				fmt.Printf("%-16s %-12s %-10s %s\n",
					job.JobId,
					stateString(job.State),
					job.Owner,
					job.Command,
				)
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&ownedOnly, "owned", false, "Show only jobs owned by current user")
	cmd.Flags().StringVar(&state, "state", "", "Filter by state (running, completed, failed, stopped)")

	return cmd
}

// =============================================================================
// Helper Functions
// =============================================================================

// parseSize parses a human-readable size string (e.g., "512M", "1G") into bytes.
// Supported suffixes: K (kilobytes), M (megabytes), G (gigabytes).
// No suffix means bytes.
func parseSize(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}

	multiplier := uint64(1)
	switch {
	case strings.HasSuffix(s, "G") || strings.HasSuffix(s, "g"):
		multiplier = 1024 * 1024 * 1024
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "M") || strings.HasSuffix(s, "m"):
		multiplier = 1024 * 1024
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "K") || strings.HasSuffix(s, "k"):
		multiplier = 1024
		s = s[:len(s)-1]
	}

	var value uint64
	if _, err := fmt.Sscanf(s, "%d", &value); err != nil {
		return 0, fmt.Errorf("invalid size format: %s", s)
	}

	return value * multiplier, nil
}

// formatSize converts bytes to a human-readable string (e.g., "512.0M").
func formatSize(bytes uint64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.1fG", float64(bytes)/GB)
	case bytes >= MB:
		return fmt.Sprintf("%.1fM", float64(bytes)/MB)
	case bytes >= KB:
		return fmt.Sprintf("%.1fK", float64(bytes)/KB)
	default:
		return fmt.Sprintf("%dB", bytes)
	}
}

// stateString converts a proto.JobState to a human-readable string.
func stateString(state proto.JobState) string {
	switch state {
	case proto.JobState_JOB_STATE_RUNNING:
		return "running"
	case proto.JobState_JOB_STATE_COMPLETED:
		return "completed"
	case proto.JobState_JOB_STATE_FAILED:
		return "failed"
	case proto.JobState_JOB_STATE_STOPPED:
		return "stopped"
	default:
		return "unknown"
	}
}

// parseState converts a string state name to proto.JobState.
// Accepts: running, completed, failed, stopped (case-insensitive).
func parseState(s string) (proto.JobState, error) {
	switch strings.ToLower(s) {
	case "running":
		return proto.JobState_JOB_STATE_RUNNING, nil
	case "completed":
		return proto.JobState_JOB_STATE_COMPLETED, nil
	case "failed":
		return proto.JobState_JOB_STATE_FAILED, nil
	case "stopped":
		return proto.JobState_JOB_STATE_STOPPED, nil
	default:
		return proto.JobState_JOB_STATE_UNSPECIFIED, fmt.Errorf("unknown state: %s", s)
	}
}
