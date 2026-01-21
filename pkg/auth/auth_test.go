// Package auth tests verify the authentication and authorization logic.
//
// These tests cover:
//   - Certificate CN parsing for different role formats
//   - Role-based permission checks
//   - Job ownership authorization
//   - Edge cases and error handling
//
// Note: These are unit tests that don't require actual TLS connections.
// The TLS configuration is tested separately in integration tests.
package auth

import (
	"testing"
)

// TestParseIdentity_Admin verifies that "admin@jobworker" CN is correctly
// parsed as an admin identity with full permissions.
func TestParseIdentity_Admin(t *testing.T) {
	identity, err := ParseIdentity("admin@jobworker")
	if err != nil {
		t.Fatalf("ParseIdentity failed: %v", err)
	}

	if identity.Role != RoleAdmin {
		t.Errorf("Expected role %s, got %s", RoleAdmin, identity.Role)
	}
	if identity.Username != "admin" {
		t.Errorf("Expected username 'admin', got '%s'", identity.Username)
	}
}

// TestParseIdentity_User verifies that "user-{name}@jobworker" CNs are
// correctly parsed with the User role and extracted username.
func TestParseIdentity_User(t *testing.T) {
	tests := []struct {
		cn       string
		username string
	}{
		{"user-alice@jobworker", "alice"},
		{"user-bob@jobworker", "bob"},
		{"user-test123@jobworker", "test123"},
	}

	for _, tt := range tests {
		t.Run(tt.cn, func(t *testing.T) {
			identity, err := ParseIdentity(tt.cn)
			if err != nil {
				t.Fatalf("ParseIdentity failed: %v", err)
			}

			if identity.Role != RoleUser {
				t.Errorf("Expected role %s, got %s", RoleUser, identity.Role)
			}
			if identity.Username != tt.username {
				t.Errorf("Expected username '%s', got '%s'", tt.username, identity.Username)
			}
		})
	}
}

// TestParseIdentity_Viewer verifies that "viewer@jobworker" CN is correctly
// parsed as a viewer identity with read-only permissions.
func TestParseIdentity_Viewer(t *testing.T) {
	identity, err := ParseIdentity("viewer@jobworker")
	if err != nil {
		t.Fatalf("ParseIdentity failed: %v", err)
	}

	if identity.Role != RoleViewer {
		t.Errorf("Expected role %s, got %s", RoleViewer, identity.Role)
	}
	if identity.Username != "viewer" {
		t.Errorf("Expected username 'viewer', got '%s'", identity.Username)
	}
}

// TestParseIdentity_Invalid verifies that malformed CNs return errors.
// This is important for security - we must reject invalid certificates.
func TestParseIdentity_Invalid(t *testing.T) {
	tests := []struct {
		name string
		cn   string
	}{
		{"empty", ""},                        // Empty CN
		{"no suffix", "admin"},               // Missing @jobworker suffix
		{"wrong suffix", "admin@other"},      // Wrong domain suffix
		{"unknown role", "unknown@jobworker"}, // Unrecognized role prefix
		{"empty user", "user-@jobworker"},    // User prefix but no username
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseIdentity(tt.cn)
			if err == nil {
				t.Errorf("Expected error for CN '%s', got nil", tt.cn)
			}
		})
	}
}

// TestAuthorizer_Authorize_Admin verifies that admin role has all permissions.
// Admins are the superusers of the system.
func TestAuthorizer_Authorize_Admin(t *testing.T) {
	auth := NewAuthorizer()
	identity := &Identity{Role: RoleAdmin, Username: "admin"}

	// Admin should have ALL permissions
	perms := []Permission{PermStart, PermStop, PermStatus, PermStreamOutput, PermList}
	for _, perm := range perms {
		if err := auth.Authorize(identity, perm); err != nil {
			t.Errorf("Admin should have permission %s, got error: %v", perm, err)
		}
	}
}

// TestAuthorizer_Authorize_User verifies that user role has base permissions.
// Note: Job ownership is checked separately in AuthorizeForJob.
func TestAuthorizer_Authorize_User(t *testing.T) {
	auth := NewAuthorizer()
	identity := &Identity{Role: RoleUser, Username: "alice"}

	// User has permission to perform all actions (ownership check is separate)
	perms := []Permission{PermStart, PermStop, PermStatus, PermStreamOutput, PermList}
	for _, perm := range perms {
		if err := auth.Authorize(identity, perm); err != nil {
			t.Errorf("User should have permission %s, got error: %v", perm, err)
		}
	}
}

// TestAuthorizer_Authorize_Viewer verifies that viewer role is read-only.
// Viewers can see everything but cannot make changes.
func TestAuthorizer_Authorize_Viewer(t *testing.T) {
	auth := NewAuthorizer()
	identity := &Identity{Role: RoleViewer, Username: "viewer"}

	// Viewer should have read-only permissions
	allowedPerms := []Permission{PermStatus, PermStreamOutput, PermList}
	for _, perm := range allowedPerms {
		if err := auth.Authorize(identity, perm); err != nil {
			t.Errorf("Viewer should have permission %s, got error: %v", perm, err)
		}
	}

	// Viewer should NOT have write permissions (start/stop)
	deniedPerms := []Permission{PermStart, PermStop}
	for _, perm := range deniedPerms {
		if err := auth.Authorize(identity, perm); err == nil {
			t.Errorf("Viewer should NOT have permission %s", perm)
		}
	}
}

// TestAuthorizer_AuthorizeForJob_Admin verifies that admins can access any job.
// This is a key security test - admins bypass ownership checks.
func TestAuthorizer_AuthorizeForJob_Admin(t *testing.T) {
	auth := NewAuthorizer()
	adminIdentity := &Identity{Role: RoleAdmin, Username: "admin"}

	// Admin can access jobs owned by anyone (including empty owner)
	jobs := []string{"alice", "bob", "admin", ""}
	for _, owner := range jobs {
		if err := auth.AuthorizeForJob(adminIdentity, PermStatus, owner); err != nil {
			t.Errorf("Admin should access job owned by '%s', got error: %v", owner, err)
		}
	}
}

// TestAuthorizer_AuthorizeForJob_User verifies user job ownership checks.
// Users can only access their own jobs - this is critical for security.
func TestAuthorizer_AuthorizeForJob_User(t *testing.T) {
	auth := NewAuthorizer()
	aliceIdentity := &Identity{Role: RoleUser, Username: "alice"}

	// Alice can access her own jobs
	if err := auth.AuthorizeForJob(aliceIdentity, PermStatus, "alice"); err != nil {
		t.Errorf("User should access own job: %v", err)
	}

	// Alice CANNOT access Bob's jobs - this is a security boundary
	if err := auth.AuthorizeForJob(aliceIdentity, PermStatus, "bob"); err == nil {
		t.Error("User should NOT access other user's job")
	}
}

// TestAuthorizer_AuthorizeForJob_Viewer verifies viewer access to jobs.
// Viewers can read any job but cannot modify them.
func TestAuthorizer_AuthorizeForJob_Viewer(t *testing.T) {
	auth := NewAuthorizer()
	viewerIdentity := &Identity{Role: RoleViewer, Username: "viewer"}

	// Viewer can read any job (regardless of owner)
	if err := auth.AuthorizeForJob(viewerIdentity, PermStatus, "alice"); err != nil {
		t.Errorf("Viewer should read any job: %v", err)
	}

	// But viewer cannot stop jobs (permission denied at Authorize level)
	if err := auth.AuthorizeForJob(viewerIdentity, PermStop, "alice"); err == nil {
		t.Error("Viewer should NOT stop jobs")
	}
}

// TestAuthorizer_CanAccessAllJobs verifies the list filtering logic.
// This determines whether to show all jobs or filter by owner.
func TestAuthorizer_CanAccessAllJobs(t *testing.T) {
	auth := NewAuthorizer()

	tests := []struct {
		identity *Identity
		expected bool
	}{
		{&Identity{Role: RoleAdmin}, true},  // Admins see all
		{&Identity{Role: RoleViewer}, true}, // Viewers see all
		{&Identity{Role: RoleUser}, false},  // Users only see their own
	}

	for _, tt := range tests {
		result := auth.CanAccessAllJobs(tt.identity)
		if result != tt.expected {
			t.Errorf("CanAccessAllJobs for %s: got %v, expected %v",
				tt.identity.Role, result, tt.expected)
		}
	}
}
