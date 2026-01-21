# Job Worker Service - Design Document

## Overview

This document describes the design of a job worker service that provides an API to run arbitrary Linux processes with resource controls, secure authentication, and real-time output streaming.

## Scope

The system consists of three components:
1. **Worker Library**: Core functionality for job lifecycle management
2. **gRPC Server**: API layer with mTLS authentication
3. **CLI Client**: Command-line interface for interacting with the service

## CLI User Experience

### Starting a job
```bash
# Start a simple command
$ jobctl start --command "echo hello world"
Job started: job-a1b2c3d4

# Start with resource limits
$ jobctl start --command "/usr/bin/heavy-task" \
    --cpu-limit 50 \
    --memory-limit 512M \
    --io-limit 10M
Job started: job-e5f6g7h8
```

### Getting job status
```bash
$ jobctl status job-a1b2c3d4
Job ID:     job-a1b2c3d4
Status:     running
Command:    echo hello world
Started:    2026-01-20T10:30:00Z
PID:        12345
```

### Streaming output
```bash
$ jobctl logs job-a1b2c3d4 --follow
hello world
# Stream continues until job completes or Ctrl+C
```

### Stopping a job
```bash
$ jobctl stop job-a1b2c3d4
Job stopped: job-a1b2c3d4
```

### Listing jobs
```bash
$ jobctl list
ID              STATUS      COMMAND
job-a1b2c3d4    completed   echo hello world
job-e5f6g7h8    running     /usr/bin/heavy-task
```

## API Design

### gRPC Service Definition

```protobuf
service JobWorker {
    rpc Start(StartRequest) returns (StartResponse);
    rpc Stop(StopRequest) returns (StopResponse);
    rpc Status(StatusRequest) returns (StatusResponse);
    rpc StreamOutput(StreamOutputRequest) returns (stream OutputChunk);
    rpc List(ListRequest) returns (ListResponse);
}
```

### Authorization Scheme

A simple role-based authorization using certificate Common Name (CN):
- **admin**: Full access to all operations
- **user**: Can start jobs and view/stream their own jobs only
- **viewer**: Read-only access to all jobs

The CN field in the client certificate determines the role:
- `admin@jobworker` → admin role
- `user-{username}@jobworker` → user role (owns jobs they create)
- `viewer@jobworker` → viewer role

## Security Considerations

### TLS Configuration

**TLS Version**: TLS 1.3 only (strongest security, no legacy support needed)

**Cipher Suites** (TLS 1.3 suites, in order of preference):
1. `TLS_AES_256_GCM_SHA384`
2. `TLS_CHACHA20_POLY1305_SHA256`
3. `TLS_AES_128_GCM_SHA256`

**Certificate Requirements**:
- RSA keys: minimum 4096 bits
- ECDSA keys: P-384 or P-521 curves
- Certificate validity: 1 year maximum
- Signature algorithm: SHA-384 or SHA-512

### mTLS Authentication

Both server and client present certificates:
1. Server presents certificate signed by CA
2. Client presents certificate signed by same CA
3. Both parties verify the other's certificate chain
4. Client CN determines authorization role

### Process Isolation

Jobs run in isolated cgroups preventing:
- Resource exhaustion attacks
- Process escape (children tracked via cgroup)
- Cross-job interference

## Output Streaming Design

### Efficient Discovery (No Polling)

Output streaming uses an event-driven approach:
1. Job output is written to a buffer with a condition variable
2. Readers block on the condition variable when caught up
3. Writers signal the condition variable on new data
4. This eliminates busy-waiting entirely

### Data Flow

```
Process stdout/stderr → Ring Buffer (in-memory) → gRPC stream → Client
                              ↓
                        Condition Variable (signals new data)
```

### Multiple Concurrent Clients

Each client maintains its own read position in the buffer. The ring buffer:
- Stores data from process start
- Allows multiple readers at different positions
- Uses reference counting to track active readers
- Supports both text and binary data (raw bytes)

## Process Execution Lifecycle

### Starting a Job

1. Generate unique job ID (UUID)
2. Create cgroup for the job with resource limits
3. Fork and exec the process in the cgroup
4. Capture stdout/stderr to buffer
5. Record job metadata (PID, start time, command)
6. Return job ID to client

### Stopping a Job

1. Validate job exists and caller is authorized
2. Send SIGTERM to process group (kills children too)
3. Wait with timeout (5 seconds)
4. If still running, send SIGKILL to cgroup
5. Read cgroup.kill (cgroups v2) to ensure all processes terminated
6. Clean up cgroup
7. Mark job as stopped

### Cgroups Integration

Using cgroups v2 (unified hierarchy):

```
/sys/fs/cgroup/jobworker/
└── job-{uuid}/
    ├── cpu.max          # CPU limit (quota period)
    ├── memory.max       # Memory limit in bytes
    ├── io.max           # Disk I/O limit (rbps, wbps)
    ├── cgroup.procs     # Process list
    └── cgroup.kill      # Kill all processes
```

**Resource Controls**:
- **CPU**: `cpu.max` format: `$QUOTA $PERIOD` (e.g., "50000 100000" for 50%)
- **Memory**: `memory.max` in bytes (e.g., "536870912" for 512MB)
- **Disk I/O**: `io.max` format: `$MAJ:$MIN rbps=$R wbps=$W`

## Implementation Details

### Project Structure

```
/
├── cmd/
│   ├── server/         # gRPC server binary
│   └── jobctl/         # CLI client binary
├── pkg/
│   ├── worker/         # Job worker library
│   ├── cgroup/         # Cgroups v2 integration
│   ├── auth/           # mTLS and authorization
│   └── proto/          # Generated protobuf code
├── api/
│   └── jobworker.proto # gRPC service definition
├── certs/              # Pre-generated test certificates
└── internal/
    └── buffer/         # Output streaming buffer
```

### Error Handling

All errors include:
- Error code (gRPC status codes)
- Human-readable message
- Context (job ID, operation, etc.)

### Concurrency Model

- Job registry protected by RWMutex
- Output buffer uses sync.Cond for efficient signaling
- Each job runs in its own goroutine
- Graceful shutdown waits for in-flight operations

## Trade-offs and Future Improvements

### Current Limitations

1. **Single node**: No distributed coordination
2. **In-memory state**: Jobs lost on restart
3. **No job persistence**: Output buffer is memory-only
4. **Hardcoded paths**: Cgroup paths are fixed

### Future Improvements

1. **Persistence**: Add SQLite/PostgreSQL for job state
2. **Output storage**: Stream to disk for large outputs
3. **Clustering**: Add etcd for distributed coordination
4. **Metrics**: Add Prometheus metrics endpoint
5. **Configuration**: Use environment variables/config file
6. **Job queuing**: Add priority queues and scheduling

## Testing Strategy

Key components with test coverage:
1. **Worker library**: Start/stop/status operations
2. **Authorization**: Role-based access control
3. **Output streaming**: Concurrent readers, binary data
4. **Cgroups**: Resource limit enforcement

Tests include both happy path and error scenarios.
