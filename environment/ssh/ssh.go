// Package ssh implements a remote workspace environment over SSH
// (golang.org/x/crypto/ssh).
//
// File operations run standard POSIX shell utilities over exec channels rather
// than requiring an SFTP subsystem, which keeps the driver compatible with
// minimal and hardened SSH servers.
package ssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	xssh "golang.org/x/crypto/ssh"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
)

// Options configures an SSH environment.
type Options struct {
	Name string
	Addr string // host or host:port; port defaults to 22
	User string
	// Auth holds SSH auth methods (e.g. xssh.PublicKeys(signer)).
	Auth []xssh.AuthMethod
	// HostKeyCallback verifies the server host key. Defaults to known_hosts
	// under the user's home directory.
	HostKeyCallback xssh.HostKeyCallback
	// Root is the remote workspace root; defaults to ".".
	Root string
	// ToolPrefix namespaces native tool names (e.g. "ssh_exec" -> "dev__ssh_exec").
	ToolPrefix string
	// Client, when set, is used instead of dialing Addr (useful for shared
	// connections and tests). The caller owns closing it.
	Client *xssh.Client
}

// New builds an SSH environment.
func New(opts Options) environment.Environment {
	if opts.Name == "" {
		opts.Name = "ssh"
	}
	if opts.Root == "" {
		opts.Root = "."
	}
	return &env{opts: opts}
}

type env struct {
	opts Options

	mu     sync.Mutex
	closed bool
}

func (e *env) Info() environment.EnvInfo {
	return environment.EnvInfo{
		Name:    e.opts.Name,
		Kind:    environment.KindSSH,
		Version: "1",
		Caps: environment.Capabilities{
			Filesystem: true,
			Shell:      true,
			Persistent: true,
		},
	}
}

func (e *env) Placement() environment.PlacementHint {
	return environment.PlacementHint{
		Kind:    environment.PlacementSSH,
		Host:    e.opts.Addr,
		WorkDir: e.opts.Root,
	}
}

func (e *env) Open(ctx context.Context, spec environment.SessionSpec) (environment.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, environment.ErrClosed
	}

	// Validate configuration now (cheap), dial later (not cheap): opening a
	// session must not require the remote host to be reachable, or one dead
	// bastion makes the whole agent unavailable.
	if e.opts.Client == nil {
		if e.opts.Addr == "" {
			return nil, errors.New("ssh: addr is required")
		}
		if len(e.opts.Auth) == 0 {
			return nil, errors.New("ssh: at least one auth method is required")
		}
	}
	var hc xssh.HostKeyCallback
	if e.opts.Client == nil {
		var err error
		hc, err = e.hostKeyCallback()
		if err != nil {
			return nil, err
		}
	}
	addr := e.opts.Addr
	if addr != "" {
		if _, _, splitErr := splitHostPort(addr); splitErr != nil {
			addr += ":22"
		}
	}

	root := e.opts.Root
	if spec.WorkDir != "" {
		root = joinRemote(root, spec.WorkDir)
	}
	return &session{
		env:     e,
		client:  e.opts.Client,
		root:    root,
		addr:    addr,
		user:    e.opts.User,
		auth:    e.opts.Auth,
		hostKey: hc,
	}, nil
}

func (e *env) hostKeyCallback() (xssh.HostKeyCallback, error) {
	if e.opts.HostKeyCallback != nil {
		return e.opts.HostKeyCallback, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return knownHostsCallback(filepath.Join(home, ".ssh", "known_hosts"))
}

func (e *env) Close(_ context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.closed = true
	return nil
}

type session struct {
	env     *env
	root    string
	addr    string
	user    string
	auth    []xssh.AuthMethod
	hostKey xssh.HostKeyCallback

	// ensureMu serializes first use: dial and workspace preparation happen
	// once, on the first tool that needs the connection.
	ensureMu sync.Mutex

	mu       sync.Mutex
	closed   bool
	prepared bool
	client   *xssh.Client
	owned    *xssh.Client
}

func (s *session) WorkDir() string { return s.root }

// ensure connects and prepares the remote workspace on first use.
func (s *session) ensure(ctx context.Context) error {
	s.ensureMu.Lock()
	defer s.ensureMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return environment.ErrClosed
	}
	client, prepared := s.client, s.prepared
	s.mu.Unlock()
	if prepared {
		return nil
	}

	if client == nil {
		c, err := xssh.Dial("tcp", s.addr, &xssh.ClientConfig{
			User:            s.user,
			Auth:            s.auth,
			HostKeyCallback: s.hostKey,
		})
		if err != nil {
			return fmt.Errorf("ssh: dial %s: %w", s.addr, err)
		}
		s.mu.Lock()
		s.client, s.owned, client = c, c, c
		s.mu.Unlock()
	}

	if _, err := s.execRaw(ctx, "mkdir -p "+quote(s.root), nil, nil, nil); err != nil {
		return fmt.Errorf("ssh: prepare workspace %q: %w", s.root, err)
	}
	s.mu.Lock()
	s.prepared = true
	s.mu.Unlock()
	return nil
}

func (s *session) checkOpen(ctx context.Context) error { return s.ensure(ctx) }

func (s *session) ToolSources(ctx context.Context) ([]environment.ToolSource, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil, environment.ErrClosed
	}
	return nil, ctx.Err()
}

func (s *session) resolve(ctx context.Context, path string) (string, error) {
	if err := s.checkOpen(ctx); err != nil {
		return "", err
	}
	return resolveRemote(s.root, path)
}

func (s *session) ReadFile(ctx context.Context, path string) ([]byte, error) {
	p, err := s.resolve(ctx, path)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	code, err := s.exec(ctx, "cat "+quote(p), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	return out.Bytes(), nil
}

func (s *session) WriteFile(ctx context.Context, path string, data []byte, _ fs.FileMode) error {
	p, err := s.resolve(ctx, path)
	if err != nil {
		return err
	}
	cmd := "mkdir -p " + quote(filepath.ToSlash(filepath.Dir(p))) + " && cat > " + quote(p)
	code, err := s.exec(ctx, cmd, bytes.NewReader(data), nil, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("ssh: write %s failed with exit %d", path, code)
	}
	return nil
}

func (s *session) Stat(ctx context.Context, path string) (fs.FileInfo, error) {
	p, err := s.resolve(ctx, path)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	// POSIX test + wc -c avoids GNU/BSD stat flag differences.
	script := fmt.Sprintf("if [ -e %s ]; then if [ -d %s ]; then printf 'd '; else printf 'f '; fi; wc -c < %s; else exit 3; fi",
		quote(p), quote(p), quote(p))
	code, err := s.exec(ctx, script, nil, &out, nil)
	if err != nil {
		return nil, err
	}
	if code == 3 {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	if code != 0 {
		return nil, fmt.Errorf("ssh: stat %s failed with exit %d", path, code)
	}
	fields := strings.Fields(out.String())
	if len(fields) != 2 {
		return nil, fmt.Errorf("ssh: unexpected stat output for %s", path)
	}
	size, _ := strconv.ParseInt(fields[1], 10, 64)
	return fileInfo{name: filepath.Base(p), size: size, isDir: fields[0] == "d"}, nil
}

func (s *session) ReadDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	p, err := s.resolve(ctx, path)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	code, err := s.exec(ctx, "ls -1A "+quote(p), nil, &out, nil)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, fmt.Errorf("%w: %s", environment.ErrNotFound, path)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil, nil
	}
	sort.Strings(lines)
	entries := make([]fs.DirEntry, 0, len(lines))
	for _, name := range lines {
		isDir := false
		if info, err := s.Stat(ctx, joinRemote(p, name)); err == nil {
			isDir = info.IsDir()
		}
		entries = append(entries, dirEntry{name: name, isDir: isDir})
	}
	return entries, nil
}

func (s *session) Remove(ctx context.Context, path string) error {
	p, err := s.resolve(ctx, path)
	if err != nil {
		return err
	}
	if cleanRemote(p) == cleanRemote(s.root) {
		return errors.New("ssh: refusing to remove workspace root")
	}
	code, err := s.exec(ctx, "rm -rf -- "+quote(p), nil, nil, nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("ssh: remove %s failed with exit %d", path, code)
	}
	return nil
}

func (s *session) RunCommand(ctx context.Context, spec environment.CommandSpec) (environment.CommandResult, error) {
	if err := s.checkOpen(ctx); err != nil {
		return environment.CommandResult{}, err
	}
	if spec.Path == "" {
		return environment.CommandResult{}, errors.New("ssh: command path is required")
	}
	dir := s.root
	if spec.Dir != "" {
		dir = joinRemote(s.root, spec.Dir)
	}
	var cmd strings.Builder
	cmd.WriteString("cd " + quote(dir) + " && ")
	for k, v := range spec.Env {
		if !validEnvKey(k) {
			return environment.CommandResult{}, fmt.Errorf("ssh: invalid env var name %q", k)
		}
		cmd.WriteString(k + "=" + quote(v) + " ")
	}
	cmd.WriteString("exec " + quote(spec.Path))
	for _, a := range spec.Args {
		cmd.WriteString(" " + quote(a))
	}

	var stdin *bytes.Reader
	if len(spec.Stdin) > 0 {
		stdin = bytes.NewReader(spec.Stdin)
	} else {
		stdin = bytes.NewReader(nil)
	}
	var stdout, stderr bytes.Buffer
	code, err := s.exec(ctx, cmd.String(), stdin, &stdout, &stderr)
	return environment.CommandResult{
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
		ExitCode: code,
	}, err
}

func (s *session) exec(ctx context.Context, cmd string, stdin *bytes.Reader, stdout, stderr *bytes.Buffer) (int, error) {
	if err := s.ensure(ctx); err != nil {
		return -1, err
	}
	return s.execRaw(ctx, cmd, stdin, stdout, stderr)
}

func (s *session) execRaw(ctx context.Context, cmd string, stdin *bytes.Reader, stdout, stderr *bytes.Buffer) (int, error) {
	sess, err := s.client.NewSession()
	if err != nil {
		return -1, err
	}
	defer func() { _ = sess.Close() }()
	if stdin != nil {
		sess.Stdin = stdin
	}
	if stdout != nil {
		sess.Stdout = stdout
	}
	if stderr != nil {
		sess.Stderr = stderr
	}
	err = sess.Start(cmd)
	if err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- sess.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		var exitErr *xssh.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitStatus(), nil
		}
		return -1, err
	case <-ctx.Done():
		_ = sess.Close()
		return -1, ctx.Err()
	}
}

func (s *session) Close(_ context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	owned := s.owned
	s.mu.Unlock()
	if owned != nil {
		return owned.Close()
	}
	return nil
}

func (s *session) RegisterTools(ctx context.Context, reg *capability.Registry) ([]string, error) {
	return s.registerTools(ctx, reg)
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func quote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func joinRemote(root, rel string) string {
	p, err := resolveRemote(root, rel)
	if err != nil {
		return cleanRemote(rel)
	}
	return p
}

func resolveRemote(root, rel string) (string, error) {
	cleanRoot := cleanRemote(root)
	target := cleanRoot
	if rel != "" && rel != "." {
		if strings.HasPrefix(rel, "/") {
			target = cleanRemote(rel)
		} else {
			target = cleanRemote(cleanRoot + "/" + rel)
		}
	}
	if target != cleanRoot && !strings.HasPrefix(target, strings.TrimSuffix(cleanRoot, "/")+"/") {
		return "", fmt.Errorf("%w: %s outside %s", environment.ErrPathEscape, rel, cleanRoot)
	}
	return target, nil
}

func cleanRemote(p string) string {
	return filepath.ToSlash(filepath.Clean(p))
}

func splitHostPort(addr string) (string, string, error) {
	idx := strings.LastIndex(addr, ":")
	if idx < 0 {
		return "", "", errors.New("no port")
	}
	return addr[:idx], addr[idx+1:], nil
}

type fileInfo struct {
	name  string
	size  int64
	isDir bool
}

func (f fileInfo) Name() string { return f.name }
func (f fileInfo) Size() int64  { return f.size }
func (f fileInfo) Mode() fs.FileMode {
	if f.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (f fileInfo) ModTime() (t time.Time) { return }
func (f fileInfo) IsDir() bool            { return f.isDir }
func (f fileInfo) Sys() any               { return nil }

type dirEntry struct {
	name  string
	isDir bool
}

func (d dirEntry) Name() string { return d.name }
func (d dirEntry) IsDir() bool  { return d.isDir }
func (d dirEntry) Type() fs.FileMode {
	if d.isDir {
		return fs.ModeDir
	}
	return 0
}
func (d dirEntry) Info() (fs.FileInfo, error) {
	return fileInfo{name: d.name, isDir: d.isDir}, nil
}

var _ environment.FileAccess = (*session)(nil)
var _ environment.CommandRunner = (*session)(nil)
var _ environment.ToolRegistrar = (*session)(nil)
