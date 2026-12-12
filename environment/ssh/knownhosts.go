package ssh

import (
	"errors"
	"fmt"
	"net"
	"os"

	xssh "golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// knownHostsCallback wraps knownhosts.New and turns a missing known_hosts
// file into an actionable error instead of silently trusting the host.
func knownHostsCallback(path string) (xssh.HostKeyCallback, error) {
	cb, err := knownhosts.New(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("ssh: known_hosts not found at %s; set HostKeyCallback explicitly", path)
		}
		return nil, err
	}
	return func(hostname string, remote net.Addr, key xssh.PublicKey) error {
		return cb(hostname, remote, key)
	}, nil
}
