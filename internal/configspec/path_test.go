package configspec

import "testing"

func TestCanonicalInvokePath(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{name: "root", input: "/", want: "/", wantOK: true},
		{name: "literal", input: "/api/users", want: "/api/users", wantOK: true},
		{name: "encoded space", input: "/api/hello%20world", want: "/api/hello world", wantOK: true},
		{name: "encoded unicode", input: "/api/caf%C3%A9", want: "/api/café", wantOK: true},
		{name: "double encoded slash literal", input: "/api/%252f", want: "/api/%2f", wantOK: true},
		{name: "blank", input: "", wantOK: false},
		{name: "missing leading slash", input: "api/users", wantOK: false},
		{name: "double slash", input: "//api", wantOK: false},
		{name: "inner double slash", input: "/api//users", wantOK: false},
		{name: "trailing slash", input: "/api/", wantOK: false},
		{name: "dot segment", input: "/api/./users", wantOK: false},
		{name: "dotdot segment", input: "/api/../users", wantOK: false},
		{name: "encoded dot", input: "/api/%2e", wantOK: false},
		{name: "encoded dotdot", input: "/api/%2e%2e/users", wantOK: false},
		{name: "encoded slash upper", input: "/api%2Fusers", wantOK: false},
		{name: "encoded slash segment", input: "/api/%2fusers", wantOK: false},
		{name: "encoded backslash", input: "/api%5Cusers", wantOK: false},
		{name: "encoded null", input: "/api%00users", wantOK: false},
		{name: "raw backslash", input: `/api\users`, wantOK: false},
		{name: "raw newline", input: "/api/\nusers", wantOK: false},
		{name: "encoded newline", input: "/api/%0Ausers", wantOK: false},
		{name: "invalid escape", input: "/api/%zz", wantOK: false},
		{name: "plain empty segment suffix", input: "/api//", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, ok := CanonicalInvokePath(tt.input)

			// Assert
			if ok != tt.wantOK {
				t.Fatalf("CanonicalInvokePath(%q) ok = %v, want %v", tt.input, ok, tt.wantOK)
			}
			if got != tt.want {
				t.Fatalf("CanonicalInvokePath(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestValidInvokePattern(t *testing.T) {
	valid := []string{
		"/",
		"/api",
		"/api/users",
		"/api/:id",
		"/:id",
		"/api/:id/items",
		"/api/*",
		"/*",
		"/api/:id/*",
		"/v1/users_1-2~x",
		"/@me",
	}
	for _, pattern := range valid {
		t.Run("valid "+pattern, func(t *testing.T) {
			if !ValidInvokePattern(pattern) {
				t.Fatalf("ValidInvokePattern(%q) = false, want true", pattern)
			}
		})
	}

	invalid := []string{
		"",
		"api",
		"//api",
		"/api/",
		"/api//users",
		"/api/./users",
		"/api/../users",
		"/api/*/users",
		"/api*",
		"*",
		"/api/**",
		"/api/:id*",
		"/api/:",
		"/api/:bad-name",
		"/api/a.b",
		"/api/a[b]",
		"/api/a(b)",
		`/api/a\b`,
		"/api/%20",
		"/api/a?b",
		"/api/a+b",
		"/api/a$b",
		"/api/a|b",
		"/api/a^b",
		"/api/a{b}",
		"/api/a#b",
		"/api/\x00",
		"/api/a\nb",
	}
	for _, pattern := range invalid {
		t.Run("invalid "+pattern, func(t *testing.T) {
			if ValidInvokePattern(pattern) {
				t.Fatalf("ValidInvokePattern(%q) = true, want false", pattern)
			}
		})
	}
}

func TestValidInvokeMethod(t *testing.T) {
	for _, method := range []string{"*", "GET", "POST", "PATCH", "DELETE"} {
		if !ValidInvokeMethod(method) {
			t.Errorf("ValidInvokeMethod(%q) = false, want true", method)
		}
	}
	for _, method := range []string{"", "get", "P*ST", "G3T", " GET", "GET "} {
		if ValidInvokeMethod(method) {
			t.Errorf("ValidInvokeMethod(%q) = true, want false", method)
		}
	}
}
