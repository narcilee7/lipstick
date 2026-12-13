// Package container enforces a sandbox policy by running the command inside an
// OCI container instead of wrapping it on the host (ADR-0009, ADR-0023).
//
// It drives a container CLI (docker, podman, nerdctl) rather than embedding a
// runtime: the CLI is the mature, installed dependency, and the same argv is
// valid for the three of them. The backend is deliberately boring — it maps
// policy to mounts, network mode and process limits, and refuses anything it
// cannot express (domain allowlists) instead of silently widening it.
package container

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/sandbox"
	"github.com/lipstick-dev/lipstick/sandbox/egress"
)

// Options configures the container backend.
type Options struct {
	// Name overrides the backend instance name.
	Name string
	// Runtime is the container CLI: docker (default), podman or nerdctl.
	Runtime string
	// Image is the container image. Empty falls back to
	// $LIPSTICK_SANDBOX_IMAGE, then "debian:stable-slim".
	Image string
	// ContainerWorkDir is where the workspace is mounted. Default /workspace.
	ContainerWorkDir string
	// User overrides the container user (uid:gid). Empty uses the current
	// process user on unix, and the image default on Windows.
	User string
	// NoPull adds --pull=never so a missing image fails instead of pulling.
	NoPull bool
	// DockerHost targets a remote daemon (DOCKER_HOST). The docker CLI streams
	// stdio over ssh/TCP, so the sandbox is "cloud" without a vendor SDK.
	DockerHost string
}

// Backend runs sandboxed commands inside a container.
type Backend struct {
	bin   string
	info  sandbox.BackendInfo
	opts  Options
	image string

	mu     sync.Mutex
	closed bool
	seq    int
}

var _ sandbox.Backend = (*Backend)(nil)

// New probes the container runtime and daemon.
func New(opts Options) (*Backend, error) {
	name := opts.Runtime
	if name == "" {
		name = "docker"
	}
	bin, err := exec.LookPath(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %s not found on this host", sandbox.ErrUnavailable, name)
	}

	// The daemon may be installed but not running; probing here makes that a
	// startup error instead of a first-command error.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probe := exec.CommandContext(ctx, bin, "info", "--format", "{{.ServerVersion}}")
	probe.Env = dockerEnv(opts.DockerHost)
	out, err := probe.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s daemon is not reachable: %w", sandbox.ErrUnavailable, name, err)
	}

	image := opts.Image
	if image == "" {
		image = os.Getenv("LIPSTICK_SANDBOX_IMAGE")
	}
	if image == "" {
		image = "debian:stable-slim"
	}
	workDir := opts.ContainerWorkDir
	if workDir == "" {
		workDir = "/workspace"
	}
	opts.ContainerWorkDir = workDir
	opts.Image = image

	info := sandbox.BackendInfo{
		Name:        name,
		Enforcement: sandbox.EnforcementContainer,
		Version:     strings.TrimSpace(string(out)),
		Caps: sandbox.Capabilities{
			ReadOnlyFS:     true,
			WorkspaceWrite: true,
			FullAccess:     true,
			NetworkOff:     true,
			// A domain allowlist is applied by the egress proxy Wrap starts.
			// The flag stays false: a process that ignores the proxy still
			// has the bridge, so this is not the conformance port filter.
			NetworkAllowlist: false,
		},
	}
	if opts.Name != "" {
		info.Name = opts.Name
	}
	return &Backend{bin: bin, info: info, opts: opts, image: image}, nil
}

// Info implements sandbox.Backend.
func (b *Backend) Info() sandbox.BackendInfo { return b.info }

// Wrap implements sandbox.Backend.
func (b *Backend) Wrap(ctx context.Context, policy sandbox.Policy, workDir string, cmd sandbox.Command) (*sandbox.Wrapped, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil, errors.New("sandbox: container backend is closed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	if cp.Enforcement != "" && cp.Enforcement != sandbox.EnforcementContainer {
		return nil, fmt.Errorf("%w: container backend cannot enforce %q", sandbox.ErrUnsupported, cp.Enforcement)
	}
	var proxyEnv []string
	var proxyCleanup func()
	if cp.Network == sandbox.NetworkAllowlist {
		proxy, proxyErr := egress.Start("0.0.0.0:0", cp.Allowlist)
		if proxyErr != nil {
			return nil, proxyErr
		}
		proxyCleanup = func() { _ = proxy.Close() }
		proxyEnv = proxy.EnvFor("host.docker.internal")
		cp.Network = sandbox.NetworkOn
	}
	released := false
	defer func() {
		if !released && proxyCleanup != nil {
			proxyCleanup()
		}
	}()
	if cmd.Path == "" {
		return nil, errors.New("sandbox: command path is required")
	}

	hostWork, err := filepath.Abs(workDir)
	if err != nil {
		return nil, fmt.Errorf("sandbox: resolve workspace: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(hostWork); err == nil {
		hostWork = resolved
	}
	containerWork := b.opts.ContainerWorkDir

	// A command's Dir is relative to the workspace; map it into the mount.
	dir := containerWork
	if cmd.Dir != "" {
		abs, err := filepath.Abs(cmd.Dir)
		if err != nil {
			return nil, fmt.Errorf("sandbox: resolve command dir: %w", err)
		}
		rel, err := filepath.Rel(hostWork, abs)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil, fmt.Errorf("sandbox: command dir %s is outside the workspace", cmd.Dir)
		}
		dir = path.Join(containerWork, filepath.ToSlash(rel))
	}

	b.seq++
	name := fmt.Sprintf("lipstick-sb-%d-%d-%s", os.Getpid(), b.seq, randomSuffix())

	args := []string{
		"run", "--rm", "-i",
		"--name", name,
		"--workdir", dir,
		// The image may define an entrypoint (curl's image runs curl); the
		// caller's command is the whole command.
		"--entrypoint", "",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", "512",
	}
	if b.opts.NoPull {
		args = append(args, "--pull=never")
	}
	if cp.Network == sandbox.NetworkOff {
		args = append(args, "--network", "none")
	}
	if len(proxyEnv) > 0 {
		args = append(args, "--add-host", "host.docker.internal:host-gateway")
	}
	if user := b.user(); user != "" {
		args = append(args, "--user", user)
	}
	if cp.Filesystem != sandbox.FilesystemFullAccess {
		// Immutable root filesystem plus a scratch /tmp: the workspace is the
		// only writable persistent place.
		args = append(args, "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,size=64m")
	}

	mount := func(source, target string, readonly bool) {
		spec := fmt.Sprintf("type=bind,source=%s,target=%s", source, target)
		if readonly {
			spec += ",readonly"
		}
		args = append(args, "--mount", spec)
	}

	// Workspace: read-only policy mounts it read-only; workspace-write and
	// full-access mount it writable.
	mount(hostWork, containerWork, cp.Filesystem == sandbox.FilesystemReadOnly)

	// Paths that must stay read-only even under workspace-write (.git, ...).
	// Only existing paths are mounted: Docker fails the whole run on a missing
	// bind source, and a path that does not exist has nothing to protect.
	for _, p := range cp.ReadOnlyPaths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		var target string
		if rel, err := filepath.Rel(hostWork, p); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			target = path.Join(containerWork, filepath.ToSlash(rel))
		} else {
			target = p
		}
		mount(p, target, true)
	}
	// Approved extra writable roots (amendments): visible at their host path
	// so commands that already refer to it keep working.
	for _, p := range cp.ExtraWritablePaths {
		mount(p, p, false)
	}

	for _, kv := range append(sandboxEnv(cmd.Env), proxyEnv...) {
		args = append(args, "-e", kv)
	}
	args = append(args, b.image, cmd.Path)
	args = append(args, cmd.Args...)

	out := exec.Command(b.bin, args...)
	out.Stdin = cmd.Stdin
	out.Stdout = cmd.Stdout
	out.Stderr = cmd.Stderr
	// The container environment is explicit: no host environment is inherited
	// by the CLI and then forwarded. The docker client itself still needs the
	// host environment (PATH/HOME/certs) when targeting a remote daemon.
	out.Env = dockerEnv(b.opts.DockerHost)

	cleanup := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// --rm usually removed it already; this covers a killed child.
		_ = exec.CommandContext(ctx, b.bin, "rm", "-f", name).Run()
		if proxyCleanup != nil {
			proxyCleanup()
		}
	}
	released = true
	return &sandbox.Wrapped{Cmd: out, Cleanup: cleanup}, nil
}

// Close implements sandbox.Backend.
func (b *Backend) Close(context.Context) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	return nil
}

func (b *Backend) user() string {
	if b.opts.User != "" {
		return b.opts.User
	}
	if runtime.GOOS == "windows" {
		return ""
	}
	return strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid())
}

// sandboxEnv turns a host-style environment into explicit container variables.
// Proxy settings are dropped: a sandbox that silently routes through the host's
// proxy is not isolated, and the network-off tests would pass for the wrong
// reason.
func sandboxEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name := kv
		if i := strings.IndexByte(kv, '='); i > 0 {
			name = kv[:i]
		}
		switch strings.ToLower(name) {
		case "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		if strings.Contains(kv, "=") {
			out = append(out, kv)
		}
	}
	return out
}

// dockerEnv returns the environment for the docker CLI. Without a remote host,
// nil means "inherit", matching the local behavior. With one, the host
// environment is preserved (PATH/HOME/DOCKER_CERT_PATH) and DOCKER_HOST added.
func dockerEnv(host string) []string {
	if strings.TrimSpace(host) == "" {
		return nil
	}
	return append(os.Environ(), "DOCKER_HOST="+host)
}

func randomSuffix() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "0"
	}
	return hex.EncodeToString(b[:])
}
