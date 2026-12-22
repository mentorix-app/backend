package main

import (
	"testing"
	"time"

	"mentorix-backend/internal/notification"
)

// Render kills the process 30 seconds after SIGTERM.
func TestShutdownBudget(t *testing.T) {
	if workerCloseTTL < notification.DeliveryBudget {
		t.Errorf("worker close budget %v is shorter than one delivery %v", workerCloseTTL, notification.DeliveryBudget)
	}
	if total := shutdownTTL + workerCloseTTL + notification.CloseGrace; total >= 30*time.Second {
		t.Errorf("shutdown can take %v, want under 30s", total)
	}
}
