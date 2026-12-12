package host

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/lipstick-dev/lipstick/internal/runwatch"
)

func TestChargeStopsPastTheSessionLimit(t *testing.T) {
	h := &Host{cfg: Config{SessionTokenLimit: 10}}
	s := &Session{host: h}
	if _, over := s.charge(4); over {
		t.Fatal("a charge under the ceiling stopped the run")
	}
	reason, over := s.charge(7)
	if !over || !strings.Contains(reason, "session token limit reached (11 > 10)") {
		t.Fatalf("over=%v reason=%q", over, reason)
	}
	if _, again := s.charge(1); again {
		t.Fatal("a later charge fired the brake a second time")
	}
}

func TestChargeStopsPastTheDailyLimit(t *testing.T) {
	total := 0
	h := &Host{cfg: Config{
		DailyTokenLimit: 10,
		AddDaily: func(n int) (int, error) {
			total += n
			return total, nil
		},
	}}
	s := &Session{host: h}
	if _, over := s.charge(6); over {
		t.Fatal("a charge under the daily ceiling stopped the run")
	}
	reason, over := s.charge(6)
	if !over || !strings.Contains(reason, "daily token limit reached (12 > 10)") {
		t.Fatalf("over=%v reason=%q", over, reason)
	}
}

func TestChargeStopsWhenTheLedgerFails(t *testing.T) {
	h := &Host{cfg: Config{
		DailyTokenLimit: 10,
		AddDaily: func(int) (int, error) {
			return 0, errors.New("disk")
		},
		OnError: func(error) {},
	}}
	s := &Session{host: h}
	reason, over := s.charge(1)
	if !over || !strings.Contains(reason, "could not be recorded") {
		t.Fatalf("over=%v reason=%q", over, reason)
	}
}

// Once the ceiling stops a run, the stream ends because we ended it. That end
// must not surface as a second, vaguer error ("run ended: event stream
// ended"), which reads like a harness failure and buries the specific reason
// the reader needs.
func TestBudgetStopDoesNotDoubleReportTheStreamEnd(t *testing.T) {
	h := &Host{cfg: Config{SessionTokenLimit: 10}}
	s := &Session{host: h}
	if _, over := s.charge(11); !over {
		t.Fatal("ceiling not crossed")
	}
	if !s.endedByBudget(runwatchErrStreamEnded()) {
		t.Fatal("the budget stop was reported as a harness failure")
	}

	// A stream that ends for its own reasons is still a failure worth
	// reporting, ceiling or not.
	other := &Session{host: h}
	if other.endedByBudget(runwatchErrStreamEnded()) {
		t.Fatal("a run that never hit the ceiling swallowed its stream end")
	}
	if s.endedByBudget(context.Canceled) {
		t.Fatal("an unrelated error was treated as the budget stop")
	}
}

func runwatchErrStreamEnded() error {
	// Wrapped the way the run handle returns it, to prove the check is not
	// string-based.
	return fmt.Errorf("run: %w", runwatch.ErrStreamEnded)
}
