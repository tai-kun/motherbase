package configspec

import (
	"fmt"
	"strings"
	"testing"
)

func runawayYAML(runtime, artifact, extra string) string {
	return fmt.Sprintf(`
project:
  name: app
workloads:
  api:
    runtime: %s
    artifact: %s
%s
`, runtime, artifact, extra)
}

func parseAndValidateRunaway(t *testing.T, yaml string) (*Spec, error) {
	t.Helper()
	// Act
	spec, err := Parse([]byte(yaml))
	if err != nil {
		return nil, err
	}
	errs := Validate(spec)
	if len(errs) != 0 {
		return nil, errs
	}
	return spec, nil
}

func TestIsolateRuntimeCPULimitAccepted(t *testing.T) {
	// REQ-06 / M1-14: js-isolate workload は resources.cpu を受理し、実行系へ伝播できること。
	// 契約: 検証が受理しない場合、CPU 上限つき設定 push がすべて拒否されガード閉鎖が不可能になる。
	// 本番コードが壊れたら（受理が取り消されたら）このテストは赤になる。
	yaml := runawayYAML("js-isolate", "./a.js", "    resources:\n      cpu: 500m\n")
	spec, err := parseAndValidateRunaway(t, yaml)
	if err != nil {
		t.Fatalf("js-isolate resources.cpu accepted contract violated: %v", err)
	}
	if got := spec.Workloads["api"].Resources.CPU; got != "500m" {
		t.Fatalf("parsed resources.cpu = %q, want retained 500m", got)
	}
}

func TestWasmIsolateCPULimitRemainsRejected(t *testing.T) {
	// wazero には CPU metering がなく enforce 不能なため、wasm-isolate の resources.cpu は
	// 黙って無制限にせず検証で拒否する（fail-closed）。
	yaml := runawayYAML("wasm-isolate", "./a.wasm", "    resources:\n      cpu: 500m\n")
	_, err := parseAndValidateRunaway(t, yaml)
	if err == nil {
		t.Fatalf("wasm-isolate resources.cpu must be rejected (no CPU metering), got acceptance")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "cpu") {
		t.Fatalf("rejection must mention cpu, got: %v", err)
	}
}

func TestIsolateWorkloadTimeoutMsAccepted(t *testing.T) {
	// REQ-06 / M1-14: per-request timeout を workload 設定可能にする。
	// 契約: timeout_ms は正の整数、上限 300000ms。既定（省略時）は 30000ms。
	// 検証が受理しなければ timeout を workload から設定できず固定 30s のまま。
	for _, timeout := range []string{"1000", "30000", "300000"} {
		yaml := runawayYAML("js-isolate", "./a.js", "    timeout_ms: "+timeout+"\n")
		if _, err := parseAndValidateRunaway(t, yaml); err != nil {
			t.Fatalf("timeout_ms %s must be accepted: %v", timeout, err)
		}
	}
	yaml := runawayYAML("js-isolate", "./a.js", "")
	if _, err := parseAndValidateRunaway(t, yaml); err != nil {
		t.Fatalf("absent timeout_ms must be accepted (default 30000): %v", err)
	}
}

func TestIsolateWorkloadTimeoutMsRejected(t *testing.T) {
	// 契約: 0 / 負数 / 上限超過は検証拒否（決定論的なガード値のみが実行系へ届く）。
	tests := []struct {
		name    string
		timeout string
	}{
		{"zero", "0"},
		{"negative", "-1000"},
		{"over max", "300001"},
		{"extreme", "9223372036854775807"},
	}
	for _, tt := range tests {
		yaml := runawayYAML("js-isolate", "./a.js", "    timeout_ms: "+tt.timeout+"\n")
		_, err := parseAndValidateRunaway(t, yaml)
		if err == nil {
			t.Fatalf("%s: timeout_ms %s must be rejected", tt.name, tt.timeout)
		}
		if !strings.Contains(err.Error(), "timeout_ms") {
			t.Fatalf("%s: rejection must reference timeout_ms, got: %v", tt.name, err)
		}
	}
}

func TestPodRuntimeResourcesRemainValid(t *testing.T) {
	// 既存契約: pod runtime の resources.cpu/memory は従来どおり受理。
	yaml := "project:\n  name: app\nworkloads:\n  api:\n    runtime: go-pod\n    artifact: ./a\n    resources:\n      cpu: 500m\n      memory: 512Mi\n"
	if _, err := parseAndValidateRunaway(t, yaml); err != nil {
		t.Fatalf("pod resources contract violated: %v", err)
	}
}
