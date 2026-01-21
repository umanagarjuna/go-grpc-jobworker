// Package auth provides mTLS authentication and role-based authorization
// for the job worker service.
//
// Authentication:
// Uses mutual TLS (mTLS) where both client and server present certificates
// signed by a common CA. The client's identity is derived from their
// certificate's Common Name (CN).
//
// Authorization:
// A simple role-based scheme where the CN format determines the role:
//   - admin@jobworker → Admin (full access)
//   - user-{name}@jobworker → User (own jobs only)
//   - viewer@jobworker → Viewer (read-only access)
//
// TLS Configuration:
// Uses TLS 1.3 only with strong cipher suites. Client certificates must
// be signed by the same CA as the server certificate.
package auth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
)

// Role represents a user's authorization level.
// The role determines what operations a user can perform.
type Role string

const (
	// RoleAdmin has full access to all jobs and operations.
	RoleAdmin Role = "admin"

	// RoleUser can start jobs and access only their own jobs.
	RoleUser Role = "user"

	// RoleViewer has read-only access to all jobs (cannot start/stop).
	RoleViewer Role = "viewer"
)

// Permission represents an action that can be authorized.
// Each API operation requires a specific permission.
type Permission string

const (
	// PermStart allows starting new jobs.
	PermStart Permission = "start"

	// PermStop allows stopping running jobs.
	PermStop Permission = "stop"

	// PermStatus allows querying job status.
	PermStatus Permission = "status"

	// PermStreamOutput allows streaming job output.
	PermStreamOutput Permission = "stream_output"

	// PermList allows listing jobs.
	PermList Permission = "list"
)

var (
	// ErrNoClientCert is returned when mTLS is required but no client certificate was provided.
	ErrNoClientCert = errors.New("no client certificate provided")

	// ErrUnauthorized is returned when the user lacks permission for the requested operation.
	ErrUnauthorized = errors.New("unauthorized")

	// ErrInvalidCertificate is returned when the certificate CN doesn't match expected format.
	ErrInvalidCertificate = errors.New("invalid certificate")
)

// Identity represents an authenticated user extracted from their certificate.
// The identity determines what operations the user is authorized to perform.
type Identity struct {
	Role     Role   // The user's role (determines permissions)
	Username string // The user's name (for ownership checks)
	CN       string // Raw Common Name from certificate (for debugging/logging)
}

// rolePermissions defines the permission matrix for each role.
// Note: User role permissions are checked at the Authorize level,
// but job ownership is checked separately in AuthorizeForJob.
var rolePermissions = map[Role]map[Permission]bool{
	RoleAdmin: {
		PermStart:        true,
		PermStop:         true,
		PermStatus:       true,
		PermStreamOutput: true,
		PermList:         true,
	},
	RoleUser: {
		PermStart:        true,
		PermStop:         true, // Note: ownership check happens in AuthorizeForJob
		PermStatus:       true, // Note: ownership check happens in AuthorizeForJob
		PermStreamOutput: true, // Note: ownership check happens in AuthorizeForJob
		PermList:         true, // Note: ownership check happens in AuthorizeForJob
	},
	RoleViewer: {
		PermStart:        false, // Viewers cannot start jobs
		PermStop:         false, // Viewers cannot stop jobs
		PermStatus:       true,
		PermStreamOutput: true,
		PermList:         true,
	},
}

// Authorizer handles authorization decisions for API operations.
// It implements a simple role-based access control (RBAC) scheme.
type Authorizer struct{}

// NewAuthorizer creates a new Authorizer instance.
func NewAuthorizer() *Authorizer {
	return &Authorizer{}
}

// ParseIdentity extracts identity information from a certificate Common Name (CN).
//
// The CN format determines the role:
//   - "admin@jobworker" → Admin role
//   - "user-{username}@jobworker" → User role with the specified username
//   - "viewer@jobworker" → Viewer role
//
// Returns ErrInvalidCertificate if the CN doesn't match any expected format.
func ParseIdentity(cn string) (*Identity, error) {
	if cn == "" {
		return nil, ErrInvalidCertificate
	}

	// All valid CNs must end with @jobworker domain
	if !strings.HasSuffix(cn, "@jobworker") {
		return nil, fmt.Errorf("%w: CN must end with @jobworker", ErrInvalidCertificate)
	}

	// Extract the prefix before @jobworker
	prefix := strings.TrimSuffix(cn, "@jobworker")

	switch {
	case prefix == "admin":
		return &Identity{
			Role:     RoleAdmin,
			Username: "admin",
			CN:       cn,
		}, nil

	case prefix == "viewer":
		return &Identity{
			Role:     RoleViewer,
			Username: "viewer",
			CN:       cn,
		}, nil

	case strings.HasPrefix(prefix, "user-"):
		// Extract username from "user-{username}"
		username := strings.TrimPrefix(prefix, "user-")
		if username == "" {
			return nil, fmt.Errorf("%w: empty username", ErrInvalidCertificate)
		}
		return &Identity{
			Role:     RoleUser,
			Username: username,
			CN:       cn,
		}, nil

	default:
		return nil, fmt.Errorf("%w: unknown role prefix: %s", ErrInvalidCertificate, prefix)
	}
}

// IdentityFromContext extracts the authenticated identity from a gRPC context.
// This requires mTLS - the client must have presented a valid certificate.
//
// Returns ErrNoClientCert if the client didn't provide a certificate,
// or ErrInvalidCertificate if the CN format is invalid.
func IdentityFromContext(ctx context.Context) (*Identity, error) {
	// Get peer information from context (contains TLS state)
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, ErrNoClientCert
	}

	// Extract TLS information
	tlsInfo, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok {
		return nil, ErrNoClientCert
	}

	// Get the client certificate (first in the chain)
	if len(tlsInfo.State.PeerCertificates) == 0 {
		return nil, ErrNoClientCert
	}

	cert := tlsInfo.State.PeerCertificates[0]
	return ParseIdentity(cert.Subject.CommonName)
}

// Authorize checks if the identity has permission to perform an operation.
// This is the basic permission check that doesn't consider resource ownership.
//
// Returns nil if authorized, or ErrUnauthorized if not.
func (a *Authorizer) Authorize(identity *Identity, perm Permission) error {
	perms, exists := rolePermissions[identity.Role]
	if !exists {
		return ErrUnauthorized
	}

	if !perms[perm] {
		return fmt.Errorf("%w: role %s cannot %s", ErrUnauthorized, identity.Role, perm)
	}

	return nil
}

// AuthorizeForJob checks if the identity can perform an operation on a specific job.
// This extends Authorize with job ownership checks.
//
// Authorization rules:
//   - Admins can access any job
//   - Users can only access jobs they own
//   - Viewers can read any job (but can't modify)
//
// Returns nil if authorized, or ErrUnauthorized if not.
func (a *Authorizer) AuthorizeForJob(identity *Identity, perm Permission, jobOwner string) error {
	// First check basic permission (role can perform this action at all)
	if err := a.Authorize(identity, perm); err != nil {
		return err
	}

	// Admin can access any job
	if identity.Role == RoleAdmin {
		return nil
	}

	// Users can only access their own jobs
	if identity.Role == RoleUser && identity.Username != jobOwner {
		return fmt.Errorf("%w: can only access own jobs", ErrUnauthorized)
	}

	// Viewers can see all jobs (read-only permissions already checked above)
	return nil
}

// CanAccessAllJobs returns true if the identity can see jobs from all users.
// This is used to determine whether to filter the job list by owner.
func (a *Authorizer) CanAccessAllJobs(identity *Identity) bool {
	return identity.Role == RoleAdmin || identity.Role == RoleViewer
}

// TLSConfig holds the paths to certificates and keys for TLS configuration.
type TLSConfig struct {
	CertFile   string // Path to the certificate file (PEM format)
	KeyFile    string // Path to the private key file (PEM format)
	CAFile     string // Path to the CA certificate file (PEM format)
	ServerName string // Expected server name (for client certificate verification)
}

// LoadServerTLSConfig creates a TLS configuration for the server with mTLS enabled.
//
// Security features:
//   - TLS 1.3 only (strongest available)
//   - Requires client certificate (mTLS)
//   - Verifies client certificate against the CA
//   - Uses only strong cipher suites (Go automatically selects for TLS 1.3):
//   - TLS_AES_256_GCM_SHA384
//   - TLS_CHACHA20_POLY1305_SHA256
//   - TLS_AES_128_GCM_SHA256
func LoadServerTLSConfig(cfg *TLSConfig) (*tls.Config, error) {
	// Load server certificate and private key
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading server certificate: %w", err)
	}

	// Load CA certificate for client verification
	caCert, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("reading CA certificate: %w", err)
	}

	// Create a certificate pool with the CA certificate
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caCert) {
		return nil, fmt.Errorf("failed to parse CA certificate")
	}

	return &tls.Config{
		// Server presents this certificate to clients
		Certificates: []tls.Certificate{cert},

		// CA pool for verifying client certificates
		ClientCAs: caPool,

		// Require and verify client certificate (mTLS)
		ClientAuth: tls.RequireAndVerifyClientCert,

		// TLS 1.3 only - provides the strongest security
		// TLS 1.3 has improved handshake, mandatory forward secrecy,
		// and removes weak algorithms
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,

		// Note: In TLS 1.3, cipher suites are automatically selected by Go
		// and only include strong, authenticated encryption ciphers

		// Prefer server cipher suite order (gives us control over cipher preference)
		PreferServerCipherSuites: true,
	}, nil
}

// LoadClientTLSConfig creates a TLS configuration for the client with mTLS enabled.
//
// Security features:
//   - TLS 1.3 only
//   - Presents client certificate to server
//   - Verifies server certificate against the CA
//   - Verifies server hostname matches certificate
func LoadClientTLSConfig(cfg *TLSConfig) (*tls.Config, error) {
	// Load client certificate and private key
	cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("loading client certificate: %w", err)
	}

	// Load CA certificate for server verification
	caCert, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("reading CA certificate: %w", err)
	}

	// Create a certificate pool with the CA certificate
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(caCert) {
		return nil, fmt.Errorf("failed to parse CA certificate")
	}

	return &tls.Config{
		// Client presents this certificate to server
		Certificates: []tls.Certificate{cert},

		// CA pool for verifying server certificate
		RootCAs: caPool,

		// Expected server name (for certificate verification)
		ServerName: cfg.ServerName,

		// TLS 1.3 only
		MinVersion: tls.VersionTLS13,
		MaxVersion: tls.VersionTLS13,
	}, nil
}
