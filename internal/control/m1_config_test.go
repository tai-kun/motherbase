package control

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	motherbasev1 "github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/store"
)

func TestPushConfigRejectsUnsupportedM1FeaturesWithoutRevisionIncrement(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	unsupported := `project:
  name: demo
databases:
  main:
    pitr: true
crdts:
  notes: {}
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    triggers:
      - type: queue
        queue: jobs
`
	before := env.getConfig()

	// Act
	_, err := env.push(env.admin, unsupported, nil, 0, false)

	// Assert
	requireConnectCode(t, err, connect.CodeInvalidArgument)
	after := env.getConfig()
	if after.GetRevision() != before.GetRevision() || after.GetYaml() != before.GetYaml() {
		t.Fatalf("rejected push changed config: before=%+v after=%+v", before, after)
	}
	diffResp, diffErr := env.admin.config.DiffConfig(context.Background(), connect.NewRequest(&motherbasev1.DiffConfigRequest{Yaml: unsupported}))
	if diffErr != nil {
		t.Fatalf("DiffConfig() error = %v", diffErr)
	}
	if diffResp.Msg.GetValid() || len(diffResp.Msg.GetErrors()) == 0 {
		t.Fatalf("DiffConfig(unsupported) = %+v, want invalid", diffResp.Msg)
	}

	// Act: next clean push works
	clean := `project:
  name: demo
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    triggers:
      - type: http
        route: /api/*
`
	pushResp, pushErr := env.push(env.admin, clean, nil, 0, false)

	// Assert
	if pushErr != nil {
		t.Fatalf("PushConfig(clean) error = %v", pushErr)
	}
	if !pushResp.GetChanged() || pushResp.GetConfig().GetRevision() != before.GetRevision()+1 {
		t.Fatalf("PushConfig(clean) = %+v", pushResp)
	}
}

func TestStoredLegacyConfigLoadsOnStartupAndMarksUnsupported(t *testing.T) {
	// Arrange
	seedDir := t.TempDir()
	const legacyYAML = `project:
  name: legacy
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
    extensions: [fts5]
    pitr: true
crdts:
  notes: {}
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
  legacy:
    runtime: js-isolate
    artifact: dist/legacy.js
    visibility: internal
    triggers:
      - type: queue
        queue: jobs
`
	legacySpec, err := configspec.ParseStored([]byte(legacyYAML))
	if err != nil {
		t.Fatalf("ParseStored(legacy) error = %v", err)
	}
	encoded, err := configspec.EncodeYAML(legacySpec)
	if err != nil {
		t.Fatalf("EncodeYAML(legacy) error = %v", err)
	}
	seededStore, err := store.Open(filepath.Join(seedDir, "control.db"))
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	if _, err := seededStore.SaveConfig(context.Background(), string(encoded), "legacy", sha256Hex(encoded)); err != nil {
		t.Fatalf("SaveConfig() error = %v", err)
	}
	if err := seededStore.Close(); err != nil {
		t.Fatalf("Close seeded store error = %v", err)
	}

	// Act: server starts with the legacy stored revision
	env := newTestEnv(t, func(o *Options) {
		o.DataDir = seedDir
	})
	env.setupAdmin()

	// Assert
	config := env.getConfig()
	if config.GetRevision() != 1 || !strings.Contains(config.GetYaml(), "pitr: true") {
		t.Fatalf("stored config = %+v", config)
	}
	workloads := env.listWorkloads()
	legacyStatus := workloads["legacy"]
	if legacyStatus == nil || legacyStatus.GetStatus() != "unsupported" ||
		!strings.Contains(legacyStatus.GetMessage(), "not supported in M1") {
		t.Fatalf("legacy workload status = %+v, want unsupported with M1 message", legacyStatus)
	}
	if apiStatus := workloads["api"]; apiStatus == nil || apiStatus.GetStatus() == "unsupported" {
		t.Fatalf("supported legacy workload status = %+v", apiStatus)
	}
	databaseResp, err := env.admin.sqlite.ListDatabases(context.Background(), connect.NewRequest(&motherbasev1.ListDatabasesRequest{}))
	if err != nil {
		t.Fatalf("ListDatabases() error = %v", err)
	}
	if len(databaseResp.Msg.GetDatabases()) != 1 {
		t.Fatalf("ListDatabases() = %+v", databaseResp.Msg.GetDatabases())
	}
	mainInfo := databaseResp.Msg.GetDatabases()[0]
	if mainInfo.GetPitr() || len(mainInfo.GetExtensions()) != 2 ||
		mainInfo.GetExtensions()[0] != "fts5" || mainInfo.GetExtensions()[1] != "sqlite-vec" {
		t.Fatalf("legacy database view = %+v, want unsupported fields hidden and default extensions", mainInfo)
	}

	// Act: next clean push works
	clean := `project:
  name: legacy
  env: prod
gateway:
  rate_limit:
    enabled: false
databases:
  main:
    type: sqlite
workloads:
  api:
    runtime: js-isolate
    artifact: dist/api.js
    visibility: public
`
	pushResp, err := env.push(env.admin, clean, nil, 0, false)
	if err != nil {
		t.Fatalf("PushConfig(clean) error = %v", err)
	}
	if pushResp.GetConfig().GetRevision() != 2 {
		t.Fatalf("clean push revision = %d, want 2", pushResp.GetConfig().GetRevision())
	}
	workloads = env.listWorkloads()
	if _, exists := workloads["legacy"]; exists {
		t.Fatalf("legacy workload still present after clean push: %+v", workloads)
	}
}

func TestDiffConfigRejectsProtectedDatabaseTransition(t *testing.T) {
	// Arrange
	env := newTestEnv(t)
	env.setupAdmin()
	base := `project:
  name: demo
databases:
  main:
    type: sqlite
    deletion_protection: true
`
	env.mustPush(base, nil)
	removed := `project:
  name: demo
`
	noProtection := `project:
  name: demo
databases:
  main:
    type: sqlite
    deletion_protection: false
`

	// Act / Assert removal
	resp, err := env.admin.config.DiffConfig(context.Background(), connect.NewRequest(&motherbasev1.DiffConfigRequest{Yaml: removed}))
	if err != nil {
		t.Fatalf("DiffConfig(removed) error = %v", err)
	}
	if resp.Msg.GetValid() || !strings.Contains(strings.Join(resp.Msg.GetErrors(), "\n"), "deletion protection") {
		t.Fatalf("DiffConfig(removed) = %+v, want deletion protection error", resp.Msg)
	}

	// Act / Assert disabling protection
	resp, err = env.admin.config.DiffConfig(context.Background(), connect.NewRequest(&motherbasev1.DiffConfigRequest{Yaml: noProtection}))
	if err != nil {
		t.Fatalf("DiffConfig(no protection) error = %v", err)
	}
	if resp.Msg.GetValid() || !strings.Contains(strings.Join(resp.Msg.GetErrors(), "\n"), "deletion protection") {
		t.Fatalf("DiffConfig(no protection) = %+v, want deletion protection error", resp.Msg)
	}
}
