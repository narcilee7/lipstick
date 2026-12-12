package mem_test

import (
	"testing"

	"github.com/lipstick-dev/lipstick/storage"
	"github.com/lipstick-dev/lipstick/storage/conformance"
	"github.com/lipstick-dev/lipstick/storage/mem"
)

func TestEventLog(t *testing.T) {
	conformance.RunEventLogSuite(t, func() storage.EventLog {
		return mem.NewEventLog()
	})
}
