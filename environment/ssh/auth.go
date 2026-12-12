package ssh

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	xssh "golang.org/x/crypto/ssh"
)

// KeyAuth loads a private key file into SSH auth methods. Encrypted keys are
// supported when the passphrase is provided; an empty passphrase means the key
// is unencrypted.
func KeyAuth(keyFile, passphrase string) ([]xssh.AuthMethod, error) {
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("ssh: read key %s: %w", keyFile, err)
	}
	var signer xssh.Signer
	if passphrase != "" {
		signer, err = xssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
	} else {
		signer, err = xssh.ParsePrivateKey(data)
	}
	if err != nil {
		return nil, fmt.Errorf("ssh: parse key %s: %w", keyFile, err)
	}
	return []xssh.AuthMethod{xssh.PublicKeys(signer)}, nil
}

// HostKey builds a known_hosts callback. An empty path uses
// ~/.ssh/known_hosts; a missing file is an error, never "trust everything".
func HostKey(path string) (xssh.HostKeyCallback, error) {
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("ssh: locate known_hosts: %w", err)
		}
		path = filepath.Join(home, ".ssh", "known_hosts")
	}
	return knownHostsCallback(path)
}

// ErrNoAuth is returned when an SSH environment has no key file. Implicit agent
// auth is deliberately not used: the agent's identity would depend on the
// daemon's environment instead of the definition.
var ErrNoAuth = errors.New("ssh: no auth method: set key_file")
