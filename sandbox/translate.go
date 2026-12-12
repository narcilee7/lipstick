package sandbox

import (
	"fmt"
	"sync"
)

// Translator converts a canonical sandbox policy into a harness-native
// configuration fragment. Hosts merge the returned map into the harness's
// settings/config during resource binding.
type Translator func(policy Policy, workDir string) (map[string]any, error)

var (
	translatorsMu sync.RWMutex
	translators   = map[string]Translator{
		"codex":  TranslateCodex,
		"claude": TranslateClaude,
	}
)

// RegisterTranslator installs a translator for a harness driver name. It is
// intended for driver packages that own their native sandbox schema.
func RegisterTranslator(harness string, fn Translator) {
	translatorsMu.Lock()
	defer translatorsMu.Unlock()
	translators[harness] = fn
}

// Translate converts policy into harness-native configuration. The harness's
// runtime must advertise CapabilitySet.SandboxPolicyInjection before a host
// relies on this path instead of host-level wrapping.
func Translate(harness string, policy Policy, workDir string) (map[string]any, error) {
	translatorsMu.RLock()
	fn, ok := translators[harness]
	translatorsMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: no translator for harness %q", ErrUnsupported, harness)
	}
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	return fn(policy, workDir)
}

// TranslateCodex maps policy onto Codex app-server's sandboxPolicy shape.
func TranslateCodex(policy Policy, workDir string) (map[string]any, error) {
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	switch cp.Filesystem {
	case FilesystemReadOnly:
		return map[string]any{
			"mode":            "read-only",
			"network_access":  cp.Network != NetworkOff,
			"network_domains": cp.Allowlist,
		}, nil
	case FilesystemWorkspaceWrite:
		roots, err := cp.WritableRoots(workDir)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"mode":            "workspace-write",
			"writable_roots":  roots,
			"network_access":  cp.Network != NetworkOff,
			"network_domains": cp.Allowlist,
			"readonly_paths":  cp.ReadOnlyPaths,
		}, nil
	case FilesystemFullAccess:
		return map[string]any{
			"mode":            "danger-full-access",
			"network_access":  cp.Network != NetworkOff,
			"network_domains": cp.Allowlist,
		}, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrInvalidPolicy, cp.Filesystem)
}

// TranslateClaude maps policy onto Claude Code's settings sandbox block
// (Anthropic Sandbox Runtime).
func TranslateClaude(policy Policy, workDir string) (map[string]any, error) {
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	sandboxCfg := map[string]any{
		"enabled": cp.Filesystem != FilesystemFullAccess || cp.Network != NetworkOn,
	}
	fsCfg := map[string]any{}
	switch cp.Filesystem {
	case FilesystemReadOnly:
		fsCfg["allowWrite"] = []string{}
	case FilesystemWorkspaceWrite:
		roots, err := cp.WritableRoots(workDir)
		if err != nil {
			return nil, err
		}
		fsCfg["allowWrite"] = roots
		fsCfg["denyWrite"] = cp.ReadOnlyPaths
	case FilesystemFullAccess:
		fsCfg["allowWrite"] = []string{"/"}
	}
	sandboxCfg["filesystem"] = fsCfg
	netCfg := map[string]any{
		"allowLocalBinding": false,
	}
	switch cp.Network {
	case NetworkOff:
		netCfg["allowedDomains"] = []string{}
	case NetworkAllowlist:
		netCfg["allowedDomains"] = cp.Allowlist
	case NetworkOn:
		netCfg["allowedDomains"] = []string{"*"}
	}
	sandboxCfg["network"] = netCfg
	return map[string]any{"sandbox": sandboxCfg}, nil
}
