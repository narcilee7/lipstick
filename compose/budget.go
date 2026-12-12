package compose

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lipstick-dev/lipstick/state"
)

// dailyAdder keeps one integer per UTC day under the state directory. The
// file is the day's cumulative input plus output tokens for one agent.
// lipstick does not bill; the number only exists so a ceiling can stop a run.
func dailyAdder(stateDir, agent string) func(int) (int, error) {
	dir := filepath.Join(stateDir, "usage", state.Sanitize(agent))
	var mu sync.Mutex
	return func(n int) (int, error) {
		if n <= 0 {
			return 0, nil
		}
		mu.Lock()
		defer mu.Unlock()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return 0, err
		}
		path := filepath.Join(dir, time.Now().UTC().Format("2006-01-02"))
		total := 0
		data, err := os.ReadFile(path)
		if err == nil {
			total, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		} else if !os.IsNotExist(err) {
			return 0, err
		}
		total += n
		if err := os.WriteFile(path, []byte(strconv.Itoa(total)), 0o600); err != nil {
			return 0, err
		}
		return total, nil
	}
}
