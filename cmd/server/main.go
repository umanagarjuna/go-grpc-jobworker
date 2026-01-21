// Package main implements the job worker gRPC server.
//
// The server provides a secure API for managing remote job execution:
//   - Start: Begin execution of a command with optional resource limits
//   - Stop: Terminate a running job and all its child processes
//   - Status: Get detailed information about a job
//   - StreamOutput: Stream job output in real-time
//   - List: List all jobs visible to the caller
//
// Security:
//   - Uses mTLS for authentication (both client and server certificates)
//   - Role-based authorization from client certificate CN
//   - TLS 1.3 only with strong cipher suites
//
// Usage:
//
//	./server -addr :50051 -cert server.crt -key server.key -ca ca.crt
package main

import (
	"context"
	"flag"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/teleport-jobworker/pkg/auth"
	"github.com/teleport-jobworker/pkg/cgroup"
	"github.com/teleport-jobworker/pkg/proto"
	"github.com/teleport-jobworker/pkg/worker"
)

// TODO: Add configuration file support.
// Consider using viper or koanf for configuration management.
// Environment variables could also be supported for containerized deployments.

// Command-line flags for server configuration
var (
	addr             = flag.String("addr", ":50051", "Server listen address (host:port)")
	certFile         = flag.String("cert", "certs/server.crt", "Path to server certificate (PEM)")
	keyFile          = flag.String("key", "certs/server.key", "Path to server private key (PEM)")
	caFile           = flag.String("ca", "certs/ca.crt", "Path to CA certificate for client verification (PEM)")
	enableNamespaces = flag.Bool("namespaces", false, "Enable Linux namespace isolation (requires root, Linux only)")
)

// server implements the proto.JobWorkerServer interface.
// It bridges gRPC requests to the worker library with authentication/authorization.
type server struct {
	proto.UnimplementedJobWorkerServer
	worker     *worker.Worker     // Job execution engine
	authorizer *auth.Authorizer   // Authorization policy
}

// newServer creates a new server instance with the specified configuration.
// The worker will attempt to use cgroups if available.
// If enableNS is true and running on Linux, namespace isolation is enabled.
func newServer(enableNS bool) *server {
	return &server{
		worker: worker.NewWorker(&worker.Config{
			EnableNamespaces: enableNS,
		}),
		authorizer: auth.NewAuthorizer(),
	}
}

// Start handles the Start RPC - begins execution of a new job.
// Requires: authenticated client with PermStart permission.
// Returns: job ID on success.
func (s *server) Start(ctx context.Context, req *proto.StartRequest) (*proto.StartResponse, error) {
	// Authenticate and authorize
	identity, err := auth.IdentityFromContext(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "authentication failed: %v", err)
	}

	if err := s.authorizer.Authorize(identity, auth.PermStart); err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "authorization failed: %v", err)
	}

	// Validate request
	if len(req.Command) == 0 {
		return nil, status.Error(codes.InvalidArgument, "command is required")
	}

	// Convert limits
	var limits *cgroup.Limits
	if req.Limits != nil {
		limits = &cgroup.Limits{
			CPUPercent:  req.Limits.CpuPercent,
			MemoryBytes: req.Limits.MemoryBytes,
			IOReadBPS:   req.Limits.IoReadBps,
			IOWriteBPS:  req.Limits.IoWriteBps,
		}
	}

	// Start the job
	jobID, err := s.worker.Start(&worker.StartRequest{
		Command: req.Command,
		Owner:   identity.Username,
		Limits:  limits,
	})
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to start job: %v", err)
	}

	return &proto.StartResponse{JobId: jobID}, nil
}

// Stop handles the Stop RPC - terminates a running job.
// Requires: authenticated client with PermStop permission for the job.
// Users can only stop their own jobs; admins can stop any job.
func (s *server) Stop(ctx context.Context, req *proto.StopRequest) (*proto.StopResponse, error) {
	// Authenticate
	identity, err := auth.IdentityFromContext(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "authentication failed: %v", err)
	}

	// Get job to check ownership
	job, err := s.worker.Status(req.JobId)
	if err != nil {
		if err == worker.ErrJobNotFound {
			return nil, status.Error(codes.NotFound, "job not found")
		}
		return nil, status.Errorf(codes.Internal, "failed to get job status: %v", err)
	}

	// Authorize for this specific job
	if err := s.authorizer.AuthorizeForJob(identity, auth.PermStop, job.Owner); err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "authorization failed: %v", err)
	}

	// Stop the job
	if err := s.worker.Stop(req.JobId); err != nil {
		if err == worker.ErrJobNotRunning {
			return nil, status.Error(codes.FailedPrecondition, "job is not running")
		}
		return nil, status.Errorf(codes.Internal, "failed to stop job: %v", err)
	}

	return &proto.StopResponse{}, nil
}

// Status handles the Status RPC - returns detailed job information.
// Requires: authenticated client with PermStatus permission for the job.
// Users can only see their own jobs; admins and viewers can see all.
func (s *server) Status(ctx context.Context, req *proto.StatusRequest) (*proto.StatusResponse, error) {
	// Authenticate
	identity, err := auth.IdentityFromContext(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "authentication failed: %v", err)
	}

	// Get job
	job, err := s.worker.Status(req.JobId)
	if err != nil {
		if err == worker.ErrJobNotFound {
			return nil, status.Error(codes.NotFound, "job not found")
		}
		return nil, status.Errorf(codes.Internal, "failed to get job status: %v", err)
	}

	// Authorize for this specific job
	if err := s.authorizer.AuthorizeForJob(identity, auth.PermStatus, job.Owner); err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "authorization failed: %v", err)
	}

	return jobToStatusResponse(job), nil
}

// StreamOutput handles the StreamOutput RPC - streams job output in real-time.
// This is a server-streaming RPC that sends output chunks until the job completes.
// Requires: authenticated client with PermStreamOutput permission for the job.
// The stream starts from the beginning of the output, allowing late-joining clients
// to see all output from process start.
func (s *server) StreamOutput(req *proto.StreamOutputRequest, stream proto.JobWorker_StreamOutputServer) error {
	ctx := stream.Context()

	// Authenticate
	identity, err := auth.IdentityFromContext(ctx)
	if err != nil {
		return status.Errorf(codes.Unauthenticated, "authentication failed: %v", err)
	}

	// Get job to check ownership
	job, err := s.worker.Status(req.JobId)
	if err != nil {
		if err == worker.ErrJobNotFound {
			return status.Error(codes.NotFound, "job not found")
		}
		return status.Errorf(codes.Internal, "failed to get job status: %v", err)
	}

	// Authorize
	if err := s.authorizer.AuthorizeForJob(identity, auth.PermStreamOutput, job.Owner); err != nil {
		return status.Errorf(codes.PermissionDenied, "authorization failed: %v", err)
	}

	// Get output reader
	reader, err := s.worker.StreamOutput(req.JobId)
	if err != nil {
		return status.Errorf(codes.Internal, "failed to get output stream: %v", err)
	}

	// Stream output chunks
	for {
		chunk, err := reader.ReadChunkContext(ctx)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			if ctx.Err() != nil {
				return status.Error(codes.Canceled, "client disconnected")
			}
			return status.Errorf(codes.Internal, "failed to read output: %v", err)
		}

		if err := stream.Send(&proto.OutputChunk{
			Data:      chunk.Data,
			Timestamp: timestamppb.New(chunk.Timestamp),
		}); err != nil {
			return err
		}
	}
}

// List handles the List RPC - returns all jobs visible to the caller.
// Requires: authenticated client with PermList permission.
// Users see only their own jobs; admins and viewers see all jobs.
// Optional filters: owned_only, states.
func (s *server) List(ctx context.Context, req *proto.ListRequest) (*proto.ListResponse, error) {
	// Authenticate
	identity, err := auth.IdentityFromContext(ctx)
	if err != nil {
		return nil, status.Errorf(codes.Unauthenticated, "authentication failed: %v", err)
	}

	if err := s.authorizer.Authorize(identity, auth.PermList); err != nil {
		return nil, status.Errorf(codes.PermissionDenied, "authorization failed: %v", err)
	}

	// Determine if we should filter by owner
	ownerOnly := req.OwnedOnly || identity.Role == auth.RoleUser
	jobs := s.worker.List(identity.Username, ownerOnly)

	// Filter by state if requested
	stateFilter := make(map[proto.JobState]bool)
	for _, state := range req.States {
		stateFilter[state] = true
	}

	var summaries []*proto.JobSummary
	for _, job := range jobs {
		protoState := stateToProto(job.State)
		if len(stateFilter) > 0 && !stateFilter[protoState] {
			continue
		}

		cmd := ""
		if len(job.Command) > 0 {
			cmd = job.Command[0]
		}

		summaries = append(summaries, &proto.JobSummary{
			JobId:     job.ID,
			State:     protoState,
			Command:   cmd,
			Owner:     job.Owner,
			StartedAt: timestamppb.New(job.StartedAt),
		})
	}

	return &proto.ListResponse{Jobs: summaries}, nil
}

// =============================================================================
// Helper Functions - Convert between internal types and protobuf messages
// =============================================================================

// jobToStatusResponse converts a worker.Job to a proto.StatusResponse.
func jobToStatusResponse(job *worker.Job) *proto.StatusResponse {
	resp := &proto.StatusResponse{
		JobId:     job.ID,
		State:     stateToProto(job.State),
		Command:   job.Command,
		Pid:       int32(job.PID),
		ExitCode:  int32(job.ExitCode),
		StartedAt: timestamppb.New(job.StartedAt),
		Owner:     job.Owner,
	}

	if !job.FinishedAt.IsZero() {
		resp.FinishedAt = timestamppb.New(job.FinishedAt)
	}

	if job.Limits != nil {
		resp.Limits = &proto.ResourceLimits{
			CpuPercent:  job.Limits.CPUPercent,
			MemoryBytes: job.Limits.MemoryBytes,
			IoReadBps:   job.Limits.IOReadBPS,
			IoWriteBps:  job.Limits.IOWriteBPS,
		}
	}

	return resp
}

// stateToProto converts a worker.State to the corresponding proto.JobState.
func stateToProto(state worker.State) proto.JobState {
	switch state {
	case worker.StateRunning:
		return proto.JobState_JOB_STATE_RUNNING
	case worker.StateCompleted:
		return proto.JobState_JOB_STATE_COMPLETED
	case worker.StateFailed:
		return proto.JobState_JOB_STATE_FAILED
	case worker.StateStopped:
		return proto.JobState_JOB_STATE_STOPPED
	default:
		return proto.JobState_JOB_STATE_UNSPECIFIED
	}
}

func main() {
	flag.Parse()

	// Load TLS configuration
	tlsConfig, err := auth.LoadServerTLSConfig(&auth.TLSConfig{
		CertFile: *certFile,
		KeyFile:  *keyFile,
		CAFile:   *caFile,
	})
	if err != nil {
		log.Fatalf("Failed to load TLS config: %v", err)
	}

	// Create gRPC server with TLS
	creds := credentials.NewTLS(tlsConfig)
	grpcServer := grpc.NewServer(grpc.Creds(creds))

	// Register the service
	srv := newServer(*enableNamespaces)
	proto.RegisterJobWorkerServer(grpcServer, srv)

	if *enableNamespaces {
		log.Println("Namespace isolation enabled (PID, mount, network)")
	}

	// Listen
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}

	log.Printf("Server listening on %s", *addr)

	// Handle graceful shutdown
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh

		log.Println("Shutting down server...")

		// Graceful stop with timeout
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		// Stop accepting new requests
		grpcServer.GracefulStop()

		// Shutdown worker (stop all jobs)
		if err := srv.worker.Shutdown(ctx); err != nil {
			log.Printf("Warning: worker shutdown error: %v", err)
		}

		log.Println("Server stopped")
	}()

	// Start serving
	if err := grpcServer.Serve(listener); err != nil {
		log.Fatalf("Failed to serve: %v", err)
	}
}
