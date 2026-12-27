package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/alecthomas/kong"

	"github.com/tai-kun/motherbase/gen/go/motherbase/v1"
	"github.com/tai-kun/motherbase/gen/go/motherbase/v1/motherbasev1connect"
	"github.com/tai-kun/motherbase/internal/configspec"
	"github.com/tai-kun/motherbase/internal/install"
)

// Version is the mb build version, overridable at link time.
var Version = "dev"

const defaultAPIURL = "http://127.0.0.1:8080"

type options struct {
	stdin      io.Reader
	httpClient *http.Client
}

// CLI defines the mb command tree.
type CLI struct {
	APIURL string `name:"api-url" env:"MOTHERBASE_API_URL,MOTHERBASE_URL" default:"http://127.0.0.1:8080" help:"MotherBase API URL (env: MOTHERBASE_API_URL)."`

	Token     string       `name:"token" env:"MOTHERBASE_TOKEN" help:"API bearer token."`
	Schema    SchemaCmd    `cmd:"" name:"schema" help:"Print the configuration JSON Schema locally."`
	Diff      DiffCmd      `cmd:"" name:"diff" help:"Show configuration changes against the server."`
	Push      PushCmd      `cmd:"" name:"push" help:"Validate, upload artifacts, and push configuration."`
	Pull      PullCmd      `cmd:"" name:"pull" help:"Fetch the current configuration from the server."`
	Status    StatusCmd    `cmd:"" name:"status" help:"Show workload status."`
	Artifacts ArtifactsCmd `cmd:"" name:"artifacts" help:"Inspect uploaded artifacts."`
	Rollback  RollbackCmd  `cmd:"" name:"rollback" help:"Roll back a workload to a previous generation."`
	Secret    SecretCmd    `cmd:"" name:"secret" help:"Manage encrypted secrets."`
	Tokens    TokenCmd     `cmd:"" name:"token" help:"Manage API tokens."`
	Init      InitCmd      `cmd:"" name:"init" help:"Install MotherBase on k3d or k3s."`
	Version   VersionCmd   `cmd:"" name:"version" help:"Print the mb version."`
}

// SchemaCmd generates the configuration JSON Schema.
type SchemaCmd struct {
	Output string `short:"o" name:"output" help:"Write the schema to a file instead of stdout."`
}

// DiffCmd compares a local configuration with the server configuration.
type DiffCmd struct {
	File     string `short:"f" name:"file" default:"motherbase.yaml" help:"Configuration file."`
	ExitCode bool   `name:"exit-code" help:"Exit with code 1 when changes are found."`
}

// PushCmd pushes a configuration after validating and uploading artifacts.
type PushCmd struct {
	File                 string `short:"f" name:"file" default:"motherbase.yaml" help:"Configuration file."`
	Message              string `short:"m" name:"message" help:"Revision message."`
	NoArtifacts          bool   `name:"no-artifacts" help:"Skip artifact uploads."`
	BaseRevision         int64  `name:"base-revision" help:"Expected base revision for optimistic concurrency."`
	Force                bool   `name:"force" help:"Force the push on revision conflict only."`
	ForceDeleteProtected bool   `name:"force-delete-protected" help:"Allow removing or disabling deletion protection on protected databases."`
	DryRun               bool   `name:"dry-run" help:"Show the diff without uploading artifacts or pushing."`
}

// PullCmd fetches the current configuration.
type PullCmd struct {
	Output string `short:"o" name:"output" default:"motherbase.yaml" help:"Output file."`
	Stdout bool   `name:"stdout" help:"Print the configuration to stdout instead of writing a file."`
}

// StatusCmd lists workload status.
type StatusCmd struct {
	JSON bool `name:"json" help:"Output JSON instead of a table."`
}

// ArtifactsCmd groups artifact subcommands.
type ArtifactsCmd struct {
	List ArtifactsListCmd `cmd:"" name:"list" help:"List artifact generations for a workload."`
}

// ArtifactsListCmd lists artifacts for one workload.
type ArtifactsListCmd struct {
	Workload string `arg:"" name:"workload" help:"Workload name."`
}

// RollbackCmd rolls back a workload.
type RollbackCmd struct {
	Workload   string `arg:"" name:"workload" help:"Workload name."`
	Generation int64  `name:"generation" help:"Generation to activate; 0 selects the previous generation."`
}

// SecretCmd groups secret subcommands.
type SecretCmd struct {
	Set    SecretSetCmd    `cmd:"" name:"set" help:"Set a secret value."`
	List   SecretListCmd   `cmd:"" name:"list" help:"List secret metadata."`
	Remove SecretRemoveCmd `cmd:"" name:"remove" help:"Delete a secret."`
}

// SecretSetCmd sets a secret value from a flag or stdin.
type SecretSetCmd struct {
	Name  string  `arg:"" name:"name" help:"Secret name."`
	Value *string `name:"value" help:"Secret value."`
	Stdin bool    `name:"stdin" help:"Read the secret value from stdin."`
}

// SecretListCmd lists secrets.
type SecretListCmd struct{}

// SecretRemoveCmd deletes a secret.
type SecretRemoveCmd struct {
	Name string `arg:"" name:"name" help:"Secret name."`
}

// TokenCmd groups API token subcommands.
type TokenCmd struct {
	Create TokenCreateCmd `cmd:"" name:"create" help:"Create an API token."`
	List   TokenListCmd   `cmd:"" name:"list" help:"List API tokens."`
	Revoke TokenRevokeCmd `cmd:"" name:"revoke" help:"Revoke an API token."`
}

// TokenCreateCmd creates an API token and prints its secret once.
type TokenCreateCmd struct {
	Name               string `arg:"" name:"name" help:"Token name."`
	Role               string `name:"role" enum:"admin,operator,viewer" default:"viewer" help:"Token role."`
	BootstrapTokenFile string `name:"bootstrap-token-file" env:"MOTHERBASE_BOOTSTRAP_TOKEN_FILE" help:"File containing the bootstrap token for first-run setup."`
	AdminUsername      string `name:"admin-username" help:"Admin username for first-run setup."`
	AdminPassword      string `name:"admin-password" help:"Admin password for first-run setup (prefer --admin-password-env)."`
	AdminPasswordEnv   string `name:"admin-password-env" help:"Environment variable containing the admin password for first-run setup."`
}

// TokenListCmd lists API tokens.
type TokenListCmd struct{}

// TokenRevokeCmd revokes an API token.
type TokenRevokeCmd struct {
	ID string `arg:"" name:"id" help:"Token ID."`
}

// InitCmd installs MotherBase on k3d or k3s.
type InitCmd struct {
	Runtime         string   `name:"runtime" enum:"k3d,k3s" default:"k3d" help:"Target runtime."`
	Name            string   `name:"name" default:"motherbase" help:"k3d cluster name."`
	Namespace       string   `name:"namespace" default:"motherbase" help:"Kubernetes namespace."`
	Image           string   `name:"image" default:"motherbase:dev" help:"MotherBase container image."`
	Kubeconfig      string   `name:"kubeconfig" help:"Existing kubeconfig path."`
	BindAddress     string   `name:"bind-address" default:"127.0.0.1" help:"Host IP address for the k3d load balancer (default loopback; use 0.0.0.0 explicitly to expose all interfaces)."`
	HostPort        int      `name:"host-port" default:"0" help:"Host port for the k3d load balancer; 0 auto-selects a free loopback port."`
	TLSMode         string   `name:"tls-mode" enum:"off,custom,acme" default:"off" help:"Gateway TLS mode: off, custom, or acme."`
	TLSEmail        string   `name:"acme-email" help:"ACME account email (required when --tls-mode acme)."`
	TLSDomains      []string `name:"acme-domain" help:"ACME domain (repeatable; required when --tls-mode acme)."`
	TLSStorageDir   string   `name:"acme-storage-dir" help:"ACME certificate storage directory inside the data PVC."`
	DryRun          bool     `name:"dry-run" help:"Print rendered manifests without installing."`
	SkipImageImport bool     `name:"skip-image-import" help:"Skip importing the image into k3d."`
	InstallK3S      bool     `name:"install-k3s" help:"Install k3s when it is not present."`
}

// VersionCmd prints the mb version.
type VersionCmd struct{}

type exitSignal int

// Run executes the mb CLI with the given arguments and returns the exit code.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runWithOptions(ctx, args, stdout, stderr, options{})
}

func runWithOptions(ctx context.Context, args []string, stdout, stderr io.Writer, opts options) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if opts.stdin == nil {
		opts.stdin = os.Stdin
	}
	if opts.httpClient == nil {
		opts.httpClient = &http.Client{Timeout: 2 * time.Minute}
	}
	return runWithRecover(ctx, args, stdout, stderr, opts)
}

func runWithRecover(ctx context.Context, args []string, stdout, stderr io.Writer, opts options) (code int) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if signal, ok := recovered.(exitSignal); ok {
				code = int(signal)
				return
			}
			panic(recovered)
		}
	}()
	if len(args) == 0 {
		args = []string{"--help"}
	}
	var command CLI
	parser, err := kong.New(&command,
		kong.Name("mb"),
		kong.Description("MotherBase CLI"),
		kong.Writers(stdout, stderr),
		kong.Exit(func(code int) { panic(exitSignal(code)) }),
	)
	if err != nil {
		writeError(stderr, err)
		return 1
	}
	parsed, err := parser.Parse(args)
	if err != nil {
		writeError(stderr, err)
		return 1
	}
	if strings.TrimSpace(command.APIURL) == "" {
		for _, candidate := range []string{os.Getenv("MOTHERBASE_API_URL"), os.Getenv("MOTHERBASE_URL"), defaultAPIURL} {
			if value := strings.TrimSpace(candidate); value != "" {
				command.APIURL = value
				break
			}
		}
	}
	if parsed.Command() == "" {
		if err := parsed.PrintUsage(false); err != nil {
			writeError(stderr, err)
			return 1
		}
		return 0
	}
	if err := execute(ctx, &command, commandName(parsed.Command()), stdout, stderr, opts); err != nil {
		var exit silentExit
		if errors.As(err, &exit) {
			return exit.code
		}
		writeError(stderr, err)
		return 1
	}
	return 0
}

func commandName(command string) string {
	var parts []string
	for _, field := range strings.Fields(command) {
		if strings.HasPrefix(field, "<") || strings.HasPrefix(field, "[") {
			break
		}
		parts = append(parts, field)
	}
	return strings.Join(parts, " ")
}

func execute(ctx context.Context, cli *CLI, command string, stdout, stderr io.Writer, opts options) error {
	switch command {
	case "schema":
		return runSchema(cli.Schema, stdout)
	case "diff":
		return runDiff(ctx, cli, cli.Diff, stdout, stderr, opts)
	case "push":
		return runPush(ctx, cli, cli.Push, stdout, stderr, opts)
	case "pull":
		return runPull(ctx, cli, cli.Pull, stdout, stderr, opts)
	case "status":
		return runStatus(ctx, cli, cli.Status, stdout, opts)
	case "artifacts list":
		return runArtifactsList(ctx, cli, cli.Artifacts.List, stdout, opts)
	case "rollback":
		return runRollback(ctx, cli, cli.Rollback, stdout, opts)
	case "secret set":
		return runSecretSet(ctx, cli, cli.Secret.Set, stdout, opts)
	case "secret list":
		return runSecretList(ctx, cli, stdout, opts)
	case "secret remove":
		return runSecretRemove(ctx, cli, cli.Secret.Remove, stdout, opts)
	case "token create":
		return runTokenCreate(ctx, cli, &cli.Tokens.Create, stdout, stderr, opts)

	case "token list":
		return runTokenList(ctx, cli, stdout, opts)
	case "token revoke":
		return runTokenRevoke(ctx, cli, cli.Tokens.Revoke, stdout, opts)
	case "init":
		return runInit(ctx, &cli.Init, stdout, stderr)
	case "version":
		_, _ = fmt.Fprintf(stdout, "mb %s\n", Version)
		return nil
	default:
		return fmt.Errorf("unsupported command %q", command)
	}
}

func clientsFor(cli *CLI, opts options) (*apiClients, error) {
	return newAPIClients(cli.APIURL, cli.Token, opts.httpClient)
}

func runSchema(cmd SchemaCmd, stdout io.Writer) error {
	schema, err := configspec.GenerateSchema()
	if err != nil {
		return err
	}
	if cmd.Output == "" {
		_, err := stdout.Write(schema)
		return err
	}
	if err := writeFileAtomic(cmd.Output, schema, 0o644); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "wrote schema to %s\n", cmd.Output)
	return nil
}

func readConfigFile(path string) ([]byte, error) {
	//nolint:gosec // Configuration file paths are supplied by the user.
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read configuration %s: %w", path, err)
	}
	return data, nil
}

func printServerErrors(w io.Writer, errs []string) {
	if len(errs) == 0 {
		_, _ = fmt.Fprintln(w, "error: configuration is invalid")
		return
	}
	for _, line := range errs {
		_, _ = fmt.Fprintf(w, "error: %s\n", line)
	}
}

func diffWithServer(ctx context.Context, clients *apiClients, raw []byte, stdout, stderr io.Writer) (int, error) {
	response, err := clients.config.DiffConfig(ctx, connect.NewRequest(&motherbasev1.DiffConfigRequest{
		Yaml: string(raw),
	}))
	if err != nil {
		return 0, err
	}
	if !response.Msg.GetValid() || len(response.Msg.GetErrors()) > 0 {
		printServerErrors(stderr, response.Msg.GetErrors())
		return 0, silentExit{code: 1}
	}
	changes := printChangesAndDiff(stdout, response.Msg.GetChanges(), response.Msg.GetDiff())
	return changes, nil
}

func runDiff(ctx context.Context, cli *CLI, cmd DiffCmd, stdout, stderr io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	raw, err := readConfigFile(cmd.File)
	if err != nil {
		return err
	}
	changes, err := diffWithServer(ctx, clients, raw, stdout, stderr)
	if err != nil {
		return err
	}
	if cmd.ExitCode && changes > 0 {
		return silentExit{code: 1}
	}
	return nil
}

type pendingArtifact struct {
	workload  string
	filename  string
	mediaType string
	content   []byte
}

func collectArtifacts(spec *configspec.Spec, configPath string) ([]pendingArtifact, error) {
	names := make([]string, 0, len(spec.Workloads))
	for name := range spec.Workloads {
		names = append(names, name)
	}
	sort.Strings(names)
	baseDir := filepath.Dir(configPath)
	artifacts := make([]pendingArtifact, 0, len(names))
	for _, name := range names {
		workload := spec.Workloads[name]
		if workload.Runtime == "oci-pod" || workload.Artifact == "" {
			continue
		}
		artifactPath := workload.Artifact
		if !filepath.IsAbs(artifactPath) {
			artifactPath = filepath.Join(baseDir, artifactPath)
		}
		//nolint:gosec // Artifact paths are supplied by the user's configuration.
		content, err := os.ReadFile(artifactPath)
		if err != nil {
			return nil, fmt.Errorf("read artifact for workload %q (%s): %w", name, artifactPath, err)
		}
		filename := filepath.Base(artifactPath)
		artifacts = append(artifacts, pendingArtifact{
			workload:  name,
			filename:  filename,
			mediaType: mediaTypeFor(filename),
			content:   content,
		})
	}
	return artifacts, nil
}

func mediaTypeFor(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".js", ".mjs":
		return "text/javascript"
	case ".wasm":
		return "application/wasm"
	default:
		return "application/octet-stream"
	}
}

func runPush(ctx context.Context, cli *CLI, cmd PushCmd, stdout, stderr io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	raw, err := readConfigFile(cmd.File)
	if err != nil {
		return err
	}
	spec, err := configspec.Parse(raw)
	if err != nil {
		return err
	}
	if cmd.DryRun {
		_, err := diffWithServer(ctx, clients, raw, stdout, stderr)
		return err
	}
	digests := make(map[string]string)
	if !cmd.NoArtifacts {
		artifacts, err := collectArtifacts(spec, cmd.File)
		if err != nil {
			return err
		}
		for _, artifact := range artifacts {
			response, err := clients.artifact.UploadArtifact(ctx, connect.NewRequest(&motherbasev1.UploadArtifactRequest{
				Workload:  artifact.workload,
				Filename:  artifact.filename,
				Content:   artifact.content,
				MediaType: artifact.mediaType,
			}))
			if err != nil {
				return err
			}
			digest := response.Msg.GetArtifact().GetDigest()
			if digest == "" {
				return fmt.Errorf("artifact upload for workload %q returned no digest", artifact.workload)
			}
			digests[artifact.workload] = digest
			_, _ = fmt.Fprintf(stderr, "uploaded artifact %s (%s, %d bytes): %s\n", artifact.workload, artifact.filename, len(artifact.content), digest)
		}
	}
	response, err := clients.config.PushConfig(ctx, connect.NewRequest(&motherbasev1.PushConfigRequest{
		Yaml:                 string(raw),
		Message:              cmd.Message,
		ArtifactDigests:      digests,
		BaseRevision:         cmd.BaseRevision,
		Force:                cmd.Force,
		ForceDeleteProtected: cmd.ForceDeleteProtected,
	}))
	if err != nil {
		return err
	}
	revision := int64(0)
	if response.Msg.GetConfig() != nil {
		revision = response.Msg.GetConfig().GetRevision()
	}
	_, _ = fmt.Fprintf(stdout, "revision: %d\n", revision)
	_, _ = fmt.Fprintf(stdout, "changed: %t\n", response.Msg.GetChanged())
	if len(response.Msg.GetChanges()) > 0 || strings.TrimSpace(response.Msg.GetDiff()) != "" {
		printChangesAndDiff(stdout, response.Msg.GetChanges(), response.Msg.GetDiff())
	} else if !response.Msg.GetChanged() {
		_, _ = fmt.Fprintln(stdout, "no changes")
	}
	return nil
}

func runPull(ctx context.Context, cli *CLI, cmd PullCmd, stdout, stderr io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.config.GetConfig(ctx, connect.NewRequest(&motherbasev1.GetConfigRequest{}))
	if err != nil {
		return err
	}
	if response.Msg.GetConfig() == nil {
		return errors.New("server returned no configuration")
	}
	yamlText := response.Msg.GetConfig().GetYaml()
	if !strings.HasSuffix(yamlText, "\n") {
		yamlText += "\n"
	}
	if cmd.Stdout {
		_, err := io.WriteString(stdout, yamlText)
		return err
	}
	if err := writeFileAtomic(cmd.Output, []byte(yamlText), 0o644); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "saved configuration to %s\n", cmd.Output)
	return nil
}

func runStatus(ctx context.Context, cli *CLI, cmd StatusCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.workload.ListWorkloads(ctx, connect.NewRequest(&motherbasev1.ListWorkloadsRequest{}))
	if err != nil {
		return err
	}
	if cmd.JSON {
		data, err := json.MarshalIndent(response.Msg, "", "  ")
		if err != nil {
			return fmt.Errorf("encode JSON: %w", err)
		}
		_, _ = fmt.Fprintln(stdout, string(data))
		return nil
	}
	rows := make([][]string, 0, len(response.Msg.GetWorkloads()))
	for _, workload := range response.Msg.GetWorkloads() {
		rows = append(rows, []string{
			orDash(workload.GetName()),
			orDash(workload.GetRuntime()),
			orDash(workload.GetVisibility()),
			orDash(workload.GetStatus()),
			strconv.FormatInt(workload.GetActiveGeneration(), 10),
			shortDigest(workload.GetActiveDigest()),
			orDash(workload.GetEndpoint()),
			orDash(workload.GetMessage()),
		})
	}
	return writeTable(stdout,
		[]string{"NAME", "RUNTIME", "VISIBILITY", "STATUS", "GENERATION", "DIGEST", "ENDPOINT", "MESSAGE"},
		rows)
}

func runArtifactsList(ctx context.Context, cli *CLI, cmd ArtifactsListCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.artifact.ListArtifacts(ctx, connect.NewRequest(&motherbasev1.ListArtifactsRequest{
		Workload: cmd.Workload,
	}))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(response.Msg.GetArtifacts()))
	for _, artifact := range response.Msg.GetArtifacts() {
		rows = append(rows, []string{
			strconv.FormatInt(artifact.GetGeneration(), 10),
			orDash(artifact.GetDigest()),
			orDash(artifact.GetFilename()),
			strconv.FormatInt(artifact.GetSizeBytes(), 10),
			orDash(artifact.GetCreatedAt()),
			strconv.FormatBool(artifact.GetActive()),
		})
	}
	return writeTable(stdout,
		[]string{"GENERATION", "DIGEST", "FILENAME", "SIZE", "CREATED", "ACTIVE"},
		rows)
}

func runRollback(ctx context.Context, cli *CLI, cmd RollbackCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.workload.RollbackWorkload(ctx, connect.NewRequest(&motherbasev1.RollbackWorkloadRequest{
		Name:       cmd.Workload,
		Generation: cmd.Generation,
	}))
	if err != nil {
		return err
	}
	workload := response.Msg.GetWorkload()
	if workload == nil {
		return errors.New("server returned no workload after rollback")
	}
	name := workload.GetName()
	if name == "" {
		name = cmd.Workload
	}
	_, _ = fmt.Fprintf(stdout, "workload: %s\n", name)
	_, _ = fmt.Fprintf(stdout, "generation: %d\n", workload.GetActiveGeneration())
	_, _ = fmt.Fprintf(stdout, "digest: %s\n", orDash(workload.GetActiveDigest()))
	_, _ = fmt.Fprintf(stdout, "status: %s\n", orDash(workload.GetStatus()))
	if workload.GetMessage() != "" {
		_, _ = fmt.Fprintf(stdout, "message: %s\n", workload.GetMessage())
	}
	return nil
}

func runSecretSet(ctx context.Context, cli *CLI, cmd SecretSetCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	if cmd.Stdin && cmd.Value != nil {
		return errors.New("specify either --value or --stdin, not both")
	}
	if !cmd.Stdin && cmd.Value == nil {
		return errors.New("secret value is required: use --value or --stdin")
	}
	var value string
	if cmd.Stdin {
		data, err := io.ReadAll(opts.stdin)
		if err != nil {
			return fmt.Errorf("read secret value from stdin: %w", err)
		}
		value = string(data)
	} else {
		value = *cmd.Value
	}
	response, err := clients.secret.SetSecret(ctx, connect.NewRequest(&motherbasev1.SetSecretRequest{
		Name:  cmd.Name,
		Value: value,
	}))
	if err != nil {
		return err
	}
	metadata := response.Msg.GetSecret()
	if metadata == nil {
		return errors.New("server returned no secret metadata")
	}
	_, _ = fmt.Fprintf(stdout, "name: %s\n", metadata.GetName())
	_, _ = fmt.Fprintf(stdout, "generation: %d\n", metadata.GetGeneration())
	_, _ = fmt.Fprintf(stdout, "active_version: %d\n", metadata.GetActiveVersion())
	_, _ = fmt.Fprintf(stdout, "previous_version: %d\n", metadata.GetPreviousVersion())
	if metadata.GetUpdatedAt() != "" {
		_, _ = fmt.Fprintf(stdout, "updated_at: %s\n", metadata.GetUpdatedAt())
	}
	return nil
}

func runSecretList(ctx context.Context, cli *CLI, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.secret.ListSecrets(ctx, connect.NewRequest(&motherbasev1.ListSecretsRequest{}))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(response.Msg.GetSecrets()))
	for _, secret := range response.Msg.GetSecrets() {
		rows = append(rows, []string{
			orDash(secret.GetName()),
			strconv.Itoa(int(secret.GetActiveVersion())),
			strconv.Itoa(int(secret.GetPreviousVersion())),
			orDash(secret.GetUpdatedAt()),
		})
	}
	return writeTable(stdout, []string{"NAME", "ACTIVE", "PREVIOUS", "UPDATED"}, rows)
}

func runSecretRemove(ctx context.Context, cli *CLI, cmd SecretRemoveCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	if _, err := clients.secret.DeleteSecret(ctx, connect.NewRequest(&motherbasev1.DeleteSecretRequest{
		Name: cmd.Name,
	})); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "secret removed: %s\n", cmd.Name)
	return nil
}

func parseRole(role string) (motherbasev1.Role, error) {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "", "viewer":
		return motherbasev1.Role_ROLE_VIEWER, nil
	case "operator":
		return motherbasev1.Role_ROLE_OPERATOR, nil
	case "admin":
		return motherbasev1.Role_ROLE_ADMIN, nil
	default:
		return motherbasev1.Role_ROLE_UNSPECIFIED, fmt.Errorf("invalid role %q: must be admin, operator, or viewer", role)
	}
}

func roleLabel(role motherbasev1.Role) string {
	switch role {
	case motherbasev1.Role_ROLE_ADMIN:
		return "admin"
	case motherbasev1.Role_ROLE_OPERATOR:
		return "operator"
	case motherbasev1.Role_ROLE_VIEWER:
		return "viewer"
	default:
		return "unspecified"
	}
}

func resolveBootstrapToken(cmd *TokenCreateCmd) (token string, present bool, err error) {
	file := strings.TrimSpace(cmd.BootstrapTokenFile)
	if file == "" {
		file = strings.TrimSpace(os.Getenv("MOTHERBASE_BOOTSTRAP_TOKEN_FILE"))
	}
	if file != "" {
		//nolint:gosec // Bootstrap token file paths are supplied by the user.
		data, err := os.ReadFile(file)
		if err != nil {
			return "", true, fmt.Errorf("read bootstrap token file: %w", err)
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", true, errors.New("bootstrap token file is empty")
		}
		return token, true, nil
	}
	if token := strings.TrimSpace(os.Getenv("MOTHERBASE_BOOTSTRAP_TOKEN")); token != "" {
		return token, true, nil
	}
	return "", false, nil
}

func resolveAdminPassword(cmd *TokenCreateCmd) (string, error) {
	if strings.TrimSpace(cmd.AdminPassword) != "" && strings.TrimSpace(cmd.AdminPasswordEnv) != "" {
		return "", errors.New("specify either --admin-password or --admin-password-env, not both")
	}
	if envName := strings.TrimSpace(cmd.AdminPasswordEnv); envName != "" {
		password := os.Getenv(envName)
		if password == "" {
			return "", fmt.Errorf("environment variable %s is empty or not set", envName)
		}
		return password, nil
	}
	if cmd.AdminPassword != "" {
		return cmd.AdminPassword, nil
	}
	if password := os.Getenv("MOTHERBASE_ADMIN_PASSWORD"); password != "" {
		return password, nil
	}
	return "", errors.New("admin password is required: use --admin-password-env or --admin-password")
}

func bootstrapAuthClient(ctx context.Context, cli *CLI, cmd *TokenCreateCmd, opts options) (motherbasev1connect.AuthServiceClient, error) {
	token, present, err := resolveBootstrapToken(cmd)
	if err != nil {
		return nil, err
	}
	hasAdminFlags := strings.TrimSpace(cmd.AdminUsername) != "" || cmd.AdminPassword != "" || strings.TrimSpace(cmd.AdminPasswordEnv) != ""
	if !present {
		if hasAdminFlags {
			return nil, errors.New("bootstrap token is required: use --bootstrap-token-file, MOTHERBASE_BOOTSTRAP_TOKEN_FILE, or MOTHERBASE_BOOTSTRAP_TOKEN")
		}
		return nil, fmt.Errorf("%w; or use --bootstrap-token-file with --admin-username and --admin-password-env to create the first token", errEmptyToken)
	}
	username := strings.TrimSpace(cmd.AdminUsername)
	if username == "" {
		return nil, errors.New("admin username is required: use --admin-username")
	}
	password, err := resolveAdminPassword(cmd)
	if err != nil {
		return nil, err
	}
	authClient, baseURL, err := newAuthClient(cli.APIURL, opts.httpClient)
	if err != nil {
		return nil, err
	}
	setupResponse, err := authClient.SetupAdmin(ctx, connect.NewRequest(&motherbasev1.SetupAdminRequest{
		BootstrapToken: token,
		Username:       username,
		Password:       password,
	}))
	if err != nil {
		return nil, err
	}
	responseCookies := (&http.Response{Header: setupResponse.Header()}).Cookies()
	sessionParts := make([]string, 0, len(responseCookies))
	for _, cookie := range responseCookies {
		if cookie.Name == "" || cookie.Value == "" {
			continue
		}
		sessionParts = append(sessionParts, cookie.Name+"="+cookie.Value)
	}
	if len(sessionParts) == 0 {
		return nil, errors.New("setup did not return a session cookie")
	}
	sessionClient, _, err := newAuthClient(baseURL, opts.httpClient, connect.WithInterceptors(cookieHeaderInterceptor(strings.Join(sessionParts, "; "), originForURL(baseURL))))
	if err != nil {
		return nil, err
	}
	return sessionClient, nil
}

func runTokenCreate(ctx context.Context, cli *CLI, cmd *TokenCreateCmd, stdout, stderr io.Writer, opts options) error {
	role, err := parseRole(cmd.Role)
	if err != nil {
		return err
	}
	var authClient motherbasev1connect.AuthServiceClient
	if strings.TrimSpace(cli.Token) != "" {
		clients, err := clientsFor(cli, opts)
		if err != nil {
			return err
		}
		authClient = clients.auth
	} else {
		authClient, err = bootstrapAuthClient(ctx, cli, cmd, opts)
		if err != nil {
			return err
		}
	}
	response, err := authClient.CreateAPIToken(ctx, connect.NewRequest(&motherbasev1.CreateAPITokenRequest{
		Name: cmd.Name,
		Role: role,
	}))
	if err != nil {
		return err
	}
	id := ""
	name := cmd.Name
	displayRole := roleLabel(role)
	if token := response.Msg.GetToken(); token != nil {
		id = token.GetId()
		if token.GetName() != "" {
			name = token.GetName()
		}
		if token.GetRole() != motherbasev1.Role_ROLE_UNSPECIFIED {
			displayRole = roleLabel(token.GetRole())
		}
	}
	_, _ = fmt.Fprintf(stdout, "id: %s\n", id)
	_, _ = fmt.Fprintf(stdout, "name: %s\n", name)
	_, _ = fmt.Fprintf(stdout, "role: %s\n", displayRole)
	_, _ = fmt.Fprintf(stdout, "token: %s\n", response.Msg.GetSecret())
	_, _ = fmt.Fprintln(stderr, "warning: the token secret is shown only once and cannot be retrieved again")
	return nil
}

func runTokenList(ctx context.Context, cli *CLI, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	response, err := clients.auth.ListAPITokens(ctx, connect.NewRequest(&motherbasev1.ListAPITokensRequest{}))
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(response.Msg.GetTokens()))
	for _, token := range response.Msg.GetTokens() {
		rows = append(rows, []string{
			orDash(token.GetId()),
			orDash(token.GetName()),
			roleLabel(token.GetRole()),
			orDash(token.GetPrefix()),
			orDash(token.GetCreatedAt()),
			orDash(token.GetLastUsedAt()),
			orDash(token.GetRevokedAt()),
		})
	}
	return writeTable(stdout, []string{"ID", "NAME", "ROLE", "PREFIX", "CREATED", "LAST USED", "REVOKED"}, rows)
}

func runTokenRevoke(ctx context.Context, cli *CLI, cmd TokenRevokeCmd, stdout io.Writer, opts options) error {
	clients, err := clientsFor(cli, opts)
	if err != nil {
		return err
	}
	if _, err := clients.auth.RevokeAPIToken(ctx, connect.NewRequest(&motherbasev1.RevokeAPITokenRequest{
		Id: cmd.ID,
	})); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "token revoked: %s\n", cmd.ID)
	return nil
}

func runInit(ctx context.Context, cmd *InitCmd, stdout, stderr io.Writer) error {
	installer := install.New(nil, stdout, stderr)
	return installer.Run(ctx, install.Options{
		Runtime:         cmd.Runtime,
		ClusterName:     cmd.Name,
		Namespace:       cmd.Namespace,
		Image:           cmd.Image,
		Kubeconfig:      cmd.Kubeconfig,
		BindAddress:     cmd.BindAddress,
		HostPort:        cmd.HostPort,
		TLSMode:         cmd.TLSMode,
		TLSEmail:        cmd.TLSEmail,
		TLSDomains:      cmd.TLSDomains,
		TLSStorageDir:   cmd.TLSStorageDir,
		DryRun:          cmd.DryRun,
		SkipImageImport: cmd.SkipImageImport,
		InstallK3S:      cmd.InstallK3S,
	})
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}
