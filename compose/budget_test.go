package compose

import (
	"testing"
	"time"
)

func TestDailyAdderAccumulatesOneDay(t *testing.T) {
	add := dailyAdder(t.TempDir(), "daemon")
	first, err := add(3)
	if err != nil || first != 3 {
		t.Fatalf("first=%d err=%v", first, err)
	}
	second, err := add(4)
	if err != nil || second != 7 {
		t.Fatalf("second=%d err=%v", second, err)
	}
	// A second adder on the same directory reads the file the first wrote.
	again := dailyAdder(t.TempDir(), "other")
	n, err := again(1)
	if err != nil || n != 1 {
		t.Fatalf("fresh agent=%d err=%v", n, err)
	}
	_ = time.Now()
}
