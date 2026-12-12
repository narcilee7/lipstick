package browser

import (
	"strings"
	"testing"
)

func TestChromeCandidatesByOS(t *testing.T) {
	env := func(k string) string {
		switch k {
		case "PROGRAMFILES":
			return `C:\Program Files`
		case "PROGRAMFILES(X86)":
			return `C:\Program Files (x86)`
		case "LOCALAPPDATA":
			return `C:\Users\dev\AppData\Local`
		}
		return ""
	}

	win := chromeCandidates("windows", env, `C:\Users\dev`)
	joined := strings.Join(win, "\n")
	for _, want := range []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Users\dev\AppData\Local\Google\Chrome\Application\chrome.exe`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("windows candidates missing %s:\n%s", want, joined)
		}
	}

	mac := chromeCandidates("darwin", env, "/Users/dev")
	if len(mac) == 0 || mac[0] != "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" {
		t.Errorf("darwin candidates = %v", mac)
	}

	if got := chromeCandidates("linux", env, "/home/dev"); len(got) != 0 {
		t.Errorf("linux should rely on PATH lookup, got %v", got)
	}
}
