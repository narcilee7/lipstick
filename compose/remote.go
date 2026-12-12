package compose

// Remote harness execution: the engine runs on an SSH host, not locally.
//
// This is the "cloud harness" slice: the process boundary moves, the protocol
// does not. The local ssh client becomes the harness process (its stdin/stdout
// are the remote engine's streams), which keeps every driver unchanged.
//
// What is deliberately not here: the MCP tool bridge. The ingress is a local
// Unix socket; a remote harness cannot reach it. Declaring remote placement
// therefore drops the tool catalog and says so in the loss report instead of
// advertising tools that answer with connection errors.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/ssh"
	"github.com/lipstick-dev/lipstick/harness"
	"github.com/lipstick-dev/lipstick/resource/binder"
)

// sshWrapper rewrites the harness command into an ssh invocation. The engine
// is addressed by name (like container placement): the host binary path does
// not exist on the remote.
func sshWrapper(cfg *agent.SSHEnvironment, remoteDir string, remote remoteOptions) (harness.ProcessWrapper, error) {
	sshBin, err := exec.LookPath("ssh")
	if err != nil {
		return nil, fmt.Errorf("placement ssh: ssh client not found: %w", err)
	}
	if cfg == nil || cfg.Addr == "" || cfg.User == "" {
		return nil, fmt.Errorf("placement ssh: an ssh environment with addr and user is required")
	}
	known := expandHome(cfg.KnownHostsFile)
	if known == "" {
		home, herr := os.UserHomeDir()
		if herr != nil {
			return nil, fmt.Errorf("placement ssh: locate known_hosts: %w", herr)
		}
		known = filepath.Join(home, ".ssh", "known_hosts")
	}
	base := []string{"-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + known}
	if key := expandHome(cfg.KeyFile); key != "" {
		base = append(base, "-i", key)
	}
	if remote.TunnelPort > 0 {
		// Remote-loopback port forwarding: the engine reaches the local MCP
		// HTTP ingress at the same port on its own loopback.
		base = append(base, "-R", fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", remote.TunnelPort, remote.TunnelPort))
	}
	base = append(base, cfg.User+"@"+cfg.Addr, "--")

	return func(cmd *exec.Cmd) (*exec.Cmd, func(), error) {
		name := filepath.Base(cmd.Path)
		var cmdline strings.Builder
		fmt.Fprintf(&cmdline, "cd %s && ", shQuote(remoteDir))
		env := append([]string{}, cmd.Env...)
		if remote.Token != "" {
			env = append(env, "LIPSTICK_MCP_TOKEN="+remote.Token)
		}
		if len(env) > 0 {
			cmdline.WriteString("env ")
			for _, kv := range env {
				if i := strings.IndexByte(kv, '='); i > 0 {
					fmt.Fprintf(&cmdline, "%s=%s ", kv[:i], shQuote(kv[i+1:]))
				}
			}
		}
		cmdline.WriteString(name)
		for _, arg := range cmd.Args[1:] {
			cmdline.WriteString(" ")
			cmdline.WriteString(shQuote(arg))
		}

		out := exec.Command(sshBin, append(append([]string{}, base...), cmdline.String())...)
		out.Stdin = cmd.Stdin
		out.Stdout = cmd.Stdout
		out.Stderr = cmd.Stderr
		// The ssh process itself does not need the harness environment; it is
		// carried inside the remote command above.
		out.Env = nil
		return out, func() {}, nil
	}, nil
}

// projectRemote writes the binder plan onto the remote workspace over the same
// SSH configuration. The local projection still happens for audit, but the
// remote copy is what the engine will actually read.
func projectRemote(ctx context.Context, cfg *agent.SSHEnvironment, plan binder.Plan) error {
	methods, err := sshAuth(cfg)
	if err != nil {
		return err
	}
	hostKey, err := ssh.HostKey(cfg.KnownHostsFile)
	if err != nil {
		return err
	}
	env := ssh.New(ssh.Options{
		Name:            "placement",
		Addr:            cfg.Addr,
		User:            cfg.User,
		Auth:            methods,
		HostKeyCallback: hostKey,
		Root:            cfg.Root,
	})
	sess, err := env.Open(ctx, environment.SessionSpec{ID: "placement"})
	if err != nil {
		return err
	}
	defer func() {
		_ = sess.Close(context.Background())
		_ = env.Close(context.Background())
	}()

	fa, ok := sess.(environment.FileAccess)
	if !ok {
		return fmt.Errorf("placement ssh: environment does not provide file access")
	}
	for _, f := range plan.Files {
		if err := fa.WriteFile(ctx, f.RelPath, f.Content, 0o644); err != nil {
			return fmt.Errorf("placement ssh: project %s: %w", f.RelPath, err)
		}
	}
	return nil
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func expandHome(p string) string {
	if p == "" || !strings.HasPrefix(p, "~") {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, strings.TrimPrefix(p, "~"))
}
