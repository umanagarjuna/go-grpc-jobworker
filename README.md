# Job Worker Service

A secure job worker service that provides a gRPC API to run arbitrary Linux processes with resource controls, mTLS authentication, and real-time output streaming.

## Features

- **Job Management**: Start, stop, and monitor jobs remotely
- **Output Streaming**: Real-time streaming of job output to multiple concurrent clients
- **Resource Control**: CPU, memory, and disk I/O limits using cgroups v2
- **mTLS Authentication**: Mutual TLS with certificate-based identity
- **Role-Based Authorization**: Admin, User, and Viewer roles
- **Process Isolation**: Jobs run in isolated cgroups with proper cleanup
- **Namespace Isolation** (Level 5): Optional PID, mount, and network namespaces on Linux

## Requirements

- Go 1.22+
- Linux with cgroups v2 (for resource limits)
- OpenSSL (for certificate generation)
- Protocol Buffers compiler (`protoc`)

## Quick Start

### 1. Install Dependencies

```bash
# Install protobuf tools
make install-tools

# Download Go dependencies
make deps
```

### 2. Generate Certificates

```bash
make certs
```

This creates test certificates in `./certs/`:
- `ca.crt`, `ca.key` - Certificate Authority
- `server.crt`, `server.key` - Server certificate
- `admin.crt`, `admin.key` - Admin client certificate
- `user-alice.crt`, `user-alice.key` - User client certificate
- `viewer.crt`, `viewer.key` - Viewer client certificate

### 3. Generate Protobuf Code

```bash
make proto
```

### 4. Build

```bash
make build
```

Binaries are created in `./bin/`:
- `server` - gRPC server
- `jobctl` - CLI client

### 5. Run the Server

```bash
./bin/server -addr :50051 \
    -cert certs/server.crt \
    -key certs/server.key \
    -ca certs/ca.crt

# With namespace isolation (Linux only, requires root)
sudo ./bin/server -addr :50051 \
    -cert certs/server.crt \
    -key certs/server.key \
    -ca certs/ca.crt \
    -namespaces
```

### 6. Use the CLI

```bash
# Start a job
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    start echo hello world

# List jobs
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    list

# Get job status
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    status job-xxxxxxxx

# Stream job output
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    logs -f job-xxxxxxxx

# Stop a job
./bin/jobctl --cert certs/admin.crt --key certs/admin.key --ca certs/ca.crt \
    stop job-xxxxxxxx
```

## CLI Usage

### Start a Job

```bash
jobctl start [command] [args...]

# With resource limits
jobctl start --cpu-limit 50 --memory-limit 512M ./heavy-task

# Options:
#   --cpu-limit        CPU limit as percentage (1-100)
#   --memory-limit     Memory limit (e.g., 512M, 1G)
#   --io-read-limit    Disk I/O read limit per second
#   --io-write-limit   Disk I/O write limit per second
```

### Stop a Job

```bash
jobctl stop <job-id>
```

### Get Job Status

```bash
jobctl status <job-id>
```

### Stream Job Output

```bash
jobctl logs <job-id>

# Follow output until job completes
jobctl logs -f <job-id>
```

### List Jobs

```bash
jobctl list

# Show only own jobs
jobctl list --owned

# Filter by state
jobctl list --state running
```

## Authorization

The service uses certificate Common Name (CN) to determine user roles:

| Certificate CN | Role | Permissions |
|---------------|------|-------------|
| `admin@jobworker` | Admin | Full access to all jobs |
| `user-{name}@jobworker` | User | Can start jobs, access own jobs only |
| `viewer@jobworker` | Viewer | Read-only access to all jobs |

## Security

### TLS Configuration

- **TLS Version**: TLS 1.3 only
- **Cipher Suites**: AES-256-GCM, ChaCha20-Poly1305, AES-128-GCM
- **Certificate Keys**: ECDSA P-384 or RSA 4096-bit
- **Signature Algorithm**: SHA-384 or SHA-512

### Process Isolation

- Jobs run in separate cgroups (resource limits)
- Process groups ensure child processes are cleaned up
- Resource limits prevent denial-of-service
- Optional Linux namespace isolation:
  - PID namespace: Job sees isolated PID space
  - Network namespace: Isolated network stack
  - Mount namespace: Isolated filesystem view

## Architecture

```
├── cmd/
│   ├── server/     # gRPC server
│   └── jobctl/     # CLI client
├── pkg/
│   ├── worker/     # Job management library
│   ├── cgroup/     # Cgroups v2 integration
│   ├── auth/       # mTLS and authorization
│   └── proto/      # Generated protobuf code
├── api/
│   └── jobworker.proto  # gRPC service definition
├── internal/
│   └── buffer/     # Output streaming buffer
└── scripts/
    └── gen-certs.sh    # Certificate generation
```

## Testing

```bash
# Run unit tests
make test

# Run unit tests with race detector
go test -race ./...

# Run integration tests (mTLS, authorization, job lifecycle)
go test -race -tags=integration ./cmd/server/...

# Run ALL tests (unit + integration)
go test -race -tags=integration ./...

# Run tests with coverage
make test-cover
```

See [TESTING.md](TESTING.md) for comprehensive manual and automated testing guide.

## Development

```bash
# Format code
make fmt

# Run linter
make lint

# Clean build artifacts
make clean
```

## Trade-offs and Future Improvements

### Current Limitations

1. **Single node**: No distributed coordination
2. **In-memory state**: Jobs lost on restart
3. **No persistence**: Output buffer is memory-only

### Future Improvements

1. Add SQLite/PostgreSQL for job state persistence
2. Stream output to disk for large outputs
3. Add etcd for distributed coordination
4. Add Prometheus metrics endpoint
5. Add configuration file support
6. Add job queuing and scheduling

## License

This project is for interview purposes. See the design document for details.
