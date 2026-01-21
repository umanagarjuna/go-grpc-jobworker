# RFD: Job Worker Service

**Author:** Uma Nagarjuna Reddy Banka
**Date:** 2026-01-20  
**Status:** Draft  
**Target Level:** 5

## 1. Overview

This document describes the design of a job worker service that provides a secure gRPC API for running arbitrary Linux processes with resource controls, mTLS authentication, and real-time output streaming.

### 1.1 Problem Statement

Organizations need a secure, auditable way to execute arbitrary commands on remote infrastructure. Existing solutions often lack:
- Strong authentication and authorization
- Resource isolation to prevent runaway processes
- Real-time output streaming for monitoring
- Proper cleanup of orphaned child processes

### 1.2 Goals

1. Provide a reusable library for job lifecycle management
2. Expose a secure gRPC API with mTLS authentication
3. Support resource limits via cgroups v2 (CPU, memory, I/O)
4. Enable real-time output streaming to multiple concurrent clients
5. Ensure reliable process termination including child processes

### 1.3 Non-Goals

- Job persistence across server restarts
- Distributed job scheduling across multiple nodes
- Container-based isolation
- Job queuing or prioritization

## 2. Proposed Design

### 2.1 Architecture

```
┌─────────────────────────────────────────────────────────────────┐
│                         CLI Client                               │
│                        (cmd/jobctl)                              │
└─────────────────────────┬───────────────────────────────────────┘
                          │ gRPC + mTLS
                          ▼
┌─────────────────────────────────────────────────────────────────┐
│                       gRPC Server                                │
│                      (cmd/server)                                │
│  ┌─────────────────────────────────────────────────────────┐   │
│  │                   Authentication                          │   │
│  │              (mTLS Certificate Verification)              │   │
│  └─────────────────────────────────────────────────────────┘   │
│  ┌─────────────────────────────────────────────────────────┐   │
│  │                   Authorization                           │   │
│  │           (Role-Based Access Control from CN)             │   │
│  └─────────────────────────────────────────────────────────┘   │
└─────────────────────────┬───────────────────────────────────────┘
                          │
                          ▼
┌─────────────────────────────────────────────────────────────────┐
│                     Worker Library                               │
│                     (pkg/worker)                                 │
│  ┌──────────────┐  ┌──────────────┐  ┌──────────────────────┐  │
│  │ Job Manager  │  │ Output Buffer│  │ Cgroup Integration   │  │
│  │              │  │  (streaming) │  │  (resource limits)   │  │
│  └──────────────┘  └──────────────┘  └──────────────────────┘  │
└─────────────────────────┬───────────────────────────────────────┘
                          │
                          ▼
┌─────────────────────────────────────────────────────────────────┐
│                      Linux Kernel                                │
│         (Process Execution, Cgroups v2, Signals)                 │
└─────────────────────────────────────────────────────────────────┘
```

### 2.2 Component Overview

| Component | Purpose |
|-----------|---------|
| `pkg/worker` | Core job lifecycle management (start, stop, status) |
| `pkg/cgroup` | Cgroups v2 integration for resource limits |
| `pkg/auth` | mTLS authentication and RBAC authorization |
| `internal/buffer` | Efficient output streaming with multiple readers |
| `cmd/server` | gRPC server implementation |
| `cmd/jobctl` | CLI client |

## 3. CLI User Experience

### 3.1 Starting a Job

```bash
# Basic usage
$ jobctl start echo "Hello, World!"
Job started: job-a1b2c3d4

# With resource limits
$ jobctl start --cpu-limit 50 --memory-limit 512M ./heavy-computation
Job started: job-e5f6g7h8

# Long-running process
$ jobctl start --cpu-limit 25 --memory-limit 1G --io-write-limit 10M /usr/bin/backup-script
Job started: job-i9j0k1l2
```

### 3.2 Checking Job Status

```bash
$ jobctl status job-a1b2c3d4
Job ID:     job-a1b2c3d4
Status:     completed
Command:    echo "Hello, World!"
Owner:      alice
PID:        12345
Exit Code:  0
Started:    2026-01-20T10:30:00Z
Finished:   2026-01-20T10:30:01Z
```

### 3.3 Streaming Output

```bash
# Get all output (waits if job is running)
$ jobctl logs job-a1b2c3d4
Hello, World!

# Follow output in real-time (like tail -f)
$ jobctl logs -f job-e5f6g7h8
Processing file 1/100...
Processing file 2/100...
^C
```

### 3.4 Stopping a Job

```bash
$ jobctl stop job-e5f6g7h8
Job stopped: job-e5f6g7h8
```

### 3.5 Listing Jobs

```bash
$ jobctl list
ID              STATUS      OWNER      COMMAND
job-a1b2c3d4    completed   alice      echo "Hello, World!"
job-e5f6g7h8    stopped     alice      ./heavy-computation
job-i9j0k1l2    running     bob        /usr/bin/backup-script

# Filter by state
$ jobctl list --state running
ID              STATUS      OWNER      COMMAND
job-i9j0k1l2    running     bob        /usr/bin/backup-script
```

## 4. API Design

### 4.1 gRPC Service Definition

```protobuf
service JobWorker {
    // Start a new job
    rpc Start(StartRequest) returns (StartResponse);
    
    // Stop a running job
    rpc Stop(StopRequest) returns (StopResponse);
    
    // Get job status
    rpc Status(StatusRequest) returns (StatusResponse);
    
    // Stream job output (server streaming)
    rpc StreamOutput(StreamOutputRequest) returns (stream OutputChunk);
    
    // List jobs
    rpc List(ListRequest) returns (ListResponse);
}
```

### 4.2 Key Messages

```protobuf
message StartRequest {
    repeated string command = 1;  // ["echo", "hello"]
    ResourceLimits limits = 2;    // Optional resource limits
}

message ResourceLimits {
    uint32 cpu_percent = 1;   // 1-100, 0 = unlimited
    uint64 memory_bytes = 2;  // bytes, 0 = unlimited
    uint64 io_read_bps = 3;   // bytes/sec, 0 = unlimited
    uint64 io_write_bps = 4;  // bytes/sec, 0 = unlimited
}

message OutputChunk {
    bytes data = 1;                    // Raw output (may be binary)
    google.protobuf.Timestamp timestamp = 2;
}
```

### 4.3 Error Handling

All errors use standard gRPC status codes:

| Code | Usage |
|------|-------|
| `UNAUTHENTICATED` | Missing or invalid client certificate |
| `PERMISSION_DENIED` | User lacks permission for operation |
| `NOT_FOUND` | Job ID doesn't exist |
| `FAILED_PRECONDITION` | Invalid state (e.g., stopping completed job) |
| `INVALID_ARGUMENT` | Bad request (e.g., empty command) |
| `INTERNAL` | Server-side error |

## 5. Security Considerations

### 5.1 TLS Configuration

**Protocol Version:** TLS 1.3 only

TLS 1.3 is chosen because:
- Removes legacy insecure features (RSA key exchange, static DH, CBC mode ciphers)
- Mandatory forward secrecy
- Faster handshake (1-RTT)
- Simplified, more auditable protocol

**Cipher Suites:** (TLS 1.3 default, in preference order)
1. `TLS_AES_256_GCM_SHA384` - AES-256 with GCM mode
2. `TLS_CHACHA20_POLY1305_SHA256` - ChaCha20 for non-AES hardware
3. `TLS_AES_128_GCM_SHA256` - AES-128 fallback

**Certificate Requirements:**
- Key type: ECDSA P-384 (preferred) or RSA 4096-bit minimum
- Signature algorithm: SHA-384 or SHA-512
- Validity: Maximum 1 year
- Key usage: Digital signature (required)
- Extended key usage: Server auth (server), Client auth (client)

### 5.2 mTLS Authentication

```
┌────────┐                              ┌────────┐
│ Client │                              │ Server │
└───┬────┘                              └───┬────┘
    │                                       │
    │ ─────── ClientHello ──────────────▶  │
    │                                       │
    │ ◀────── ServerHello ─────────────── │
    │ ◀────── Certificate (server) ─────  │
    │ ◀────── CertificateRequest ───────  │
    │                                       │
    │ ─────── Certificate (client) ─────▶  │
    │ ─────── CertificateVerify ────────▶  │
    │ ─────── Finished ─────────────────▶  │
    │                                       │
    │ ◀────── Finished ─────────────────  │
    │                                       │
    │ ═══════ Encrypted Application Data ══│
```

Both parties verify:
1. Certificate is signed by trusted CA
2. Certificate is not expired
3. Certificate has correct key usage

### 5.3 Authorization Scheme

Identity is derived from the client certificate's Common Name (CN):

| CN Pattern | Role | Permissions |
|------------|------|-------------|
| `admin@jobworker` | Admin | Full access to all operations and jobs |
| `user-{name}@jobworker` | User | Start jobs, access only own jobs |
| `viewer@jobworker` | Viewer | Read-only access to all jobs |

**Permission Matrix:**

| Operation | Admin | User | Viewer |
|-----------|-------|------|--------|
| Start | ✓ | ✓ | ✗ |
| Stop (own) | ✓ | ✓ | ✗ |
| Stop (other) | ✓ | ✗ | ✗ |
| Status (own) | ✓ | ✓ | ✓ |
| Status (other) | ✓ | ✗ | ✓ |
| StreamOutput (own) | ✓ | ✓ | ✓ |
| StreamOutput (other) | ✓ | ✗ | ✓ |
| List (all) | ✓ | ✗ | ✓ |
| List (own) | ✓ | ✓ | ✓ |

### 5.4 Process Isolation

Jobs are isolated using:
1. **Cgroups v2**: Resource limits enforced by kernel
2. **Process groups**: Enable killing entire process trees
3. **Separate cgroup per job**: Prevents cross-job interference

## 6. Output Streaming Design

### 6.1 Requirements

- Output must be captured from process start (no data loss)
- Multiple clients can stream the same job concurrently
- No assumptions about output format (may be binary)
- No busy-waiting or polling

### 6.2 Buffer Design

```
                    ┌─────────────────────────────────────┐
                    │         TimestampedBuffer           │
                    │                                     │
   Process ────────▶│  [Chunk0] [Chunk1] [Chunk2] ...    │
   stdout/stderr    │     │        │        │            │
                    │     │        │        │            │
                    │  ┌──┴────────┴────────┴──┐         │
                    │  │   sync.Cond (signal)  │         │
                    │  └───────────────────────┘         │
                    │     ▲        ▲        ▲            │
                    └─────┼────────┼────────┼────────────┘
                          │        │        │
                    ┌─────┴──┐ ┌───┴───┐ ┌──┴─────┐
                    │Reader 1│ │Reader 2│ │Reader 3│
                    │ pos=2  │ │ pos=1  │ │ pos=0  │
                    └────────┘ └────────┘ └────────┘
```

**Key features:**
- Each write creates a timestamped chunk
- Readers maintain independent positions
- `sync.Cond` signals readers when new data arrives
- Readers block efficiently (no polling) when caught up

### 6.3 Data Flow

1. Process writes to stdout/stderr
2. Data is captured and stored as a timestamped Chunk
3. `Broadcast()` wakes all waiting readers
4. Readers copy available data and advance their position
5. If reader is caught up, it blocks on `Wait()`
6. When process exits, buffer is closed
7. Readers receive `io.EOF` after consuming all data

## 7. Process Execution Lifecycle

### 7.1 Starting a Job

```
Start Request
     │
     ▼
┌────────────────────┐
│ Generate Job ID    │ (UUID-based, e.g., "job-a1b2c3d4")
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ Create Cgroup      │ /sys/fs/cgroup/jobworker/{job-id}/
│ - Set cpu.max      │ 
│ - Set memory.max   │
│ - Set io.max       │
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ Create Process     │
│ - Set Setpgid=true │ (new process group)
│ - Pipe stdout/err  │ (to output buffer)
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ cmd.Start()        │
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ Add PID to Cgroup  │ Write PID to cgroup.procs
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ Store Job          │ In-memory map[jobID]*Job
└─────────┬──────────┘
          │
          ▼
┌────────────────────┐
│ go waitForComplete │ Background goroutine
└─────────┬──────────┘
          │
          ▼
     Return Job ID
```

### 7.2 Stopping a Job

```
Stop Request
     │
     ▼
┌─────────────────────────┐
│ Validate Job Exists     │
│ Validate Job is Running │
└────────────┬────────────┘
             │
             ▼
┌─────────────────────────┐
│ Cancel Context          │ Interrupts blocking I/O
└────────────┬────────────┘
             │
             ▼
┌─────────────────────────┐
│ SIGTERM to Process Group│ kill(-PID, SIGTERM)
│ (Allows graceful exit)  │
└────────────┬────────────┘
             │
             ▼
┌─────────────────────────┐
│ Wait for StopTimeout    │ Default: 5 seconds
└────────────┬────────────┘
             │
      ┌──────┴──────┐
      │             │
   Exited?       Timeout
      │             │
      ▼             ▼
   Done     ┌─────────────────────────┐
            │ cgroup.kill (if avail)  │ Kernel 5.14+
            │ OR                      │
            │ SIGKILL to process group│
            └────────────┬────────────┘
                         │
                         ▼
            ┌─────────────────────────┐
            │ Wait for Exit           │
            └────────────┬────────────┘
                         │
                         ▼
            ┌─────────────────────────┐
            │ Remove Cgroup           │ rmdir {job-id}
            └─────────────────────────┘
```

### 7.3 Cgroups v2 Integration

**Directory structure:**
```
/sys/fs/cgroup/
└── jobworker/                    # Parent cgroup for all jobs
    ├── job-a1b2c3d4/             # Per-job cgroup
    │   ├── cgroup.procs          # List of PIDs
    │   ├── cpu.max               # CPU limit
    │   ├── memory.max            # Memory limit
    │   ├── io.max                # I/O limits
    │   └── cgroup.kill           # Kill all processes (kernel 5.14+)
    └── job-e5f6g7h8/
        └── ...
```

**Control file formats:**

| File | Format | Example |
|------|--------|---------|
| `cpu.max` | `$QUOTA $PERIOD` (microseconds) | `50000 100000` (50% CPU) |
| `memory.max` | bytes | `536870912` (512MB) |
| `io.max` | `$MAJ:$MIN rbps=$R wbps=$W` | `8:0 rbps=10485760 wbps=5242880` |

## 8. Implementation Plan

### 8.1 Proposed PRs

| PR | Description | Files |
|----|-------------|-------|
| 1 | Core worker library | `pkg/worker/`, `internal/buffer/` |
| 2 | Cgroups integration | `pkg/cgroup/` |
| 3 | Auth and TLS | `pkg/auth/` |
| 4 | gRPC server | `cmd/server/`, `api/`, `pkg/proto/` |
| 5 | CLI client | `cmd/jobctl/` |

### 8.2 Testing Strategy

**Unit Tests:**
- Buffer operations (concurrent read/write, binary data)
- Authorization rules (role permissions, ownership)
- Worker lifecycle (start, stop, status)

**Integration Tests:**
- Full gRPC flow with mTLS
- Cgroup limit enforcement (requires root)
- Output streaming with multiple clients

## 9. Trade-offs and Future Work

### 9.1 Current Limitations

| Limitation | Rationale |
|------------|-----------|
| Single node | Distributed coordination adds complexity |
| In-memory state | Persistence would require database integration |
| No job queuing | Scope management - adds scheduling complexity |

### 9.2 Future Improvements

1. **Persistence**: Store job state in SQLite/PostgreSQL
2. **Output storage**: Stream large outputs to disk
3. **Metrics**: Add Prometheus endpoint for monitoring
4. **Configuration**: Support config file and environment variables
5. **High availability**: Add leader election with etcd

## 10. Security Checklist

- [x] TLS 1.3 only (no downgrade)
- [x] mTLS with client certificate verification
- [x] Strong cipher suites (AEAD only)
- [x] Role-based access control
- [x] Job ownership enforcement
- [x] Process isolation via cgroups
- [x] Proper signal handling for child processes
- [x] No shell injection (direct exec, not shell)
- [ ] Audit logging (future work)
- [ ] Rate limiting (future work)

## 11. Open Questions

1. Should we support job timeout (automatic termination after N seconds)?
2. Should output buffer have a size limit to prevent memory exhaustion?
3. Should we support environment variables in job requests?

---

**Changelog:**
- 2026-01-20: Initial draft
