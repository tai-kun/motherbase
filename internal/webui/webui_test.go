package webui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestNewHandlerNotBuilt(t *testing.T) {
	// Arrange
	handler := newHandler(fstest.MapFS{".gitkeep": &fstest.MapFile{}})
	req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	rec := httptest.NewRecorder()

	// Act
	handler.ServeHTTP(rec, req)

	// Assert
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if body := rec.Body.String(); body != "web UI is not built" {
		t.Fatalf("body = %q, want %q", body, "web UI is not built")
	}
}

func TestNewHandlerServesAssetsAndSPAFallback(t *testing.T) {
	// Arrange
	handler := newHandler(fstest.MapFS{
		"index.html":         &fstest.MapFile{Data: []byte("<html>index</html>")},
		"assets/app.js":      &fstest.MapFile{Data: []byte("console.log('app')")},
		"assets/nested/file": &fstest.MapFile{Data: []byte("nested")},
	})
	tests := []struct {
		name       string
		target     string
		wantStatus int
		wantBody   string
	}{
		{name: "root", target: "/", wantStatus: http.StatusOK, wantBody: "<html>index</html>"},
		{name: "asset", target: "/assets/app.js", wantStatus: http.StatusOK, wantBody: "console.log('app')"},
		{name: "spa fallback", target: "/workloads/example", wantStatus: http.StatusOK, wantBody: "<html>index</html>"},
		{name: "directory is not listed", target: "/assets/", wantStatus: http.StatusOK, wantBody: "<html>index</html>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, http.NoBody)
			rec := httptest.NewRecorder()

			// Act
			handler.ServeHTTP(rec, req)

			// Assert
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if body := rec.Body.String(); body != tt.wantBody {
				t.Fatalf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}

func TestNewHandlerRejectsUnsupportedMethod(t *testing.T) {
	// Arrange
	handler := newHandler(fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>index</html>")}})
	req := httptest.NewRequest(http.MethodPost, "/", http.NoBody)
	rec := httptest.NewRecorder()

	// Act
	handler.ServeHTTP(rec, req)

	// Assert
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
	if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", allow, "GET, HEAD")
	}
}

func TestHandlerUsesEmbeddedDist(t *testing.T) {
	// Arrange
	handler := Handler()
	req := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
	rec := httptest.NewRecorder()

	// Act
	handler.ServeHTTP(rec, req)

	// Assert
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), `id="root"`) {
		t.Fatalf("body = %q, want embedded dist index", rec.Body.String())
	}
}
