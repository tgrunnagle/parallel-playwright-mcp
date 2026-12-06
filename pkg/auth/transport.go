package auth

import (
	"fmt"
	"io"
	"net/http"
)

// maxResponseBytes bounds every response body the verifier reads from an
// issuer: discovery documents and key sets alike.
const maxResponseBytes = 1 << 20

// cappedTransport is the verifier's transport. It hands back each response
// with a body that fails a read past limit bytes, so neither discovery nor
// jwkset, which decodes the key set without a bound of its own, can be made to
// read an issuer's response without end.
type cappedTransport struct {
	base  http.RoundTripper
	limit int64
}

func (t *cappedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &cappedBody{ReadCloser: resp.Body, remaining: t.limit, limit: t.limit}
	return resp, nil
}

// cappedBody passes through the first limit bytes of a body. A read past them
// that finds more data fails with an error naming the limit; a body of exactly
// limit bytes ends as the underlying body does. It reads at most limit+1
// bytes from the underlying body.
type cappedBody struct {
	io.ReadCloser
	remaining int64
	limit     int64
	err       error // set once the body is found to exceed limit
}

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.err != nil {
		return 0, b.err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.ReadCloser.Read(probe[:])
		if n > 0 {
			b.err = fmt.Errorf("response body exceeds the %d-byte limit", b.limit)
			return 0, b.err
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.ReadCloser.Read(p)
	b.remaining -= int64(n)
	return n, err
}
