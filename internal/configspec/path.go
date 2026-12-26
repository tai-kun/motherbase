package configspec

import (
	"net/url"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// CanonicalInvokePath decodes each escaped path segment once and returns the
// canonical decoded path. It rejects encoded or raw separators, control
// characters, empty segments, dot segments, and paths that are not clean.
func CanonicalInvokePath(escaped string) (string, bool) {
	if escaped == "" || !strings.HasPrefix(escaped, "/") {
		return "", false
	}
	if strings.Contains(escaped, "//") || strings.Contains(escaped, `\`) || hasControl(escaped) {
		return "", false
	}
	lower := strings.ToLower(escaped)
	if strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") || strings.Contains(lower, "%00") {
		return "", false
	}
	if escaped == "/" {
		return "/", true
	}
	rawSegments := strings.Split(escaped[1:], "/")
	segments := make([]string, len(rawSegments))
	for i, raw := range rawSegments {
		if raw == "" {
			return "", false
		}
		decoded, err := url.PathUnescape(raw)
		if err != nil || decoded == "" || decoded == "." || decoded == ".." {
			return "", false
		}
		if strings.ContainsAny(decoded, `/\`) || hasControl(decoded) {
			return "", false
		}
		segments[i] = decoded
	}
	decodedPath := "/" + strings.Join(segments, "/")
	if path.Clean(decodedPath) != decodedPath {
		return "", false
	}
	return decodedPath, true
}

// ValidInvokePattern reports whether pattern is a valid invoke path pattern.
// Patterns start with "/", contain literal segments or ":param" segments, and
// may end with a single "*" wildcard segment.
func ValidInvokePattern(pattern string) bool {
	if pattern == "" || !strings.HasPrefix(pattern, "/") || strings.Contains(pattern, `\`) || hasControl(pattern) {
		return false
	}
	if pattern == "/" {
		return true
	}
	if strings.Contains(pattern, "//") {
		return false
	}
	segments := strings.Split(pattern[1:], "/")
	for i, segment := range segments {
		if segment == "" {
			return false
		}
		if segment == "*" {
			return i == len(segments)-1
		}
		if strings.HasPrefix(segment, ":") {
			if !validInvokeParamName(segment[1:]) {
				return false
			}
			continue
		}
		if !validInvokeLiteralSegment(segment) {
			return false
		}
	}
	return true
}

// ValidInvokeMethod reports whether method is "*" or an uppercase ASCII HTTP
// method token.
func ValidInvokeMethod(method string) bool {
	if method == "*" {
		return true
	}
	if method == "" {
		return false
	}
	for i := 0; i < len(method); i++ {
		if method[i] < 'A' || method[i] > 'Z' {
			return false
		}
	}
	return true
}

func validInvokeParamName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

func validInvokeLiteralSegment(segment string) bool {
	if segment == "" || !utf8.ValidString(segment) {
		return false
	}
	for _, r := range segment {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			continue
		}
		switch r {
		case '-', '_', '~', '@':
			continue
		default:
			return false
		}
	}
	return true
}

func hasControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}
