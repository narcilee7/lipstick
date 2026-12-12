package container

import (
	"strings"
	"testing"
)

func TestDockerEnv(t *testing.T) {
	if env := dockerEnv(""); env != nil {
		t.Fatalf("local docker env = %v, want nil (inherit)", env)
	}
	env := dockerEnv("ssh://deploy@cloud-host")
	found := false
	for _, kv := range env {
		if kv == "DOCKER_HOST=ssh://deploy@cloud-host" {
			found = true
		}
	}
	if !found {
		t.Fatalf("DOCKER_HOST missing from %v", env)
	}
	// The host environment is preserved for PATH/HOME/certs.
	if !strings.Contains(strings.Join(env, "\x00"), "PATH=") {
		t.Fatalf("host environment was dropped: %v", env)
	}
}
