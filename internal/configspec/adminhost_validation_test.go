package configspec

import (
	"strings"
	"testing"
)

func adminhostSpecYAML(adminHost string, domains []string) string {
	yaml := `project:
  name: app
gateway:
  rate_limit:
    enabled: false
`
	quote := func(values []string) []string {
		quoted := make([]string, len(values))
		for i, value := range values {
			quoted[i] = `"` + value + `"`
		}
		return quoted
	}
	if len(domains) > 0 {
		yaml += `  tls:
    mode: acme
    email: ops@example.com
    domains: [` + strings.Join(quote(domains), ", ") + `]
`
	}
	if adminHost != "" {
		yaml += `  admin_host: "` + adminHost + `"` + "\n"
	}
	return yaml
}

func TestValidateAdminHostFormat(t *testing.T) {
	tests := []struct {
		name      string
		adminHost string
		wantErr   bool
	}{
		{name: "localhost", adminHost: "localhost"},
		{name: "subdomain", adminHost: "mb-admin.localhost"},
		{name: "ipv4", adminHost: "127.0.0.1"},
		{name: "uppercase is canonicalized", adminHost: "MB-Admin.LOCALHOST"},
		{name: "empty means default", adminHost: ""},
		{name: "scheme", adminHost: "http://localhost", wantErr: true},
		{name: "path", adminHost: "localhost/admin", wantErr: true},
		{name: "port", adminHost: "localhost:8080", wantErr: true},
		{name: "wildcard alone", adminHost: "*", wantErr: true},
		{name: "wildcard subdomain", adminHost: "*.localhost", wantErr: true},
		{name: "leading dot", adminHost: ".localhost", wantErr: true},
		{name: "trailing dot", adminHost: "localhost.", wantErr: true},
		{name: "double dot", adminHost: "mb..localhost", wantErr: true},
		{name: "whitespace", adminHost: "mb admin.localhost", wantErr: true},
		{name: "leading hyphen label", adminHost: "-mb.localhost", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			spec, err := Parse([]byte(adminhostSpecYAML(tt.adminHost, nil)))

			// Assert
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Parse(admin_host=%q) accepted, want rejection", tt.adminHost)
				}
				if !strings.Contains(err.Error(), "gateway.admin_host") {
					t.Fatalf("Parse(admin_host=%q) error = %v, want gateway.admin_host violation", tt.adminHost, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(admin_host=%q) error = %v, want accepted", tt.adminHost, err)
			}
			if spec.Gateway.AdminHost != strings.ToLower(strings.TrimSpace(tt.adminHost)) {
				t.Fatalf("admin_host = %q, want lowercase trimmed %q", spec.Gateway.AdminHost, strings.ToLower(strings.TrimSpace(tt.adminHost)))
			}
		})
	}
}

func TestValidateAdminHostNotOverlappingDeliveryDomains(t *testing.T) {
	tests := []struct {
		name      string
		adminHost string
		domains   []string
		wantErr   bool
	}{
		{name: "disjoint", adminHost: "mb-admin.localhost", domains: []string{"app.example.com", "api.example.com"}},
		{name: "ipv4 disjoint", adminHost: "127.0.0.1", domains: []string{"app.example.com"}},
		{
			name:      "exact domain overlap",
			adminHost: "app.example.com",
			domains:   []string{"app.example.com", "api.example.com"},
			wantErr:   true,
		},
		{
			name:      "wildcard domain overlap",
			adminHost: "app.example.com",
			domains:   []string{"*.example.com"},
			wantErr:   true,
		},
		{
			name:      "apex below wildcard domain",
			adminHost: "a.example.com",
			domains:   []string{"*.example.com"},
			wantErr:   true,
		},
		{name: "apex not covered by wildcard", adminHost: "example.com", domains: []string{"*.example.com"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := Parse([]byte(adminhostSpecYAML(tt.adminHost, tt.domains)))

			// Assert
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Parse(admin_host=%q domains=%v) accepted, want overlap rejection", tt.adminHost, tt.domains)
				}
				if !strings.Contains(err.Error(), "gateway.admin_host") {
					t.Fatalf("Parse(admin_host=%q domains=%v) error = %v, want gateway.admin_host violation", tt.adminHost, tt.domains, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(admin_host=%q domains=%v) error = %v, want accepted", tt.adminHost, tt.domains, err)
			}
		})
	}
}
