package browser

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// DetectChrome locates a Chrome/Chromium/Edge binary using OS-standard
// install locations and PATH. Browser binaries are rarely on PATH on macOS
// (/Applications) and Windows (Program Files).
func DetectChrome() (string, error) {
	home, _ := os.UserHomeDir()
	for _, p := range chromeCandidates(runtime.GOOS, os.Getenv, home) {
		if isExecutable(p) {
			return p, nil
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("browser: Chrome/Chromium not found in standard locations or PATH; set browser.Options.ExecPath or CDPURL")
}

func chromeCandidates(goos string, getenv func(string) string, home string) []string {
	var candidates []string
	switch goos {
	case "darwin":
		for _, app := range []string{"Google Chrome", "Chromium", "Microsoft Edge"} {
			candidates = append(candidates,
				"/Applications/"+app+".app/Contents/MacOS/"+app,
				filepath.Join(home, "Applications", app+".app/Contents/MacOS/"+app),
			)
		}
	case "windows":
		for _, root := range []string{getenv("PROGRAMFILES"), getenv("PROGRAMFILES(X86)"), getenv("LOCALAPPDATA")} {
			if root == "" {
				continue
			}
			root = strings.TrimRight(root, `/\`)
			for _, rel := range []string{
				`Google\Chrome\Application\chrome.exe`,
				`Chromium\Application\chrome.exe`,
				`Microsoft\Edge\Application\msedge.exe`,
			} {
				candidates = append(candidates, root+`\`+rel)
			}
		}
	}
	return candidates
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode().Perm()&0o111 != 0
}
