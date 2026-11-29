package mcp

import (
	"testing"
	"time"
)

func TestFileStoreExpiryAndCap(t *testing.T) {
	now := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	fs := newFileStore(30*time.Minute, 10)
	fs.now = func() time.Time { return now }

	a, _, err := fs.put([]byte("aaaaaa"), "application/pdf", "a.pdf")
	if err != nil || fs.get(a) == nil {
		t.Fatalf("put/get: %v", err)
	}
	// Second file does not fit beside the first: the oldest is evicted.
	now = now.Add(time.Second)
	b, _, _ := fs.put([]byte("bbbbbb"), "application/pdf", "b.pdf")
	if fs.get(a) != nil || fs.get(b) == nil || fs.size != 6 {
		t.Fatalf("eviction: a=%v b=%v size=%d", fs.get(a) != nil, fs.get(b) != nil, fs.size)
	}
	if _, _, err := fs.put(make([]byte, 11), "application/pdf", "big.pdf"); err == nil {
		t.Fatal("file over the cap was stored")
	}
	now = now.Add(30 * time.Minute)
	if fs.get(b) != nil || fs.size != 0 {
		t.Fatal("expired file still served")
	}
}

func TestSnakeParam(t *testing.T) {
	for in, want := range map[string]string{"id": "id", "cycleId": "cycle_id", "party-id": "party_id", "paymentId": "payment_id"} {
		if got := snakeParam(in); got != want {
			t.Errorf("snakeParam(%q) = %q, want %q", in, got, want)
		}
	}
	got, _, err := fillPath("/api/v1/my-plan/invoices/:cycleId", map[string]any{"cycle_id": "c1"})
	if err != nil || got != "/api/v1/my-plan/invoices/c1" {
		t.Fatalf("fillPath: %q %v", got, err)
	}
	// camelCase arguments (existing tools) still work.
	got, _, err = fillPath("/api/v1/payroll/:id/payments/:paymentId", map[string]any{"id": "p", "paymentId": "x"})
	if err != nil || got != "/api/v1/payroll/p/payments/x" {
		t.Fatalf("fillPath camel: %q %v", got, err)
	}
}
