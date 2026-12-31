package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultBindAddress is the loopback address k3d load balancer ports bind to by default.
	DefaultBindAddress = "127.0.0.1"
	ownershipLabel     = "motherbase.io/owned"
	ownershipValue     = "true"
	pinnedK3SVersion   = "v1.35.5+k3s1"
	acmeHostPort       = 443
)

// Options configures a single-node MotherBase installation.
type Options struct {
	Runtime         string
	ClusterName     string
	Namespace       string
	Image           string
	Kubeconfig      string
	BindAddress     string
	HostPort        int
	TLSMode         string
	TLSEmail        string
	TLSDomains      []string
	TLSStorageDir   string
	DryRun          bool
	SkipImageImport bool
	InstallK3S      bool
}

// CommandRunner abstracts external command execution for installation.
type CommandRunner interface {
	Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	LookPath(name string) (string, error)
}

// Installer provisions MotherBase on k3d or k3s.
type Installer struct {
	Runner               CommandRunner
	Out                  io.Writer
	Err                  io.Writer
	checkHostPortFn      func(address string) error
	allocateHostPortFn   func(address string) (int, error)
	kubeconfigReadableFn func(path string) error
}

// New creates an Installer. A nil runner uses the default exec runner and nil
// writers discard output.
func New(runner CommandRunner, out, err io.Writer) *Installer {
	if runner == nil {
		runner = execRunner{}
	}
	if out == nil {
		out = io.Discard
	}
	if err == nil {
		err = io.Discard
	}
	return &Installer{Runner: runner, Out: out, Err: err}
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
	//nolint:gosec // The runner intentionally executes caller-provided tools.
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return cmd.Run()
}

func (execRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	//nolint:gosec // The runner intentionally executes caller-provided tools.
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			return output, fmt.Errorf("%w: %s", err, detail)
		}
		return output, err
	}
	return output, nil
}

func (execRunner) LookPath(name string) (string, error) {
	return exec.LookPath(name)
}

var dnsLabelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func normalizeOptions(opts *Options) error {
	if opts.Runtime == "" {
		opts.Runtime = "k3d"
	}
	if opts.Namespace == "" {
		opts.Namespace = "motherbase"
	}
	if opts.ClusterName == "" {
		opts.ClusterName = "motherbase"
	}
	if opts.Image == "" {
		opts.Image = "motherbase:dev"
	}
	bindAddress, err := normalizeBindAddress(opts.BindAddress)
	if err != nil {
		return err
	}
	opts.BindAddress = bindAddress
	switch opts.Runtime {
	case "k3d", "k3s":
	default:
		return fmt.Errorf("unsupported runtime %q: must be k3d or k3s", opts.Runtime)
	}
	if !dnsLabelRE.MatchString(opts.Namespace) {
		return fmt.Errorf("invalid namespace %q: must be a DNS-1123 label", opts.Namespace)
	}
	if strings.TrimSpace(opts.ClusterName) == "" {
		return errors.New("cluster name must not be empty")
	}
	if !dnsLabelRE.MatchString(opts.ClusterName) {
		return fmt.Errorf("invalid cluster name %q: must be a DNS-1123 label", opts.ClusterName)
	}
	if strings.TrimSpace(opts.Image) == "" {
		return errors.New("image must not be empty")
	}
	if opts.HostPort < 0 || opts.HostPort > 65535 {
		return fmt.Errorf("invalid host port %d: must be 0 (auto-select) or between 1 and 65535", opts.HostPort)
	}
	if opts.Runtime == "k3s" && opts.HostPort != 0 {
		return errors.New("--host-port is not supported with --runtime k3s: k3s publishes MotherBase through the control Service LoadBalancer on port 80; use --runtime k3d for a custom host port")
	}
	if err := normalizeGatewayTLS(opts); err != nil {
		return err
	}
	return nil
}

func normalizeGatewayTLS(opts *Options) error {
	mode := strings.ToLower(strings.TrimSpace(opts.TLSMode))
	if mode == "" {
		mode = "off"
	}
	switch mode {
	case "off":
		opts.TLSMode = "off"
		opts.TLSEmail = ""
		opts.TLSDomains = nil
		opts.TLSStorageDir = ""
		return nil
	case "custom":
		opts.TLSMode = "custom"
		return nil
	case "acme":
		opts.TLSMode = "acme"
	default:
		return fmt.Errorf("unsupported gateway TLS mode %q: must be one of off, custom, acme", opts.TLSMode)
	}
	opts.TLSEmail = strings.TrimSpace(opts.TLSEmail)
	if opts.TLSEmail == "" {
		return errors.New("gateway.tls.email is required when gateway.tls.mode is acme: pass --acme-email or set TLSEmail")
	}
	domains := make([]string, 0, len(opts.TLSDomains))
	for _, raw := range opts.TLSDomains {
		domain := strings.TrimSpace(raw)
		if domain == "" || strings.ContainsAny(domain, " \t\r\n") {
			return fmt.Errorf("invalid gateway.tls.domains entry %q: must be a non-empty domain without whitespace", raw)
		}
		domains = append(domains, domain)
	}
	if len(domains) == 0 {
		return errors.New("gateway.tls.domains requires at least one domain when gateway.tls.mode is acme: pass --acme-domain or set TLSDomains")
	}
	opts.TLSDomains = domains
	opts.TLSStorageDir = strings.TrimSpace(opts.TLSStorageDir)
	if opts.TLSStorageDir != "" && !isDataPersistentPath(opts.TLSStorageDir) {
		return fmt.Errorf("gateway.tls.storage_dir %q must be inside /var/lib/motherbase so ACME certificates persist in the data PVC", opts.TLSStorageDir)
	}
	return nil
}

func isDataPersistentPath(path string) bool {
	cleaned := filepath.Clean(path)
	return cleaned == "/var/lib/motherbase" || strings.HasPrefix(cleaned, "/var/lib/motherbase/")
}

func gatewayTLSEnabled(opts *Options) bool {
	mode := strings.ToLower(strings.TrimSpace(opts.TLSMode))
	return mode != "" && mode != "off"
}

func effectiveTLSMode(opts *Options) string {
	mode := strings.ToLower(strings.TrimSpace(opts.TLSMode))
	if mode == "" {
		return "off"
	}
	return mode
}

func effectiveTLSStorageDir(opts *Options) string {
	if dir := strings.TrimSpace(opts.TLSStorageDir); dir != "" {
		return dir
	}
	return "/var/lib/motherbase/acme"
}

func normalizeBindAddress(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultBindAddress, nil
	}
	if strings.EqualFold(value, "localhost") {
		return DefaultBindAddress, nil
	}
	ip := net.ParseIP(value)
	if ip == nil {
		return "", fmt.Errorf("invalid bind address %q: must be localhost or a loopback/explicit IP address such as %s", raw, DefaultBindAddress)
	}
	return ip.String(), nil
}

func portMappingHost(bindAddress string) string {
	if strings.Contains(bindAddress, ":") {
		return "[" + bindAddress + "]"
	}
	return bindAddress
}

func bindHostPort(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func portListeningInProc(port int) bool {
	for _, path := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		//nolint:gosec // Fixed Linux /proc net table paths.
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 4 {
				continue
			}
			_, portHex, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			parsed, parseErr := strconv.ParseInt(portHex, 16, 32)
			if parseErr != nil || int(parsed) != port || fields[3] != "0A" {
				continue
			}
			return true
		}
	}
	return false
}

func checkBindAvailable(address string) error {
	listener, err := net.Listen("tcp", address)
	if err == nil {
		return listener.Close()
	}
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
		if _, portText, splitErr := net.SplitHostPort(address); splitErr == nil {
			if port, convErr := strconv.Atoi(portText); convErr == nil && portListeningInProc(port) {
				return syscall.EADDRINUSE
			}
		}
		return nil
	}
	return err
}

func allocateLoopbackPort(address string) (int, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return 0, err
	}
	defer func() { _ = listener.Close() }()
	_, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		return 0, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return 0, err
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("allocated invalid port %d", port)
	}
	return port, nil
}

func checkKubeconfigReadable(path string) error {
	//nolint:gosec // Kubeconfig paths are supplied by the user.
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("kubeconfig %s is not readable: %w", path, err)
	}
	return file.Close()
}

func (i *Installer) checkHostPort(address string) error {
	if i.checkHostPortFn != nil {
		return i.checkHostPortFn(address)
	}
	return checkBindAvailable(address)
}

func (i *Installer) allocateHostPort(address string) (int, error) {
	if i.allocateHostPortFn != nil {
		return i.allocateHostPortFn(address)
	}
	return allocateLoopbackPort(address)
}

func (i *Installer) checkKubeconfig(path string) error {
	if i.kubeconfigReadableFn != nil {
		return i.kubeconfigReadableFn(path)
	}
	return checkKubeconfigReadable(path)
}

// Run installs or updates MotherBase according to opts. It is idempotent:
// existing clusters and credentials are reused.
//
//nolint:gocritic // Options is a required public API parameter by value.
func (i *Installer) Run(ctx context.Context, opts Options) error {
	normalized := opts
	if err := normalizeOptions(&normalized); err != nil {
		return err
	}
	runner := i.Runner
	if runner == nil {
		runner = execRunner{}
	}
	out := i.Out
	if out == nil {
		out = io.Discard
	}
	errOut := i.Err
	if errOut == nil {
		errOut = io.Discard
	}
	if normalized.DryRun {
		manifests, _, err := renderManifestsWithGenerated(normalized)
		if err != nil {
			return err
		}
		if _, err := out.Write(manifests); err != nil {
			return fmt.Errorf("write manifests: %w", err)
		}
		return nil
	}
	installer := &Installer{
		Runner:               runner,
		Out:                  out,
		Err:                  errOut,
		checkHostPortFn:      i.checkHostPortFn,
		allocateHostPortFn:   i.allocateHostPortFn,
		kubeconfigReadableFn: i.kubeconfigReadableFn,
	}
	if normalized.Runtime == "k3d" {
		return installer.runK3d(ctx, &normalized)
	}
	return installer.runK3s(ctx, &normalized)
}

type k3dPortMapping struct {
	HostIP   string `json:"HostIp"`
	HostPort string `json:"HostPort"`
}

type k3dNode struct {
	Name          string                      `json:"name"`
	Role          string                      `json:"role"`
	Cmd           []string                    `json:"Cmd"`
	RuntimeLabels map[string]string           `json:"runtimeLabels"`
	PortMappings  map[string][]k3dPortMapping `json:"portMappings"`
}

type k3dCluster struct {
	Name               string    `json:"name"`
	Nodes              []k3dNode `json:"nodes"`
	ServerLoadBalancer *k3dNode  `json:"serverLoadBalancer"`
}

func parseK3dCluster(output []byte, name string) (*k3dCluster, error) {
	var clusters []k3dCluster
	if err := json.Unmarshal(output, &clusters); err != nil {
		return nil, fmt.Errorf("parse cluster metadata JSON: %w", err)
	}
	if len(clusters) == 0 {
		return nil, errors.New("cluster metadata is empty")
	}
	for index := range clusters {
		if clusters[index].Name == name {
			return &clusters[index], nil
		}
	}
	if len(clusters) == 1 {
		return &clusters[0], nil
	}
	return nil, fmt.Errorf("cluster metadata does not contain cluster %q", name)
}

func isClusterNotFound(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"no nodes found", "not found", "does not exist", "no such cluster"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func (i *Installer) inspectCluster(ctx context.Context, name string) (*k3dCluster, bool, error) {
	output, err := i.Runner.Output(ctx, "k3d", "cluster", "get", name, "-o", "json")
	if err != nil {
		if isClusterNotFound(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("inspect k3d cluster %q: %w", name, err)
	}
	cluster, err := parseK3dCluster(output, name)
	if err != nil {
		return nil, false, fmt.Errorf("inspect k3d cluster %q: %w", name, err)
	}
	return cluster, true, nil
}

func (i *Installer) runK3d(ctx context.Context, opts *Options) error {
	if _, err := i.Runner.LookPath("k3d"); err != nil {
		return fmt.Errorf("k3d is required for the k3d runtime: install k3d (https://k3d.io) or use --runtime k3s: %w", err)
	}
	cluster, exists, err := i.inspectCluster(ctx, opts.ClusterName)
	if err != nil {
		return err
	}
	created := false
	if exists {
		port, err := validateReusableCluster(cluster, opts)
		if err != nil {
			return err
		}
		opts.HostPort = port
	} else {
		if err := i.prepareFreshCluster(ctx, opts); err != nil {
			return err
		}
		createArgs := []string{
			"cluster", "create", opts.ClusterName,
			"--wait", "--timeout", "180s",
			"-p", fmt.Sprintf("%s:%d:80@loadbalancer", portMappingHost(opts.BindAddress), opts.HostPort),
		}
		if gatewayTLSEnabled(opts) {
			if opts.HostPort != acmeHostPort {
				createArgs = append(createArgs, "-p", fmt.Sprintf("%s:%d:443@loadbalancer", portMappingHost(opts.BindAddress), acmeHostPort))
			}
		}
		createArgs = append(createArgs,
			"--k3s-arg", "--disable=traefik@server:0",
			"--runtime-label", ownershipLabel+"="+ownershipValue+"@all",
			"--kubeconfig-update-default=false",
			"--kubeconfig-switch-context=false",
		)
		if err := i.Runner.Run(ctx, nil, i.Out, i.Err, "k3d", createArgs...); err != nil {
			return fmt.Errorf("create k3d cluster %q: %w", opts.ClusterName, err)
		}
		created = true
	}
	if err := i.installIntoK3d(ctx, opts); err != nil {
		if created {
			i.cleanupCreatedCluster(opts.ClusterName)
		}
		return err
	}
	return nil
}

func (i *Installer) prepareFreshCluster(ctx context.Context, opts *Options) error {
	if opts.HostPort == 0 {
		port, err := i.allocateHostPort(bindHostPort(opts.BindAddress, 0))
		if err != nil {
			return fmt.Errorf("auto-select a free host port on %s: %w", opts.BindAddress, err)
		}
		opts.HostPort = port
		return nil
	}
	address := bindHostPort(opts.BindAddress, opts.HostPort)
	if err := i.checkHostPort(address); err != nil {
		return i.hostPortInUseError(ctx, opts, err)
	}
	return nil
}

func (i *Installer) hostPortInUseError(ctx context.Context, opts *Options, checkErr error) error {
	if !errors.Is(checkErr, syscall.EADDRINUSE) && !strings.Contains(strings.ToLower(checkErr.Error()), "address already in use") {
		return fmt.Errorf("host port %d is unavailable on %s: %w; choose another port with --host-port <port> or omit --host-port to auto-select", opts.HostPort, opts.BindAddress, checkErr)
	}
	occupant := i.findDockerPortOccupant(ctx, opts.HostPort)
	if occupant != "" {
		return fmt.Errorf("host port %d is already in use on %s by Docker container %q; choose another port with --host-port <port> or omit --host-port to auto-select a free loopback port", opts.HostPort, opts.BindAddress, occupant)
	}
	return fmt.Errorf("host port %d is already in use on %s; choose another port with --host-port <port> or omit --host-port to auto-select a free loopback port", opts.HostPort, opts.BindAddress)
}

func (i *Installer) findDockerPortOccupant(ctx context.Context, port int) string {
	output, err := i.Runner.Output(ctx, "docker", "ps", "--format", `{{.Names}}`+"\t"+`{{.Ports}}`)
	if err != nil {
		return ""
	}
	portSuffix := ":" + strconv.Itoa(port)
	for _, line := range strings.Split(string(output), "\n") {
		parts := strings.SplitN(strings.TrimSpace(line), "\t", 2)
		if len(parts) != 2 || parts[0] == "" {
			continue
		}
		for _, mapping := range strings.Split(parts[1], ",") {
			mapping = strings.TrimSpace(mapping)
			published, _, found := strings.Cut(mapping, "->")
			if !found {
				continue
			}
			if strings.HasSuffix(strings.TrimSpace(published), portSuffix) {
				return parts[0]
			}
		}
	}
	return ""
}

func validateReusableCluster(cluster *k3dCluster, opts *Options) (int, error) {
	if len(cluster.Nodes) == 0 {
		return 0, fmt.Errorf("k3d cluster %q has no nodes; refusing to reuse it", opts.ClusterName)
	}
	for _, node := range cluster.Nodes {
		if node.RuntimeLabels[ownershipLabel] != ownershipValue {
			return 0, fmt.Errorf("k3d cluster %q is not owned by MotherBase (missing runtime label %s=%s on node %q); refusing to reuse or apply manifests into a foreign cluster, use another --name or delete it manually", opts.ClusterName, ownershipLabel, ownershipValue, node.Name)
		}
	}
	serverCount := 0
	for _, node := range cluster.Nodes {
		if node.Role != "server" {
			continue
		}
		serverCount++
		if !traefikDisabled(node.Cmd) {
			return 0, fmt.Errorf("k3d cluster %q has Traefik enabled; MotherBase requires a Traefik-disabled cluster (created with --disable=traefik); refusing to reuse it", opts.ClusterName)
		}
	}
	if serverCount == 0 {
		return 0, fmt.Errorf("k3d cluster %q has no server node; refusing to reuse it", opts.ClusterName)
	}
	loadBalancer := findLoadBalancerNode(cluster)
	if loadBalancer == nil {
		return 0, fmt.Errorf("k3d cluster %q has no load balancer node; MotherBase requires a load balancer; refusing to reuse it", opts.ClusterName)
	}
	port, err := selectLoadBalancerPort(loadBalancer, opts)
	if err != nil {
		return 0, fmt.Errorf("k3d cluster %q: %w", opts.ClusterName, err)
	}
	return port, nil
}

func findLoadBalancerNode(cluster *k3dCluster) *k3dNode {
	if cluster.ServerLoadBalancer != nil {
		return cluster.ServerLoadBalancer
	}
	for index := range cluster.Nodes {
		if cluster.Nodes[index].Role == "loadbalancer" {
			return &cluster.Nodes[index]
		}
	}
	return nil
}

func normalizeHostIP(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "0.0.0.0"
	}
	if ip := net.ParseIP(trimmed); ip != nil {
		return ip.String()
	}
	return trimmed
}

func selectLoadBalancerPort(loadBalancer *k3dNode, opts *Options) (int, error) {
	mappings := loadBalancer.PortMappings["80/tcp"]
	if len(mappings) == 0 {
		return 0, errors.New("load balancer has no 80/tcp host port mapping")
	}
	requestedHost := normalizeHostIP(opts.BindAddress)
	type candidate struct {
		host string
		port int
	}
	var candidates []candidate
	for _, mapping := range mappings {
		port, err := strconv.Atoi(strings.TrimSpace(mapping.HostPort))
		if err != nil || port < 1 || port > 65535 {
			continue
		}
		candidates = append(candidates, candidate{host: normalizeHostIP(mapping.HostIP), port: port})
	}
	if len(candidates) == 0 {
		return 0, errors.New("load balancer 80/tcp mapping has no valid host port")
	}
	matching := make([]candidate, 0, len(candidates))
	for _, entry := range candidates {
		if entry.host == requestedHost {
			matching = append(matching, entry)
		}
	}
	if len(matching) == 0 {
		return 0, fmt.Errorf("load balancer 80/tcp is bound to host address %q, but --bind-address resolves to %s; refusing to reuse it", candidates[0].host, requestedHost)
	}
	if opts.HostPort != 0 {
		for _, entry := range matching {
			if entry.port == opts.HostPort {
				return entry.port, nil
			}
		}
		return 0, fmt.Errorf("load balancer 80/tcp is mapped to host port %d on %s, but --host-port %d was requested; omit --host-port to reuse the existing port or choose a matching port", matching[0].port, requestedHost, opts.HostPort)
	}
	seen := make(map[int]struct{}, len(matching))
	for _, entry := range matching {
		seen[entry.port] = struct{}{}
	}
	if len(seen) > 1 {
		delete(seen, acmeHostPort)
	}
	if len(seen) != 1 {
		return 0, fmt.Errorf("load balancer 80/tcp has ambiguous host port mappings on %s; specify --host-port explicitly", requestedHost)
	}
	for port := range seen {
		return port, nil
	}
	return 0, errors.New("load balancer 80/tcp mapping is missing a host port")
}

func traefikDisabled(cmd []string) bool {
	for index, arg := range cmd {
		if strings.HasPrefix(arg, "--disable=") {
			for _, option := range strings.Split(strings.TrimPrefix(arg, "--disable="), ",") {
				if strings.TrimSpace(option) == "traefik" {
					return true
				}
			}
		}
		if arg == "--disable" && index+1 < len(cmd) && cmd[index+1] == "traefik" {
			return true
		}
	}
	return false
}

func (i *Installer) installIntoK3d(ctx context.Context, opts *Options) error {
	if !opts.SkipImageImport {
		if err := i.Runner.Run(ctx, nil, i.Out, i.Err, "k3d", "image", "import", opts.Image, "-c", opts.ClusterName); err != nil {
			return fmt.Errorf("import image %q into k3d cluster %q: %w", opts.Image, opts.ClusterName, err)
		}
	}
	kubeconfigPath := opts.Kubeconfig
	var tempKubeconfig string
	if kubeconfigPath == "" {
		data, err := i.Runner.Output(ctx, "k3d", "kubeconfig", "get", opts.ClusterName)
		if err != nil {
			return fmt.Errorf("fetch kubeconfig for k3d cluster %q: %w", opts.ClusterName, err)
		}
		tempKubeconfig, err = writeTempKubeconfig(data)
		if err != nil {
			return err
		}
		kubeconfigPath = tempKubeconfig
	}
	if tempKubeconfig != "" {
		defer func() { _ = os.Remove(tempKubeconfig) }()
	}
	creds, err := i.resolveCredentials(ctx, kubeconfigPath, opts.Namespace)
	if err != nil {
		return err
	}
	if err := i.applyManifests(ctx, kubeconfigPath, opts, creds); err != nil {
		return err
	}
	if err := i.waitRollouts(ctx, kubeconfigPath, opts.Namespace); err != nil {
		return err
	}
	url := publicURL(opts)
	workload := workloadURL(opts)
	summary := fmt.Sprintf("MotherBase installed.\nURL: %s\nAdmin URL: %s\nWorkload URL: %s\nConfigure CLI: export MOTHERBASE_API_URL=%s\nBootstrap token: %s (shown once; store it securely)\n", url, url, workload, url, creds.BootstrapToken)
	if gatewayTLSEnabled(opts) {
		summary = fmt.Sprintf("MotherBase installed.\nURL: %s\nAdmin URL: %s\nWorkload URL: %s\nACME/TLS: host port 443 is published to the gateway (gateway.tls is seeded at install; TLS setting changes require a restart or redeploy)\nConfigure CLI: export MOTHERBASE_API_URL=%s\nBootstrap token: %s (shown once; store it securely)\n", url, url, workload, url, creds.BootstrapToken)
	}
	if _, err := fmt.Fprint(i.Out, summary); err != nil {
		return fmt.Errorf("write install summary: %w", err)
	}
	return nil
}

func (i *Installer) cleanupCreatedCluster(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := i.Runner.Run(ctx, nil, i.Out, i.Err, "k3d", "cluster", "delete", name); err != nil {
		if _, writeErr := fmt.Fprintf(i.Err, "warning: failed to delete newly created k3d cluster %q after install failure: %v\n", name, err); writeErr != nil {
			return
		}
	}
}

func (i *Installer) runK3s(ctx context.Context, opts *Options) error {
	if _, err := i.Runner.LookPath("k3s"); err != nil {
		if !opts.InstallK3S {
			return fmt.Errorf("k3s is not installed: install pinned k3s %s manually (automatic --install-k3s is disabled for supply-chain safety): %w", pinnedK3SVersion, err)
		}
		if err := i.preflightK3sInstallPorts(); err != nil {
			return err
		}
		return fmt.Errorf("automatic k3s installation via --install-k3s is disabled: unpinned download scripts are not allowed; install pinned k3s %s manually from a checksum-verified artifact (https://github.com/k3s-io/k3s/releases/tag/%s), then re-run without --install-k3s", pinnedK3SVersion, strings.ReplaceAll(pinnedK3SVersion, "+", "%2B"))
	}
	if _, err := i.Runner.LookPath("kubectl"); err != nil {
		return fmt.Errorf("kubectl is required for the k3s runtime: %w", err)
	}
	kubeconfigPath := opts.Kubeconfig
	if kubeconfigPath == "" {
		kubeconfigPath = os.Getenv("KUBECONFIG")
	}
	if kubeconfigPath == "" {
		kubeconfigPath = "/etc/rancher/k3s/k3s.yaml"
	}
	if err := i.checkKubeconfig(kubeconfigPath); err != nil {
		return err
	}
	if err := i.ensureTraefikDisabled(ctx, kubeconfigPath); err != nil {
		return err
	}
	creds, err := i.resolveCredentials(ctx, kubeconfigPath, opts.Namespace)
	if err != nil {
		return err
	}
	if err := i.applyManifests(ctx, kubeconfigPath, opts, creds); err != nil {
		return err
	}
	if err := i.waitRollouts(ctx, kubeconfigPath, opts.Namespace); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(i.Out, "MotherBase installed.\nAccess: Service motherbase-control (LoadBalancer) in namespace %s, port 80 and port 443 (HTTPS/ACME; internal TLS on 8443; --host-port is k3d-only)\nAdmin URL: %s\nWorkload URL: %s\nBootstrap token: %s (shown once; store it securely)\n", opts.Namespace, publicURL(opts), workloadURL(opts), creds.BootstrapToken); err != nil {
		return fmt.Errorf("write install summary: %w", err)
	}
	return nil
}

func (i *Installer) preflightK3sInstallPorts() error {
	for _, port := range []int{80, 443} {
		address := bindHostPort("0.0.0.0", port)
		if err := i.checkHostPort(address); err != nil {
			return fmt.Errorf("cannot install k3s: host port %d is required for the k3s load balancer but is unavailable on 0.0.0.0: %w; free the port or use --runtime k3d with --host-port <port>", port, err)
		}
	}
	return nil
}

func (i *Installer) ensureTraefikDisabled(ctx context.Context, kubeconfig string) error {
	output, err := i.Runner.Output(ctx, "kubectl", "--kubeconfig", kubeconfig, "-n", "kube-system", "get", "service", "traefik", "--ignore-not-found", "-o", "json")
	if err != nil {
		return fmt.Errorf("preflight kube-system Traefik service: %w", err)
	}
	if len(bytes.TrimSpace(output)) > 0 {
		return errors.New("k3s cluster has Traefik enabled; MotherBase requires Traefik disabled so its control LoadBalancer can use port 80; disable Traefik on k3s (--disable=traefik) or use --runtime k3d")
	}
	return nil
}

func writeTempKubeconfig(data []byte) (string, error) {
	file, err := os.CreateTemp("", "motherbase-kubeconfig-*")
	if err != nil {
		return "", fmt.Errorf("create temporary kubeconfig: %w", err)
	}
	name := file.Name()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(name)
		return "", fmt.Errorf("write temporary kubeconfig: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("close temporary kubeconfig: %w", err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return "", fmt.Errorf("chmod temporary kubeconfig: %w", err)
	}
	return name, nil
}

type kubernetesObjectMeta struct {
	Labels map[string]string `json:"labels"`
}

type kubernetesDocument struct {
	Metadata kubernetesObjectMeta `json:"metadata"`
	Data     map[string]string    `json:"data"`
}

func (i *Installer) resolveCredentials(ctx context.Context, kubeconfig, namespace string) (credentials, error) {
	namespaceOutput, err := i.Runner.Output(ctx, "kubectl", "--kubeconfig", kubeconfig, "get", "namespace", namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return credentials{}, fmt.Errorf("get namespace %q: %w", namespace, err)
	}
	if trimmed := bytes.TrimSpace(namespaceOutput); len(trimmed) > 0 {
		var namespaceDoc kubernetesDocument
		if err := json.Unmarshal(trimmed, &namespaceDoc); err != nil {
			return credentials{}, fmt.Errorf("parse namespace %q JSON: %w", namespace, err)
		}
		if manager := namespaceDoc.Metadata.Labels["app.kubernetes.io/managed-by"]; manager != "motherbase" {
			return credentials{}, fmt.Errorf("namespace %q already exists and is not managed by MotherBase (app.kubernetes.io/managed-by=%q); refusing to apply manifests", namespace, manager)
		}
	}
	secretOutput, err := i.Runner.Output(ctx, "kubectl", "--kubeconfig", kubeconfig, "-n", namespace, "get", "secret", "motherbase-secrets", "--ignore-not-found", "-o", "json")
	if err != nil {
		return credentials{}, fmt.Errorf("get existing secret motherbase-secrets in namespace %q: %w", namespace, err)
	}
	if trimmed := bytes.TrimSpace(secretOutput); len(trimmed) == 0 {
		creds, generateErr := generateCredentials()
		if generateErr != nil {
			return credentials{}, generateErr
		}
		tlsCreds, tlsErr := i.resolveInternalTLS(ctx, kubeconfig, namespace)
		if tlsErr != nil {
			return credentials{}, tlsErr
		}
		creds.InternalTLS = tlsCreds.InternalTLS
		return creds, nil
	}
	var secretDoc kubernetesDocument
	if err := json.Unmarshal(secretOutput, &secretDoc); err != nil {
		return credentials{}, fmt.Errorf("parse existing secret motherbase-secrets JSON: %w", err)
	}
	if manager := secretDoc.Metadata.Labels["app.kubernetes.io/managed-by"]; manager != "motherbase" {
		return credentials{}, fmt.Errorf("existing Secret motherbase-secrets in namespace %q is not managed by MotherBase (app.kubernetes.io/managed-by=%q); refusing to reuse or overwrite it", namespace, manager)
	}
	creds := credentials{}
	values := []struct {
		key    string
		target *string
	}{
		{key: "master-key", target: &creds.MasterKey},
		{key: "internal-secret", target: &creds.InternalSecret},
		{key: "bootstrap-token", target: &creds.BootstrapToken},
	}
	for _, entry := range values {
		encoded, ok := secretDoc.Data[entry.key]
		if !ok || encoded == "" {
			return credentials{}, fmt.Errorf("existing Secret motherbase-secrets is missing required key %q; refusing to generate and overwrite credentials", entry.key)
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return credentials{}, fmt.Errorf("existing Secret motherbase-secrets has invalid base64 for key %q: %w", entry.key, err)
		}
		if len(decoded) == 0 {
			return credentials{}, fmt.Errorf("existing Secret motherbase-secrets has empty value for key %q; refusing to overwrite credentials", entry.key)
		}
		*entry.target = string(decoded)
	}
	tlsCreds, err := i.resolveInternalTLS(ctx, kubeconfig, namespace)
	if err != nil {
		return credentials{}, err
	}
	creds.InternalTLS = tlsCreds.InternalTLS
	return creds, nil
}

// resolveInternalTLS reuses the installer-managed motherbase-internal-tls
// Secret when it exists, or generates a fresh CA and server certificate. The
// bundle is long-lived (10 years) and distributed to internal clients via the
// same Secret.
func (i *Installer) resolveInternalTLS(ctx context.Context, kubeconfig, namespace string) (credentials, error) {
	secretOutput, err := i.Runner.Output(ctx, "kubectl", "--kubeconfig", kubeconfig, "-n", namespace, "get", "secret", internalTLSSecretName, "--ignore-not-found", "-o", "json")
	if err != nil {
		return credentials{}, fmt.Errorf("get existing secret %s in namespace %q: %w", internalTLSSecretName, namespace, err)
	}
	if trimmed := bytes.TrimSpace(secretOutput); len(trimmed) > 0 {
		var secretDoc kubernetesDocument
		if unmarshalErr := json.Unmarshal(trimmed, &secretDoc); unmarshalErr != nil {
			return credentials{}, fmt.Errorf("parse existing secret %s JSON: %w", internalTLSSecretName, unmarshalErr)
		}
		if manager := secretDoc.Metadata.Labels["app.kubernetes.io/managed-by"]; manager != "motherbase" {
			return credentials{}, fmt.Errorf("existing Secret %s in namespace %q is not managed by MotherBase (app.kubernetes.io/managed-by=%q); refusing to reuse or overwrite it", internalTLSSecretName, namespace, manager)
		}
		bundle := make(map[string]string, 3)
		complete := true
		for _, key := range []string{"tls.crt", "tls.key", "ca.crt"} {
			encoded, ok := secretDoc.Data[key]
			if !ok || encoded == "" {
				complete = false
				break
			}
			decoded, decodeErr := base64.StdEncoding.DecodeString(encoded)
			if decodeErr != nil || len(decoded) == 0 {
				return credentials{}, fmt.Errorf("existing Secret %s has invalid base64 for key %q: %w", internalTLSSecretName, key, decodeErr)
			}
			bundle[key] = string(decoded)
		}
		if complete {
			return credentials{InternalTLS: &internalTLSBundle{
				ServerCertPEM: bundle["tls.crt"],
				ServerKeyPEM:  bundle["tls.key"],
				CAPEM:         bundle["ca.crt"],
			}}, nil
		}
	}
	caPEM, serverPEM, serverKeyPEM, err := generateInternalTLSBundle(namespace)
	if err != nil {
		return credentials{}, err
	}
	return credentials{InternalTLS: &internalTLSBundle{
		ServerCertPEM: string(serverPEM),
		ServerKeyPEM:  string(serverKeyPEM),
		CAPEM:         string(caPEM),
	}}, nil
}

func (i *Installer) applyManifests(ctx context.Context, kubeconfig string, opts *Options, creds credentials) error {
	manifests, err := renderManifests(opts, creds)
	if err != nil {
		return err
	}
	if err := i.Runner.Run(ctx, bytes.NewReader(manifests), i.Out, i.Err, "kubectl", "--kubeconfig", kubeconfig, "apply", "-f", "-"); err != nil {
		return fmt.Errorf("apply manifests: %w", err)
	}
	return nil
}

func (i *Installer) waitRollouts(ctx context.Context, kubeconfig, namespace string) error {
	for _, deployment := range []string{"motherbase-control", "motherbase-isolate-runner"} {
		args := []string{
			"--kubeconfig", kubeconfig,
			"-n", namespace,
			"rollout", "status", "deployment/" + deployment,
			"--timeout=180s",
		}
		if err := i.Runner.Run(ctx, nil, i.Out, i.Err, "kubectl", args...); err != nil {
			return fmt.Errorf("wait for deployment %s rollout: %w", deployment, err)
		}
	}
	return nil
}
