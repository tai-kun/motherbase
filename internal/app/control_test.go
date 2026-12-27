package app

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func getenvMap(values map[string]string) func(string) string {
	return func(key string) string {
		return values[key]
	}
}

func TestParseControlOptionsDefaultsAndSecretFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	opts, err := ParseControlOptions([]string{"--data-dir", dir}, getenvMap(nil))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions() error = %v", err)
	}
	if opts.DataDir != dir || opts.Listen != ":8080" ||
		opts.ControlURL != "http://127.0.0.1:8080" ||
		opts.PublicURL != "http://localhost:8080" ||
		opts.IsolateRunnerURL != "http://127.0.0.1:8082" ||
		opts.Namespace != "motherbase" || opts.Image != "motherbase:dev" ||
		opts.Kubeconfig != "" || opts.SecureCookies {
		t.Fatalf("ParseControlOptions() = %+v", opts)
	}
	if opts.InternalSecret == "" || opts.BootstrapToken == "" || opts.InternalSecret == opts.BootstrapToken {
		t.Fatalf("secrets not generated distinctly: %+v", opts)
	}
	if !opts.internalSecretFromFile || !opts.bootstrapTokenFromFile {
		t.Fatalf("secret source flags = %v, %v", opts.internalSecretFromFile, opts.bootstrapTokenFromFile)
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat data dir: %v", err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("data dir mode = %o, want 700", dirInfo.Mode().Perm())
	}
	for name, want := range map[string]string{
		"internal-secret": opts.InternalSecret,
		"bootstrap-token": opts.BootstrapToken,
	} {
		path := filepath.Join(dir, name)
		info, statErr := os.Stat(path)
		if statErr != nil {
			t.Fatalf("stat %s: %v", name, statErr)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", name, info.Mode().Perm())
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			t.Fatalf("read %s: %v", name, readErr)
		}
		if string(data) != want {
			t.Fatalf("%s content = %q, want %q", name, data, want)
		}
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(string(data))
		if decodeErr != nil || len(decoded) != 32 {
			t.Fatalf("%s payload = %d bytes, err = %v", name, len(decoded), decodeErr)
		}
	}
	if err := os.Chmod(filepath.Join(dir, "internal-secret"), 0o644); err != nil {
		t.Fatalf("chmod internal-secret: %v", err)
	}

	// Act
	reused, err := ParseControlOptions([]string{"--data-dir", dir}, getenvMap(nil))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions() reuse error = %v", err)
	}
	if reused.InternalSecret != opts.InternalSecret || reused.BootstrapToken != opts.BootstrapToken {
		t.Fatalf("secrets not reused: first=%+v second=%+v", opts, reused)
	}
	if !reused.internalSecretFromFile || !reused.bootstrapTokenFromFile {
		t.Fatalf("reused secret source flags = %v, %v", reused.internalSecretFromFile, reused.bootstrapTokenFromFile)
	}
	info, err := os.Stat(filepath.Join(dir, "internal-secret"))
	if err != nil {
		t.Fatalf("stat internal-secret: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("reused internal-secret mode = %o, want 600", info.Mode().Perm())
	}
}

func assertNoSecretTemps(t *testing.T, dataDir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dataDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("ReadDir(%s) error = %v", dataDir, err)
	}
	prefix := "." + name + ".tmp-"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			t.Fatalf("leftover secret temp file %q", entry.Name())
		}
	}
}

func TestLoadOrCreateSecretFileDurabilityAndValidation(t *testing.T) {
	dir := t.TempDir()
	first, err := loadOrCreateSecretFile(dir, internalSecretFile)
	if err != nil {
		t.Fatalf("loadOrCreateSecretFile() error = %v", err)
	}
	if len(first) != base64.RawURLEncoding.EncodedLen(secretSize) {
		t.Fatalf("secret length = %d, want %d", len(first), base64.RawURLEncoding.EncodedLen(secretSize))
	}
	path := filepath.Join(dir, internalSecretFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat secret file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode = %o, want 600", info.Mode().Perm())
	}
	staleTemp := filepath.Join(dir, "."+internalSecretFile+".tmp-stale")
	if err := os.WriteFile(staleTemp, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := loadOrCreateSecretFile(dir, internalSecretFile)
	if err != nil {
		t.Fatalf("loadOrCreateSecretFile() reuse error = %v", err)
	}
	if second != first {
		t.Fatalf("secret changed on reuse: %q != %q", second, first)
	}
	if _, err := os.Stat(staleTemp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale temp not cleaned: %v", err)
	}

	for _, tc := range []struct {
		name    string
		content string
		wantErr string
	}{
		{name: "empty", content: "", wantErr: "empty"},
		{name: "whitespace", content: " \n\t", wantErr: "empty"},
		{name: "partial", content: "abc", wantErr: "invalid or truncated"},
		{name: "whitespace inside", content: first[:10] + " " + first[10:], wantErr: "contains whitespace"},
		{name: "invalid encoding", content: strings.Repeat("!", 43), wantErr: "invalid or truncated"},
	} {
		t.Run("reject "+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, internalSecretFile)
			if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadOrCreateSecretFile(dir, internalSecretFile); err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("loadOrCreateSecretFile(%s) error = %v, want %q", tc.name, err, tc.wantErr)
			}
		})
	}
	assertNoSecretTemps(t, dir, internalSecretFile)
}

func TestLoadOrCreateSecretFileFailureInjection(t *testing.T) {
	t.Run("file sync failure", func(t *testing.T) {
		dir := t.TempDir()
		ops := prodSecretFileOps()
		ops.syncFile = func(*os.File) error { return errors.New("sync boom") }
		if _, err := loadOrCreateSecretFileWith(dir, internalSecretFile, ops); err == nil || !strings.Contains(err.Error(), "sync secret file") {
			t.Fatalf("loadOrCreateSecretFileWith() error = %v, want sync failure", err)
		}
		if _, err := os.Stat(filepath.Join(dir, internalSecretFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("secret file exists after sync failure: %v", err)
		}
		assertNoSecretTemps(t, dir, internalSecretFile)
	})

	t.Run("link failure", func(t *testing.T) {
		dir := t.TempDir()
		ops := prodSecretFileOps()
		ops.link = func(string, string) error { return errors.New("link boom") }
		if _, err := loadOrCreateSecretFileWith(dir, internalSecretFile, ops); err == nil || !strings.Contains(err.Error(), "commit secret file") {
			t.Fatalf("loadOrCreateSecretFileWith() error = %v, want link failure", err)
		}
		if _, err := os.Stat(filepath.Join(dir, internalSecretFile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("secret file exists after link failure: %v", err)
		}
		assertNoSecretTemps(t, dir, internalSecretFile)
	})

	t.Run("link existing race", func(t *testing.T) {
		dir := t.TempDir()
		existing, err := randomToken()
		if err != nil {
			t.Fatal(err)
		}
		ops := prodSecretFileOps()
		ops.link = func(_, newPath string) error {
			if err := os.WriteFile(newPath, []byte(existing), 0o600); err != nil {
				return err
			}
			return os.ErrExist
		}
		value, err := loadOrCreateSecretFileWith(dir, internalSecretFile, ops)
		if err != nil {
			t.Fatalf("loadOrCreateSecretFileWith() race error = %v", err)
		}
		if value != existing {
			t.Fatalf("loadOrCreateSecretFileWith() race value = %q, want existing %q", value, existing)
		}
		assertNoSecretTemps(t, dir, internalSecretFile)
	})

	t.Run("directory sync failure", func(t *testing.T) {
		dir := t.TempDir()
		ops := prodSecretFileOps()
		ops.syncDir = func(string) error { return errors.New("dir sync boom") }
		if _, err := loadOrCreateSecretFileWith(dir, internalSecretFile, ops); err == nil || !strings.Contains(err.Error(), "sync secret directory") {
			t.Fatalf("loadOrCreateSecretFileWith() error = %v, want dir sync failure", err)
		}
		data, err := os.ReadFile(filepath.Join(dir, internalSecretFile))
		if err != nil {
			t.Fatalf("read committed secret file: %v", err)
		}
		decoded, decodeErr := base64.RawURLEncoding.DecodeString(string(data))
		if decodeErr != nil || len(decoded) != secretSize {
			t.Fatalf("committed secret invalid: len=%d err=%v", len(decoded), decodeErr)
		}
		assertNoSecretTemps(t, dir, internalSecretFile)
	})
}

func TestParseControlOptionsEnvAndFlagPrecedence(t *testing.T) {
	// Arrange
	env := map[string]string{
		"MOTHERBASE_DATA_DIR":           t.TempDir(),
		"MOTHERBASE_LISTEN":             "127.0.0.1:9123",
		"MOTHERBASE_CONTROL_URL":        "http://control.internal:8080/",
		"MOTHERBASE_PUBLIC_URL":         "https://api.example.com",
		"MOTHERBASE_ISOLATE_RUNNER_URL": "http://runner.internal:8082",
		"MOTHERBASE_NAMESPACE":          "env-ns",
		"MOTHERBASE_IMAGE":              "env-image:1",
		"MOTHERBASE_KUBECONFIG":         "/env/kube",
		"KUBECONFIG":                    "/fallback/kube",
		"MOTHERBASE_SECURE_COOKIES":     "false",
		"MOTHERBASE_INTERNAL_SECRET":    "env-internal-secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN":    "env-bootstrap-token",
	}

	// Act
	fromEnv, err := ParseControlOptions(nil, getenvMap(env))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions(env) error = %v", err)
	}
	if fromEnv.DataDir != env["MOTHERBASE_DATA_DIR"] ||
		fromEnv.Listen != "127.0.0.1:9123" ||
		fromEnv.ControlURL != "http://control.internal:8080" ||
		fromEnv.PublicURL != "https://api.example.com" ||
		fromEnv.IsolateRunnerURL != "http://runner.internal:8082" ||
		fromEnv.Namespace != "env-ns" ||
		fromEnv.Image != "env-image:1" ||
		fromEnv.Kubeconfig != "/env/kube" ||
		!fromEnv.SecureCookies ||
		fromEnv.InternalSecret != "env-internal-secret" ||
		fromEnv.BootstrapToken != "env-bootstrap-token" ||
		fromEnv.internalSecretFromFile || fromEnv.bootstrapTokenFromFile {
		t.Fatalf("ParseControlOptions(env) = %+v", fromEnv)
	}
	if _, statErr := os.Stat(filepath.Join(env["MOTHERBASE_DATA_DIR"], "internal-secret")); !os.IsNotExist(statErr) {
		t.Fatalf("env secret should not create file: %v", statErr)
	}

	flagDir := t.TempDir()
	flagEnv := map[string]string{
		"MOTHERBASE_SECURE_COOKIES":  "true",
		"MOTHERBASE_INTERNAL_SECRET": "env-internal-secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "env-bootstrap-token",
		"KUBECONFIG":                 "/fallback/kube",
	}
	flagArgs := []string{
		"--data-dir", flagDir,
		"--listen", "127.0.0.1:9456",
		"--control-url", "http://flag-control:8080",
		"--public-url", "http://flag-public:8080",
		"--isolate-runner-url", "http://flag-runner:8082",
		"--namespace", "flag-ns",
		"--image", "flag-image:2",
		"--kubeconfig", "/flag/kube",
		"--secure-cookies=false",
	}

	// Act
	fromFlags, err := ParseControlOptions(flagArgs, getenvMap(flagEnv))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions(flags) error = %v", err)
	}
	if fromFlags.DataDir != flagDir ||
		fromFlags.Listen != "127.0.0.1:9456" ||
		fromFlags.ControlURL != "http://flag-control:8080" ||
		fromFlags.PublicURL != "http://flag-public:8080" ||
		fromFlags.IsolateRunnerURL != "http://flag-runner:8082" ||
		fromFlags.Namespace != "flag-ns" ||
		fromFlags.Image != "flag-image:2" ||
		fromFlags.Kubeconfig != "/flag/kube" ||
		fromFlags.SecureCookies {
		t.Fatalf("ParseControlOptions(flags) = %+v", fromFlags)
	}

	// Act
	fallback, err := ParseControlOptions([]string{"--data-dir", flagDir}, getenvMap(map[string]string{
		"KUBECONFIG":                 "/fallback/kube",
		"MOTHERBASE_INTERNAL_SECRET": "secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
	}))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions(KUBECONFIG) error = %v", err)
	}
	if fallback.Kubeconfig != "/fallback/kube" {
		t.Fatalf("Kubeconfig fallback = %q", fallback.Kubeconfig)
	}

	// Act
	autoSecure, err := ParseControlOptions([]string{
		"--data-dir", flagDir,
		"--public-url", "https://secure.example.com",
		"--secure-cookies=false",
	}, getenvMap(map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "secret",
		"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
	}))

	// Assert
	if err != nil {
		t.Fatalf("ParseControlOptions(https) error = %v", err)
	}
	if !autoSecure.SecureCookies {
		t.Fatalf("SecureCookies = false for https public URL")
	}
}

func TestParseControlOptionsDerivedURLs(t *testing.T) {
	tests := []struct {
		name              string
		args              []string
		env               map[string]string
		wantControlURL    string
		wantPublicURL     string
		wantIsolateRunURL string
		wantSecureCookies bool
	}{
		{
			name:              "local default",
			wantControlURL:    "http://127.0.0.1:8080",
			wantPublicURL:     "http://localhost:8080",
			wantIsolateRunURL: "http://127.0.0.1:8082",
		},
		{
			name:              "local custom port",
			args:              []string{"--listen", "0.0.0.0:9090"},
			wantControlURL:    "http://127.0.0.1:9090",
			wantPublicURL:     "http://localhost:9090",
			wantIsolateRunURL: "http://127.0.0.1:8082",
		},
		{
			name:              "local port zero falls back",
			args:              []string{"--listen", ":0"},
			wantControlURL:    "http://127.0.0.1:8080",
			wantPublicURL:     "http://localhost:8080",
			wantIsolateRunURL: "http://127.0.0.1:8082",
		},
		{
			name:              "in cluster",
			env:               map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"},
			wantControlURL:    "https://motherbase-control",
			wantPublicURL:     "https://motherbase-control",
			wantIsolateRunURL: "http://motherbase-isolate-runner:8082",
			wantSecureCookies: true,
		},
		{
			name:              "in cluster explicit control url",
			args:              []string{"--control-url", "http://custom-control:9000"},
			env:               map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"},
			wantControlURL:    "http://custom-control:9000",
			wantPublicURL:     "http://custom-control:9000",
			wantIsolateRunURL: "http://motherbase-isolate-runner:8082",
		},
		{
			name:              "local https public url",
			args:              []string{"--public-url", "https://api.example.com"},
			wantControlURL:    "http://127.0.0.1:8080",
			wantPublicURL:     "https://api.example.com",
			wantIsolateRunURL: "http://127.0.0.1:8082",
			wantSecureCookies: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			args := append([]string{"--data-dir", t.TempDir()}, tt.args...)
			env := map[string]string{
				"MOTHERBASE_INTERNAL_SECRET": "secret",
				"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
			}
			for key, value := range tt.env {
				env[key] = value
			}

			// Act
			opts, err := ParseControlOptions(args, getenvMap(env))

			// Assert
			if err != nil {
				t.Fatalf("ParseControlOptions() error = %v", err)
			}
			if opts.ControlURL != tt.wantControlURL ||
				opts.PublicURL != tt.wantPublicURL ||
				opts.IsolateRunnerURL != tt.wantIsolateRunURL ||
				opts.SecureCookies != tt.wantSecureCookies {
				t.Fatalf("ParseControlOptions() = %+v", opts)
			}
		})
	}
}

func TestParseControlOptionsErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
		env  map[string]string
	}{
		{name: "unknown flag", args: []string{"--bogus"}},
		{name: "unexpected argument", args: []string{"extra"}},
		{name: "empty data dir", args: []string{"--data-dir", ""}},
		{name: "empty listen", args: []string{"--listen", ""}},
		{name: "invalid secure cookies env", env: map[string]string{"MOTHERBASE_SECURE_COOKIES": "maybe"}},
		{name: "invalid control url env", env: map[string]string{"MOTHERBASE_CONTROL_URL": "ftp://example.com"}},
		{name: "invalid public url env", env: map[string]string{"MOTHERBASE_PUBLIC_URL": "not-a-url"}},
		{name: "invalid runner url env", env: map[string]string{"MOTHERBASE_ISOLATE_RUNNER_URL": "http://"}},
		{name: "query in url", args: []string{"--control-url", "http://example.com?x=1"}},
		{name: "fragment in url", args: []string{"--public-url", "http://example.com/#frag"}},
		{name: "invalid flag url", args: []string{"--isolate-runner-url", "ftp://runner"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			env := map[string]string{
				"MOTHERBASE_INTERNAL_SECRET": "secret",
				"MOTHERBASE_BOOTSTRAP_TOKEN": "token",
			}
			for key, value := range tt.env {
				env[key] = value
			}
			args := tt.args
			if tt.name != "empty data dir" && !strings.Contains(strings.Join(args, " "), "--data-dir") {
				args = append([]string{"--data-dir", t.TempDir()}, args...)
			}

			// Act
			_, err := ParseControlOptions(args, getenvMap(env))

			// Assert
			if err == nil {
				t.Fatalf("ParseControlOptions() expected error")
			}
		})
	}
}

func TestNewKubeClient(t *testing.T) {
	t.Run("absent config", func(t *testing.T) {
		// Act
		client, err := newKubeClient("", getenvMap(nil))

		// Assert
		if err != nil || client != nil {
			t.Fatalf("newKubeClient() = %v, %v, want nil, nil", client, err)
		}
	})

	t.Run("explicit kubeconfig", func(t *testing.T) {
		// Arrange
		path := filepath.Join(t.TempDir(), "kubeconfig")
		content := "apiVersion: v1\nkind: Config\nclusters:\n- name: test\n  cluster:\n    server: https://127.0.0.1:6443\ncontexts:\n- name: test\n  context:\n    cluster: test\n    user: test\ncurrent-context: test\nusers:\n- name: test\n  user:\n    token: dummy\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write kubeconfig: %v", err)
		}

		// Act
		client, err := newKubeClient(path, getenvMap(nil))

		// Assert
		if err != nil || client == nil {
			t.Fatalf("newKubeClient() = %v, %v, want client", client, err)
		}
	})

	t.Run("invalid kubeconfig path", func(t *testing.T) {
		// Act
		client, err := newKubeClient(filepath.Join(t.TempDir(), "missing"), getenvMap(nil))

		// Assert
		if err == nil || client != nil {
			t.Fatalf("newKubeClient() = %v, %v, want error", client, err)
		}
	})

	t.Run("invalid kubeconfig content", func(t *testing.T) {
		// Arrange
		path := filepath.Join(t.TempDir(), "kubeconfig")
		if err := os.WriteFile(path, []byte("not: [valid"), 0o600); err != nil {
			t.Fatalf("write kubeconfig: %v", err)
		}

		// Act
		client, err := newKubeClient(path, getenvMap(nil))

		// Assert
		if err == nil || client != nil {
			t.Fatalf("newKubeClient() = %v, %v, want error", client, err)
		}
	})

	t.Run("in cluster without token file", func(t *testing.T) {
		if _, err := os.Stat(inClusterServiceAccountFile); err == nil {
			t.Skip("service account token exists on this host")
		}
		// Act
		client, err := newKubeClient("", getenvMap(map[string]string{"KUBERNETES_SERVICE_HOST": "10.0.0.1"}))

		// Assert
		if err != nil || client != nil {
			t.Fatalf("newKubeClient() = %v, %v, want nil, nil", client, err)
		}
	})
}

func TestEnsureDataDir(t *testing.T) {
	t.Run("normal directory", func(t *testing.T) {
		// Arrange
		dir := filepath.Join(t.TempDir(), "data")

		// Act
		err := ensureDataDir(dir)

		// Assert
		if err != nil {
			t.Fatalf("ensureDataDir() error = %v", err)
		}
		info, statErr := os.Stat(dir)
		if statErr != nil {
			t.Fatalf("stat data dir: %v", statErr)
		}
		if info.Mode().Perm() != 0o700 {
			t.Fatalf("data dir mode = %o, want 700", info.Mode().Perm())
		}
	})

	t.Run("existing regular file rejected", func(t *testing.T) {
		// Arrange
		path := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		// Act
		err := ensureDataDir(path)

		// Assert
		if err == nil {
			t.Fatalf("ensureDataDir() expected error for regular file")
		}
	})

	for _, chmodErr := range []error{syscall.EPERM, syscall.EACCES, syscall.EROFS} {
		t.Run("chmod error accepted when writable "+chmodErr.Error(), func(t *testing.T) {
			// Arrange
			dir := filepath.Join(t.TempDir(), "data")
			ops := dataDirOps{
				chmod: func(path string, _ os.FileMode) error {
					return &os.PathError{Op: "chmod", Path: path, Err: chmodErr}
				},
				createTemp: createProbeFile,
			}

			// Act
			err := ensureDataDirWith(dir, ops)

			// Assert
			if err != nil {
				t.Fatalf("ensureDataDirWith() error = %v", err)
			}
			entries, readErr := os.ReadDir(dir)
			if readErr != nil {
				t.Fatalf("read data dir: %v", readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("probe file left behind: %v", entries)
			}
		})
	}

	t.Run("chmod error rejected when unwritable", func(t *testing.T) {
		// Arrange
		dir := filepath.Join(t.TempDir(), "data")
		ops := dataDirOps{
			chmod: func(path string, _ os.FileMode) error {
				return &os.PathError{Op: "chmod", Path: path, Err: syscall.EPERM}
			},
			createTemp: func(string) (*os.File, error) {
				return nil, &os.PathError{Op: "open", Path: dir, Err: syscall.EACCES}
			},
		}

		// Act
		err := ensureDataDirWith(dir, ops)

		// Assert
		if err == nil || !strings.Contains(err.Error(), "not writable") {
			t.Fatalf("ensureDataDirWith() error = %v, want not writable error", err)
		}
	})

	t.Run("non-permission chmod error rejected", func(t *testing.T) {
		// Arrange
		dir := filepath.Join(t.TempDir(), "data")
		ops := dataDirOps{
			chmod: func(string, os.FileMode) error {
				return syscall.EINVAL
			},
			createTemp: createProbeFile,
		}

		// Act
		err := ensureDataDirWith(dir, ops)

		// Assert
		if err == nil {
			t.Fatalf("ensureDataDirWith() expected error for non-permission chmod failure")
		}
	})
}

func TestRunControlCanceledContext(t *testing.T) {
	// Arrange
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	opts, err := ParseControlOptions([]string{
		"--data-dir", t.TempDir(),
		"--listen", "127.0.0.1:0",
		"--control-url", "http://127.0.0.1:18080",
		"--public-url", "http://localhost:18080",
	}, getenvMap(map[string]string{
		"MOTHERBASE_INTERNAL_SECRET": "internal-secret-0123456789abcdef", //gitleaks:allow test-only fake secret
		"MOTHERBASE_BOOTSTRAP_TOKEN": "bootstrap-token",
	}))
	if err != nil {
		t.Fatalf("ParseControlOptions() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err = RunControl(ctx, opts)

	// Assert
	if err != nil {
		t.Fatalf("RunControl() error = %v", err)
	}
}
