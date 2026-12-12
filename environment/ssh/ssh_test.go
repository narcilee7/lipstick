package ssh_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	xssh "golang.org/x/crypto/ssh"

	"github.com/lipstick-dev/lipstick/capability"
	"github.com/lipstick-dev/lipstick/environment"
	"github.com/lipstick-dev/lipstick/environment/conformance"
	envssh "github.com/lipstick-dev/lipstick/environment/ssh"
)

func TestSSHConformance(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("test SSH server executes commands via POSIX sh")
	}
	addr, clientKey := startTestSSHServer(t)
	conformance.RunEnvironmentSuite(t, func(t *testing.T) environment.Environment {
		return envssh.New(envssh.Options{
			Name: "test-ssh",
			Addr: addr,
			User: "tester",
			Auth: []xssh.AuthMethod{xssh.PublicKeys(clientKey)},
			Root: t.TempDir(),
			HostKeyCallback: xssh.HostKeyCallback(func(_ string, _ net.Addr, _ xssh.PublicKey) error {
				return nil
			}),
		})
	})
}

func TestSSHTools(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("test SSH server executes commands via POSIX sh")
	}
	addr, clientKey := startTestSSHServer(t)
	ctx := context.Background()
	root := t.TempDir()
	env := envssh.New(envssh.Options{
		Addr: addr, User: "tester",
		Auth: []xssh.AuthMethod{xssh.PublicKeys(clientKey)},
		Root: root,
		HostKeyCallback: func(_ string, _ net.Addr, _ xssh.PublicKey) error {
			return nil
		},
	})
	defer func() { _ = env.Close(ctx) }()
	sess, err := env.Open(ctx, environment.SessionSpec{})
	if err != nil {
		t.Fatal(err)
	}
	reg := capability.NewRegistry()
	binding, err := environment.BindTools(ctx, sess, reg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = binding.Close() }()

	res, err := reg.Call(ctx, "ssh_write", json.RawMessage(`{"path":"remote.txt","content":"via ssh"}`))
	if err != nil || res.IsError {
		t.Fatalf("ssh_write: %+v %v", res, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "remote.txt")); err != nil || string(data) != "via ssh" {
		t.Fatalf("file on disk = %q, err=%v", data, err)
	}
	res, err = reg.Call(ctx, "ssh_exec", json.RawMessage(`{"command":"cat","args":["remote.txt"]}`))
	if err != nil || !strings.Contains(res.Content[0].Text, "via ssh") {
		t.Fatalf("ssh_exec: %+v %v", res, err)
	}
}

func startTestSSHServer(t *testing.T) (string, xssh.Signer) {
	t.Helper()
	hostSigner := newTestSigner(t)
	clientSigner := newTestSigner(t)
	authorized := clientSigner.PublicKey()

	cfg := &xssh.ServerConfig{
		PublicKeyCallback: func(_ xssh.ConnMetadata, key xssh.PublicKey) (*xssh.Permissions, error) {
			if string(key.Marshal()) != string(authorized.Marshal()) {
				return nil, os.ErrPermission
			}
			return nil, nil
		},
	}
	cfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSSHConn(conn, cfg)
		}
	}()
	return ln.Addr().String(), clientSigner
}

func newTestSigner(t *testing.T) xssh.Signer {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := xssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func serveSSHConn(netConn net.Conn, cfg *xssh.ServerConfig) {
	sconn, chans, reqs, err := xssh.NewServerConn(netConn, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sconn.Close() }()
	go xssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(xssh.UnknownChannelType, "only session channels")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func(ch xssh.Channel, reqs <-chan *xssh.Request) {
			defer func() { _ = ch.Close() }()
			for req := range reqs {
				if req.Type != "exec" {
					_ = req.Reply(false, nil)
					continue
				}
				var payload struct {
					Command string
				}
				if err := xssh.Unmarshal(req.Payload, &payload); err != nil {
					_ = req.Reply(false, nil)
					continue
				}
				_ = req.Reply(true, nil)
				code := runShell(payload.Command, ch)
				_, _ = ch.SendRequest("exit-status", false, []byte{0, 0, 0, byte(code)})
				return
			}
		}(ch, chReqs)
	}
}

func runShell(script string, ch xssh.Channel) int {
	cmd := exec.Command("sh", "-c", script)
	cmd.Stdin = ch
	cmd.Stdout = ch
	cmd.Stderr = ch.Stderr()
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode()
		}
		return 1
	}
	return 0
}

// Opening an SSH session must not dial: a dead bastion should surface when a
// tool actually needs it, not prevent the agent from starting.
func TestOpenDefersDial(t *testing.T) {
	ctx := context.Background()
	env := envssh.New(envssh.Options{
		Name:            "lazy",
		Addr:            "127.0.0.1:1",
		User:            "nobody",
		Auth:            []xssh.AuthMethod{xssh.Password("x")},
		HostKeyCallback: xssh.InsecureIgnoreHostKey(), // explicit: local test only
		ToolPrefix:      "lazy",
	})
	sess, err := env.Open(ctx, environment.SessionSpec{ID: "lazy"})
	if err != nil {
		t.Fatalf("Open dialed: %v", err)
	}
	defer func() { _ = sess.Close(ctx) }()

	reg := capability.NewRegistry()
	if _, err := environment.BindTools(ctx, sess, reg); err != nil {
		t.Fatalf("binding tools dialed: %v", err)
	}
	res, err := reg.Call(ctx, "lazy__ssh_exec", json.RawMessage(`{"command":"true"}`))
	if err != nil {
		t.Fatalf("call: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected an in-band connection error, got %+v", res)
	}
}
