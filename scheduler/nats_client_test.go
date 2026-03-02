package scheduler

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestNewNATSClient(t *testing.T) {
	cfg := DefaultNATSConfig()
	c := NewNATSClient(cfg)

	if c == nil {
		t.Fatal("NewNATSClient returned nil")
	}
	if c.Conn() != nil {
		t.Error("Conn() should be nil before Connect")
	}
	if c.JS() != nil {
		t.Error("JS() should be nil before Connect")
	}
	if c.KVAgents() != nil {
		t.Error("KVAgents() should be nil before Connect")
	}
	if c.KVHosts() != nil {
		t.Error("KVHosts() should be nil before Connect")
	}
	if c.config.URL != cfg.URL {
		t.Errorf("config.URL = %q, want %q", c.config.URL, cfg.URL)
	}
}

func TestNATSClient_ConnectRequiresServer(t *testing.T) {
	// Skip when a NATS server is actually running or when explicitly skipped.
	if os.Getenv("NATS_URL") != "" {
		t.Skip("NATS_URL set — skipping negative connection test")
	}

	cfg := DefaultNATSConfig()
	// Use a port that is almost certainly not listening.
	cfg.URL = "nats://127.0.0.1:14223"
	c := NewNATSClient(cfg)

	err := c.Connect(context.Background())
	if err == nil {
		_ = c.Close()
		t.Fatal("Connect should fail without a running NATS server")
	}
	if !strings.Contains(err.Error(), "nats connect") {
		t.Errorf("unexpected error message: %v", err)
	}
}
