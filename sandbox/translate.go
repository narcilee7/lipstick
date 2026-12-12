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

// TranslateCodex maps policy onto Codex app-server's SandboxPolicy shape, as
// published by `codex app-server generate-json-schema`:
//
//	{"type":"readOnly","networkAccess":bool}
//	{"type":"workspaceWrite","networkAccess":bool,"writableRoots":[abs...]}
//	{"type":"dangerFullAccess"}
//
// There is no domain allowlist in that shape (network access is a boolean), so
// NetworkAllowlist is ErrUnsupported rather than silently downgraded to "on".
// ReadOnlyPaths cannot be expressed either; Codex protects .git itself under
// workspaceWrite, which is the restriction that matters in practice.
func TranslateCodex(policy Policy, workDir string) (map[string]any, error) {
	cp, err := policy.Canonical(workDir)
	if err != nil {
		return nil, err
	}
	if cp.Network == NetworkAllowlist {
		return nil, fmt.Errorf("%w: codex sandboxPolicy has no domain allowlist (networkAccess is a boolean); use host enforcement for domain rules", ErrUnsupported)
	}
	network := cp.Network == NetworkOn
	switch cp.Filesystem {
	case FilesystemReadOnly:
		return map[string]any{"type": "readOnly", "networkAccess": network}, nil
	case FilesystemWorkspaceWrite:
		roots, err := cp.WritableRoots(workDir)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"type":          "workspaceWrite",
			"networkAccess": network,
			"writableRoots": roots,
		}, nil
	case FilesystemFullAccess:
		return map[string]any{"type": "dangerFullAccess"}, nil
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
