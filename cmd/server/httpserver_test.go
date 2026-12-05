package main

import (
	"net/http"
	"testing"
	"time"
)

// TestNewHTTPServerDefaults checks the limits the server runs with: 10 s to
// send the headers, 30 s for the whole request, 120 s idle, 64 KiB of
// headers, and no write timeout.
func TestNewHTTPServerDefaults(t *testing.T) {
	handler := http.NewServeMux()
	srv := newHTTPServer("127.0.0.1:3000", handler, defaultHTTPLimits)

	if srv.Addr != "127.0.0.1:3000" {
		t.Errorf("Addr = %q, want 127.0.0.1:3000", srv.Addr)
	}
	if srv.Handler != handler {
		t.Error("Handler is not the handler passed in")
	}
	for _, c := range []struct {
		name      string
		got, want time.Duration
	}{
		{"ReadHeaderTimeout", srv.ReadHeaderTimeout, 10 * time.Second},
		{"ReadTimeout", srv.ReadTimeout, 30 * time.Second},
		{"IdleTimeout", srv.IdleTimeout, 120 * time.Second},
		{"WriteTimeout", srv.WriteTimeout, 0},
	} {
		if c.got != c.want {
			t.Errorf("%s = %s, want %s", c.name, c.got, c.want)
		}
	}
	if srv.MaxHeaderBytes != 64<<10 {
		t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, 64<<10)
	}
}
