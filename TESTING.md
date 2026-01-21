# Testing Guide - Job Worker Service

This guide provides step-by-step instructions to build, run, and manually test the job worker service.

## Table of Contents

1. [Prerequisites](#1-prerequisites)
2. [Building the Project](#2-building-the-project)
3. [Generating Certificates](#3-generating-certificates)
4. [Running the Server](#4-running-the-server)
5. [Manual Testing with CLI](#5-manual-testing-with-cli)
6. [Testing All Requirements](#6-testing-all-requirements)
7. [Running Automated Tests](#7-running-automated-tests)
8. [Troubleshooting](#8-troubleshooting)

---

## 1. Prerequisites

### Required Software

```bash
# Check Go version (1.22+ required)
go version

# Check OpenSSL (for certificate generation)
openssl version

# Check protoc (for regenerating proto files, optional)
protoc --version
```

### Install Go (if not installed)

```bash
# macOS
brew install go

# Linux (Ubuntu/Debian)
sudo apt update
sudo apt install golang-go

# Or download from https://go.dev/dl/
```

### Install protobuf tools (optional, for regenerating proto)

```bash
# Install protoc compiler
# macOS
brew install protobuf

# Linux
sudo apt install protobuf-compiler

# Install Go plugins
go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
```

---

## 2. Building the Project

### Step 2.1: Clone/Navigate to Project

```bash
cd /path/to/system
```

### Step 2.2: Download Dependencies

```bash
go mod download
go mod tidy
```

### Step 2.3: Build Binaries

```bash
# Create bin directory
mkdir -p bin

# Build server
go build -o bin/server ./cmd/server

# Build CLI client
go build -o bin/jobctl ./cmd/jobctl

# Verify binaries exist
ls -la bin/
```

**Expected output:**
```
-rwxr-xr-x  1 user  staff  12345678 Jan 20 10:00 jobctl
-rwxr-xr-x  1 user  staff  12345678 Jan 20 10:00 server
```

### Alternative: Use Makefile

```bash
make build
```

---

## 3. Generating Certificates

### Step 3.1: Run Certificate Generation Script

```bash
# Make script executable
chmod +x scripts/gen-certs.sh

# Generate certificates
./scripts/gen-certs.sh
```

**Expected output:**
```
Generating CA certificate...
Generating server certificate...
Generating admin client certificate...
Generating user client certificate...
Generating viewer client certificate...

Certificates generated successfully in ./certs/

Files created:
  CA:       ca.crt, ca.key
  Server:   server.crt, server.key
  Admin:    admin.crt, admin.key
  User:     user-alice.crt, user-alice.key
  Viewer:   viewer.crt, viewer.key
  Default:  client.crt, client.key (symlinks to admin)
```

### Step 3.2: Verify Certificates

```bash
# List generated files
ls -la certs/

# Verify CA certificate
openssl x509 -in certs/ca.crt -text -noout | head -20

# Verify server certificate
openssl x509 -in certs/server.crt -text -noout | grep -A1 "Subject:"

# Verify admin certificate CN
openssl x509 -in certs/admin.crt -text -noout | grep "Subject:"
# Should show: CN = admin@jobworker

# Verify user certificate CN
openssl x509 -in certs/user-alice.crt -text -noout | grep "Subject:"
# Should show: CN = user-alice@jobworker
```

---

## 4. Running the Server

### Step 4.1: Start the Server

```bash
# Terminal 1: Run server
./bin/server \
    -addr :50051 \
    -cert certs/server.crt \
    -key certs/server.key \
    -ca certs/ca.crt
```

**Expected output:**
```
2026/01/20 10:00:00 Server listening on :50051
```

### Step 4.2: Verify Server is Running

```bash
# Terminal 2: Check if port is listening
lsof -i :50051
# or
netstat -an | grep 50051
```

---

## 5. Manual Testing with CLI

Open a **new terminal** (Terminal 2) for testing.

### 5.1 Test: Start a Simple Job (Admin)

```bash
# Use admin certificate
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    start echo "Hello, World!"
```

**Expected output:**
```
Job started: job-xxxxxxxx
```

Save the job ID for later tests:
```bash
export JOB_ID="job-xxxxxxxx"  # Replace with actual ID
```

### 5.2 Test: Get Job Status

```bash
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    status $JOB_ID
```

**Expected output:**
```
Job ID:     job-xxxxxxxx
Status:     completed
Command:    echo Hello, World!
Owner:      admin
PID:        12345
Exit Code:  0
Started:    2026-01-20T10:00:00Z
Finished:   2026-01-20T10:00:01Z
```

### 5.3 Test: Get Job Output

```bash
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    logs $JOB_ID
```

**Expected output:**
```
Hello, World!
```

### 5.4 Test: List Jobs

```bash
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    list
```

**Expected output:**
```
ID              STATUS      OWNER      COMMAND
job-xxxxxxxx    completed   admin      echo
```

### 5.5 Test: Start Long-Running Job and Stop It

```bash
# Start a job that runs for 60 seconds
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    start sleep 60

# Output: Job started: job-yyyyyyyy
export LONG_JOB="job-yyyyyyyy"  # Replace with actual ID

# Check it's running
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    status $LONG_JOB
# Status should be: running

# Stop the job
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    stop $LONG_JOB

# Output: Job stopped: job-yyyyyyyy

# Verify it's stopped
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    status $LONG_JOB
# Status should be: stopped
```

### 5.6 Test: Output Streaming (Follow Mode)

```bash
# Terminal 2: Start a job that produces output over time
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    start sh -c "for i in 1 2 3 4 5; do echo Line \$i; sleep 1; done"

# Note the job ID
export STREAM_JOB="job-zzzzzzzz"

# Terminal 3: Stream output in follow mode
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    logs -f $STREAM_JOB
```

**Expected output (appears line by line with ~1 second delay):**
```
Line 1
Line 2
Line 3
Line 4
Line 5
```

### 5.7 Test: Job with Resource Limits

```bash
# Start job with CPU and memory limits
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    start --cpu-limit 50 --memory-limit 100M echo "Limited job"

# Check the limits in status
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca certs/ca.crt \
    status <job-id>
```

**Expected output includes:**
```
Limits:
  CPU:      50%
  Memory:   100.0M
```

---

## 6. Testing All Requirements

### 6.1 Test: mTLS Authentication

#### Test: Connection without certificate (should fail)
```bash
# This should fail - no way to connect without certs using our client
# The client requires --cert, --key, --ca flags
```

#### Test: Connection with wrong CA (should fail)
```bash
# Generate a different CA
openssl ecparam -name secp384r1 -genkey -out /tmp/wrong-ca.key
openssl req -new -x509 -sha384 -days 1 -key /tmp/wrong-ca.key -out /tmp/wrong-ca.crt \
    -subj "/CN=Wrong CA"

# Try to connect with wrong CA
./bin/jobctl \
    --server localhost:50051 \
    --cert certs/admin.crt \
    --key certs/admin.key \
    --ca /tmp/wrong-ca.crt \
    list
```

**Expected:** Connection error (certificate verification failed)

### 6.2 Test: Authorization (RBAC)

#### Test: Admin can access all jobs
```bash
# Create job as admin
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 start echo "admin job"

# Admin can list all
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 list
```

#### Test: User can only access own jobs
```bash
# Create job as alice
./bin/jobctl --cert certs/user-alice.crt --key certs/user-alice.key --ca certs/ca.crt \
    --server localhost:50051 start echo "alice job"
# Note: Job started: job-alice1

# Alice can see her job
./bin/jobctl --cert certs/user-alice.crt --key certs/user-alice.key --ca certs/ca.crt \
    --server localhost:50051 list
# Should show only alice's jobs

# Alice cannot stop admin's job
./bin/jobctl --cert certs/user-alice.crt --key certs/user-alice.key --ca certs/ca.crt \
    --server localhost:50051 stop <admin-job-id>
# Expected: Permission denied error
```

#### Test: Viewer has read-only access
```bash
# Viewer can list jobs
./bin/jobctl --cert certs/viewer.crt --key certs/viewer.key --ca certs/ca.crt \
    --server localhost:50051 list
# Should show all jobs

# Viewer cannot start jobs
./bin/jobctl --cert certs/viewer.crt --key certs/viewer.key --ca certs/ca.crt \
    --server localhost:50051 start echo "viewer job"
# Expected: Permission denied error

# Viewer cannot stop jobs
./bin/jobctl --cert certs/viewer.crt --key certs/viewer.key --ca certs/ca.crt \
    --server localhost:50051 stop <any-job-id>
# Expected: Permission denied error
```

### 6.3 Test: Output Streaming with Multiple Clients

```bash
# Terminal 2: Start a long-running job with continuous output
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 \
    start sh -c "for i in \$(seq 1 20); do echo Line \$i; sleep 0.5; done"
# Note the job ID

# Terminal 3: Stream output (client 1)
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 logs -f <job-id>

# Terminal 4: Stream output (client 2) - start after a few seconds
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 logs -f <job-id>
```

**Expected:** Both clients receive ALL output from the beginning, then continue streaming new output.

### 6.4 Test: Binary Output

```bash
# Create a job that outputs binary data
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 \
    start sh -c "echo -e '\\x00\\x01\\x02\\xff\\xfe'"

# Get the output
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 logs <job-id> | xxd
```

**Expected:** Binary data should be preserved correctly.

### 6.5 Test: Failed Job (Non-Zero Exit Code)

```bash
# Start a job that fails
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 start sh -c "exit 42"

# Check status
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 status <job-id>
```

**Expected:**
```
Status:     failed
Exit Code:  42
```

### 6.6 Test: Child Process Termination

```bash
# Start a job that spawns child processes
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 \
    start sh -c "sleep 100 & sleep 100 & sleep 100 & wait"

# Get the job ID and check running processes
JOB_ID=<job-id>

# Check processes are running
ps aux | grep sleep

# Stop the job
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 stop $JOB_ID

# Verify all child processes are gone
ps aux | grep sleep
```

**Expected:** All sleep processes should be terminated.

### 6.7 Test: Cgroups Resource Limits (Linux with root only)

```bash
# Check if cgroups v2 is available
cat /sys/fs/cgroup/cgroup.controllers

# Start server with sudo (for cgroup access)
sudo ./bin/server -addr :50051 -cert certs/server.crt -key certs/server.key -ca certs/ca.crt

# Start a CPU-intensive job with 50% CPU limit
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 \
    start --cpu-limit 50 sh -c "while true; do :; done"

# Check CPU usage (should be ~50%)
top -p <pid>

# Check cgroup was created
ls /sys/fs/cgroup/jobworker/

# Stop the job
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    --server localhost:50051 stop <job-id>

# Verify cgroup is cleaned up
ls /sys/fs/cgroup/jobworker/
```

---

## 7. Running Automated Tests

### Run All Unit Tests

```bash
go test -v ./...
```

### Run Tests with Race Detector

```bash
go test -v -race ./...
```

### Run Integration Tests (mTLS/gRPC)

Integration tests verify the complete flow including mTLS authentication,
role-based authorization, and job lifecycle operations.

```bash
# First, generate certificates
./scripts/gen-certs.sh

# Run integration tests (requires -tags=integration)
go test -v -race -tags=integration ./cmd/server/...
```

**Integration tests cover:**
- Admin full access verification
- User can only access own jobs
- Viewer read-only access
- Output streaming
- Job stop functionality
- Invalid certificate rejection
- Job not found error handling
- Invalid request error handling

### Run ALL Tests (Unit + Integration)

```bash
go test -v -race -tags=integration ./...
```

### Run Tests with Coverage

```bash
go test -v -race -tags=integration -coverprofile=coverage.out ./...
go tool cover -html=coverage.out -o coverage.html
open coverage.html  # macOS
# or: xdg-open coverage.html  # Linux
```

### Run Specific Package Tests

```bash
# Buffer tests
go test -v ./internal/buffer/

# Worker tests  
go test -v ./pkg/worker/

# Auth tests
go test -v ./pkg/auth/

# Cgroup tests (may require root for integration tests)
go test -v ./pkg/cgroup/

# Server integration tests
go test -v -tags=integration ./cmd/server/
```

---

## 8. Troubleshooting

### Problem: "connection refused"

**Cause:** Server is not running or wrong address.

**Solution:**
```bash
# Check if server is running
ps aux | grep server

# Check if port is listening
lsof -i :50051

# Restart server
./bin/server -addr :50051 -cert certs/server.crt -key certs/server.key -ca certs/ca.crt
```

### Problem: "certificate verify failed"

**Cause:** Wrong CA certificate or expired certificates.

**Solution:**
```bash
# Regenerate all certificates
rm -rf certs/
./scripts/gen-certs.sh

# Verify certificates are valid
openssl x509 -in certs/ca.crt -text -noout | grep "Not After"
```

### Problem: "permission denied" when creating cgroups

**Cause:** Need root privileges for cgroup operations.

**Solution:**
```bash
# Run server with sudo
sudo ./bin/server -addr :50051 -cert certs/server.crt -key certs/server.key -ca certs/ca.crt

# Or, the server will automatically use NullManager (no limits) without root
```

### Problem: "cgroups v2 not supported"

**Cause:** System uses cgroups v1 or cgroups not mounted.

**Solution:**
```bash
# Check cgroup version
mount | grep cgroup

# For cgroups v2, you should see:
# cgroup2 on /sys/fs/cgroup type cgroup2

# The service will work without cgroups (no resource limits)
```

### Problem: Build fails with import errors

**Solution:**
```bash
# Clean and rebuild
go clean -cache
go mod download
go mod tidy
go build -o bin/server ./cmd/server
go build -o bin/jobctl ./cmd/jobctl
```

---

## Quick Reference: Command Cheat Sheet

```bash
# Setup
./scripts/gen-certs.sh
go build -o bin/server ./cmd/server
go build -o bin/jobctl ./cmd/jobctl

# Run server
./bin/server -addr :50051 -cert certs/server.crt -key certs/server.key -ca certs/ca.crt

# Client commands (use admin certs)
CERTS="--cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt --server localhost:50051"

./bin/jobctl $CERTS start echo hello
./bin/jobctl $CERTS start --cpu-limit 50 --memory-limit 512M ./heavy-task
./bin/jobctl $CERTS status <job-id>
./bin/jobctl $CERTS logs <job-id>
./bin/jobctl $CERTS logs -f <job-id>
./bin/jobctl $CERTS stop <job-id>
./bin/jobctl $CERTS list
./bin/jobctl $CERTS list --state running

# Run tests
go test -v -race ./...
```
