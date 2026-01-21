// Package main provides integration tests for the gRPC server.
//
// These tests verify the complete flow including:
//   - mTLS authentication with real certificates
//   - Role-based authorization (admin, user, viewer)
//   - Job lifecycle (start, status, stop, list)
//   - Output streaming
//   - Error handling for authentication/authorization failures
//
// Run with: go test -v ./cmd/server/... -tags=integration
//
// Note: These tests require the test certificates in the certs/ directory.
// Generate them with: make certs

//go:build integration

package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/teleport-jobworker/pkg/auth"
	"github.com/teleport-jobworker/pkg/proto"
)

// testServer holds a running server instance for integration tests.
type testServer struct {
	grpcServer *grpc.Server
	listener   net.Listener
	addr       string
}

// startTestServer starts a gRPC server with mTLS for integration testing.
// Returns the server and its address, or an error.
func startTestServer(t *testing.T) *testServer {
	t.Helper()

	// Load server TLS configuration
	tlsConfig, err := auth.LoadServerTLSConfig(&auth.TLSConfig{
		CertFile: "../../certs/server.crt",
		KeyFile:  "../../certs/server.key",
		CAFile:   "../../certs/ca.crt",
	})
	if err != nil {
		t.Fatalf("Failed to load server TLS config: %v", err)
	}

	// Create gRPC server with TLS
	creds := credentials.NewTLS(tlsConfig)
	grpcServer := grpc.NewServer(grpc.Creds(creds))

	// Register the service
	srv := newServer(false) // No namespace isolation for tests
	proto.RegisterJobWorkerServer(grpcServer, srv)

	// Listen on a random available port
	listener, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatalf("Failed to listen: %v", err)
	}

	// Start serving in background
	go func() {
		if err := grpcServer.Serve(listener); err != nil {
			// Server stopped, this is expected during cleanup
		}
	}()

	return &testServer{
		grpcServer: grpcServer,
		listener:   listener,
		addr:       listener.Addr().String(),
	}
}

// stop gracefully stops the test server.
func (ts *testServer) stop() {
	ts.grpcServer.GracefulStop()
}

// createTestClient creates a gRPC client with the specified certificate.
// certName is the base name of the certificate (e.g., "admin", "user-alice", "viewer").
func createTestClient(t *testing.T, addr, certName string) (proto.JobWorkerClient, *grpc.ClientConn) {
	t.Helper()

	tlsConfig, err := auth.LoadClientTLSConfig(&auth.TLSConfig{
		CertFile:   "../../certs/" + certName + ".crt",
		KeyFile:    "../../certs/" + certName + ".key",
		CAFile:     "../../certs/ca.crt",
		ServerName: "jobworker",
	})
	if err != nil {
		t.Fatalf("Failed to load client TLS config for %s: %v", certName, err)
	}

	creds := credentials.NewTLS(tlsConfig)
	conn, err := grpc.Dial(addr, grpc.WithTransportCredentials(creds))
	if err != nil {
		t.Fatalf("Failed to connect as %s: %v", certName, err)
	}

	return proto.NewJobWorkerClient(conn), conn
}

// TestIntegration_AdminFullAccess verifies that admin users have full access.
func TestIntegration_AdminFullAccess(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	client, conn := createTestClient(t, ts.addr, "admin")
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Admin can start a job
	startResp, err := client.Start(ctx, &proto.StartRequest{
		Command: []string{"echo", "admin test"},
	})
	if err != nil {
		t.Fatalf("Admin Start failed: %v", err)
	}
	if startResp.JobId == "" {
		t.Fatal("Expected non-empty job ID")
	}

	// Wait a moment for job to complete
	time.Sleep(100 * time.Millisecond)

	// Admin can get status
	statusResp, err := client.Status(ctx, &proto.StatusRequest{JobId: startResp.JobId})
	if err != nil {
		t.Fatalf("Admin Status failed: %v", err)
	}
	if statusResp.JobId != startResp.JobId {
		t.Errorf("Job ID mismatch: got %s, want %s", statusResp.JobId, startResp.JobId)
	}

	// Admin can list all jobs
	listResp, err := client.List(ctx, &proto.ListRequest{})
	if err != nil {
		t.Fatalf("Admin List failed: %v", err)
	}
	if len(listResp.Jobs) == 0 {
		t.Error("Expected at least one job in list")
	}
}

// TestIntegration_UserOwnJobsOnly verifies that users can only access their own jobs.
func TestIntegration_UserOwnJobsOnly(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	// Create two user clients
	alice, aliceConn := createTestClient(t, ts.addr, "user-alice")
	defer aliceConn.Close()

	bob, bobConn := createTestClient(t, ts.addr, "user-bob")
	defer bobConn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Alice starts a job
	aliceJob, err := alice.Start(ctx, &proto.StartRequest{
		Command: []string{"echo", "alice's job"},
	})
	if err != nil {
		t.Fatalf("Alice Start failed: %v", err)
	}

	// Bob starts a job
	bobJob, err := bob.Start(ctx, &proto.StartRequest{
		Command: []string{"echo", "bob's job"},
	})
	if err != nil {
		t.Fatalf("Bob Start failed: %v", err)
	}

	// Wait for jobs to complete
	time.Sleep(100 * time.Millisecond)

	// Alice can see her own job
	_, err = alice.Status(ctx, &proto.StatusRequest{JobId: aliceJob.JobId})
	if err != nil {
		t.Errorf("Alice should be able to see her own job: %v", err)
	}

	// Alice CANNOT see Bob's job
	_, err = alice.Status(ctx, &proto.StatusRequest{JobId: bobJob.JobId})
	if err == nil {
		t.Error("Alice should NOT be able to see Bob's job")
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("Expected PermissionDenied, got: %v", err)
	}

	// Bob can see his own job
	_, err = bob.Status(ctx, &proto.StatusRequest{JobId: bobJob.JobId})
	if err != nil {
		t.Errorf("Bob should be able to see his own job: %v", err)
	}

	// Bob CANNOT see Alice's job
	_, err = bob.Status(ctx, &proto.StatusRequest{JobId: aliceJob.JobId})
	if err == nil {
		t.Error("Bob should NOT be able to see Alice's job")
	}
}

// TestIntegration_ViewerReadOnly verifies that viewers have read-only access.
func TestIntegration_ViewerReadOnly(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	// Admin creates a job first
	admin, adminConn := createTestClient(t, ts.addr, "admin")
	defer adminConn.Close()

	viewer, viewerConn := createTestClient(t, ts.addr, "viewer")
	defer viewerConn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Admin creates a job
	job, err := admin.Start(ctx, &proto.StartRequest{
		Command: []string{"echo", "hello"},
	})
	if err != nil {
		t.Fatalf("Admin Start failed: %v", err)
	}

	// Wait for job to complete
	time.Sleep(100 * time.Millisecond)

	// Viewer can see job status (read-only access to all jobs)
	_, err = viewer.Status(ctx, &proto.StatusRequest{JobId: job.JobId})
	if err != nil {
		t.Errorf("Viewer should be able to see job status: %v", err)
	}

	// Viewer can list jobs
	_, err = viewer.List(ctx, &proto.ListRequest{})
	if err != nil {
		t.Errorf("Viewer should be able to list jobs: %v", err)
	}

	// Viewer CANNOT start a job
	_, err = viewer.Start(ctx, &proto.StartRequest{
		Command: []string{"echo", "viewer job"},
	})
	if err == nil {
		t.Error("Viewer should NOT be able to start jobs")
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("Expected PermissionDenied, got: %v", err)
	}

	// Viewer CANNOT stop a job
	_, err = viewer.Stop(ctx, &proto.StopRequest{JobId: job.JobId})
	if err == nil {
		t.Error("Viewer should NOT be able to stop jobs")
	}
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("Expected PermissionDenied, got: %v", err)
	}
}

// TestIntegration_StreamOutput verifies output streaming works correctly.
func TestIntegration_StreamOutput(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	client, conn := createTestClient(t, ts.addr, "admin")
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Start a job that produces known output
	job, err := client.Start(ctx, &proto.StartRequest{
		Command: []string{"sh", "-c", "echo line1; echo line2; echo line3"},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Stream the output
	stream, err := client.StreamOutput(ctx, &proto.StreamOutputRequest{JobId: job.JobId})
	if err != nil {
		t.Fatalf("StreamOutput failed: %v", err)
	}

	// Collect all output
	var output []byte
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Stream Recv failed: %v", err)
		}
		output = append(output, chunk.Data...)
	}

	// Verify output contains expected lines
	outputStr := string(output)
	if !contains(outputStr, "line1") || !contains(outputStr, "line2") || !contains(outputStr, "line3") {
		t.Errorf("Output missing expected lines: %s", outputStr)
	}
}

// TestIntegration_StopRunningJob verifies that running jobs can be stopped.
func TestIntegration_StopRunningJob(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	client, conn := createTestClient(t, ts.addr, "admin")
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Start a long-running job
	job, err := client.Start(ctx, &proto.StartRequest{
		Command: []string{"sleep", "60"},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	// Wait a moment for job to start
	time.Sleep(100 * time.Millisecond)

	// Verify it's running
	statusResp, err := client.Status(ctx, &proto.StatusRequest{JobId: job.JobId})
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if statusResp.State != proto.JobState_JOB_STATE_RUNNING {
		t.Errorf("Expected job to be running, got: %v", statusResp.State)
	}

	// Stop the job
	_, err = client.Stop(ctx, &proto.StopRequest{JobId: job.JobId})
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	// Wait a moment for job to stop
	time.Sleep(200 * time.Millisecond)

	// Verify it's stopped
	statusResp, err = client.Status(ctx, &proto.StatusRequest{JobId: job.JobId})
	if err != nil {
		t.Fatalf("Status after stop failed: %v", err)
	}
	if statusResp.State != proto.JobState_JOB_STATE_STOPPED {
		t.Errorf("Expected job to be stopped, got: %v", statusResp.State)
	}
}

// TestIntegration_InvalidCertificate verifies that invalid certificates are rejected.
func TestIntegration_InvalidCertificate(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	// Try to connect with a certificate signed by a different CA
	// This should fail at the TLS handshake level
	tlsConfig, err := auth.LoadClientTLSConfig(&auth.TLSConfig{
		CertFile:   "../../certs/bad-client.crt",
		KeyFile:    "../../certs/bad-client.key",
		CAFile:     "../../certs/ca.crt",
		ServerName: "jobworker",
	})

	// If the bad certificates don't exist, skip this test
	if err != nil {
		t.Skipf("Skipping invalid certificate test (certificates not available): %v", err)
	}

	creds := credentials.NewTLS(tlsConfig)
	conn, err := grpc.Dial(ts.addr, grpc.WithTransportCredentials(creds))
	if err != nil {
		// Connection might fail immediately, which is expected
		t.Logf("Connection failed as expected: %v", err)
		return
	}
	defer conn.Close()

	client := proto.NewJobWorkerClient(conn)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// The RPC call should fail
	_, err = client.List(ctx, &proto.ListRequest{})
	if err == nil {
		t.Error("Expected error with invalid certificate")
	}
}

// TestIntegration_JobNotFound verifies proper error handling for non-existent jobs.
func TestIntegration_JobNotFound(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	client, conn := createTestClient(t, ts.addr, "admin")
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Try to get status of non-existent job
	_, err := client.Status(ctx, &proto.StatusRequest{JobId: "job-nonexistent"})
	if err == nil {
		t.Error("Expected error for non-existent job")
	}
	if status.Code(err) != codes.NotFound {
		t.Errorf("Expected NotFound, got: %v", err)
	}

	// Try to stop non-existent job
	_, err = client.Stop(ctx, &proto.StopRequest{JobId: "job-nonexistent"})
	if err == nil {
		t.Error("Expected error for non-existent job")
	}
	if status.Code(err) != codes.NotFound {
		t.Errorf("Expected NotFound, got: %v", err)
	}
}

// TestIntegration_EmptyCommand verifies proper error handling for invalid requests.
func TestIntegration_EmptyCommand(t *testing.T) {
	ts := startTestServer(t)
	defer ts.stop()

	client, conn := createTestClient(t, ts.addr, "admin")
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Try to start with empty command
	_, err := client.Start(ctx, &proto.StartRequest{
		Command: []string{},
	})
	if err == nil {
		t.Error("Expected error for empty command")
	}
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("Expected InvalidArgument, got: %v", err)
	}
}

// contains checks if s contains substr.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
