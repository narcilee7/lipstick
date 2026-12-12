package pipeline

import (
	"github.com/lipstick-dev/lipstick/agent"
	"github.com/lipstick-dev/lipstick/environment/ssh"

	xssh "golang.org/x/crypto/ssh"
)

// sshAuth composes the auth methods the declaration allows. Agent auth is not
// used implicitly: an agent reachable through SSH_AUTH_SOCK would make the
// agent's identity depend on the daemon's environment, which is not part of the
// definition and not auditable.
func sshAuth(s *agent.SSHEnvironment) ([]xssh.AuthMethod, error) {
	if s.KeyFile == "" {
		return nil, ssh.ErrNoAuth
	}
	return ssh.KeyAuth(s.KeyFile, "")
}
