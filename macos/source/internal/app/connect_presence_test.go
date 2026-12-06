package app

import (
	"context"
	"testing"
)

// Brief's explicit writes connect without announcing the linked device as
// available, so the user's phone keeps its notifications.
func TestConnectWithoutAvailablePresenceSendsNoPresence(t *testing.T) {
	a := newTestApp(t)
	f := newFakeWA()
	a.wa = f
	if err := a.ConnectWithoutAvailablePresence(context.Background()); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if len(f.presenceCalls) != 0 {
		t.Fatalf("presence calls = %v", f.presenceCalls)
	}
}

func TestDefaultConnectStillSendsInitialAvailablePresence(t *testing.T) {
	a := newTestApp(t)
	f := newFakeWA()
	a.wa = f
	if err := a.Connect(context.Background(), false, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if len(f.presenceCalls) != 1 {
		t.Fatalf("presence calls = %v", f.presenceCalls)
	}
}
