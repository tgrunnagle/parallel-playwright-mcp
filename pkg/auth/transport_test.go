package auth

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tgrunnagle/parallel-playwright-mcp/pkg/auth/authtest"
)

func TestCappedBody(t *testing.T) {
	const limit = 16
	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{"under the limit", limit - 1, false},
		{"exactly the limit", limit, false},
		{"one byte over", limit + 1, true},
		{"far over", 10 * limit, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &countingReader{r: bytes.NewReader(bytes.Repeat([]byte("x"), tt.size))}
			body := &cappedBody{ReadCloser: io.NopCloser(src), remaining: limit, limit: limit}
			got, err := io.ReadAll(body)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "16-byte limit") {
					t.Fatalf("ReadAll() error = %v, want one naming the 16-byte limit", err)
				}
				if len(got) != limit {
					t.Errorf("read %d bytes before the error, want %d", len(got), limit)
				}
				if _, again := body.Read(make([]byte, 4)); again == nil {
					t.Error("a read after the limit error succeeded")
				}
			} else if err != nil || len(got) != tt.size {
				t.Fatalf("ReadAll() = %d bytes, %v; want %d bytes, nil", len(got), err, tt.size)
			}
			if n := src.n.Load(); n > limit+1 {
				t.Errorf("read %d bytes from the source, want at most %d", n, limit+1)
			}
		})
	}
}

// TestVerifierJWKSBodyCap checks that a key set larger than maxResponseBytes
// is a failed load, read no further than the cap, and that a large key set
// under the cap still loads.
func TestVerifierJWKSBodyCap(t *testing.T) {
	t.Run("over the cap", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		iss.SetJWKSPadding(2 << 20)
		v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})
		read := countBodies(t, v)

		_, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud"))
		if !errors.Is(err, ErrKeysUnavailable) {
			t.Fatalf("Verify() error = %v, want ErrKeysUnavailable", err)
		}
		if want := "exceeds the 1048576-byte limit"; !strings.Contains(err.Error(), want) {
			t.Errorf("Verify() error = %v, want it to say %q", err, want)
		}
		if iss.JWKSHits() != 1 {
			t.Errorf("key set requests = %d, want 1", iss.JWKSHits())
		}
		// The discovery document is small; the key set is read to the cap and
		// one byte past it, and no further.
		if n := read.Load(); n > maxResponseBytes+4096 {
			t.Errorf("read %d bytes of response bodies, want no more than the %d-byte cap plus the discovery document", n, maxResponseBytes)
		}
	})

	t.Run("under the cap", func(t *testing.T) {
		iss := authtest.NewIssuer(t)
		iss.SetJWKSPadding(maxResponseBytes / 2)
		v := NewVerifier(t.Context(), []IssuerConfig{{Issuer: iss.URL(), Audiences: []string{"aud"}}}, Options{})
		if _, err := v.Verify(t.Context(), iss.Token(t, "alice", "aud")); err != nil {
			t.Fatalf("Verify() error = %v", err)
		}
	})
}

// countBodies makes v's transport count the bytes it reads from each response
// body under the cap, and returns the running total.
func countBodies(t *testing.T, v *Verifier) *atomic.Int64 {
	t.Helper()
	capped, ok := v.client.Transport.(*cappedTransport)
	if !ok {
		t.Fatalf("verifier transport = %T, want *cappedTransport", v.client.Transport)
	}
	total := &atomic.Int64{}
	capped.base = countingTransport{base: capped.base, n: total}
	return total
}

type countingTransport struct {
	base http.RoundTripper
	n    *atomic.Int64
}

func (c countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{&countingReader{r: resp.Body, shared: c.n}, resp.Body}
	return resp, nil
}

// countingReader counts the bytes read through it in n, and in shared when set.
type countingReader struct {
	r      io.Reader
	n      atomic.Int64
	shared *atomic.Int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	if c.shared != nil {
		c.shared.Add(int64(n))
	}
	return n, err
}
