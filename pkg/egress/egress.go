// Package egress holds the filtering proxy every browser session connects
// through while the URL policy refuses private network addresses. It is an
// HTTP forward proxy inside the server process: it reads the target of each
// plain request and CONNECT tunnel, asks the policy for the addresses it may
// connect to, and makes the connection itself, so a redirect hop, a
// WebSocket, a service worker's request, and a name that resolves differently
// a second time are all judged where the connection is made.
package egress

import (
	"errors"
	"fmt"
	"net"
)

// Reason is why the proxy refused a connection or could not make it.
type Reason int

const (
	// ReasonNone means the connection was not refused.
	ReasonNone Reason = iota
	// ReasonPrivate means the target is a private network address, or one
	// of the proxy's own listeners.
	ReasonPrivate
	// ReasonUnresolved means the target's name could not be resolved to
	// judge it: the lookup failed, timed out, or found no such name.
	ReasonUnresolved
	// ReasonUpstream means the environment would send the connection
	// through an upstream proxy, which the policy does not allow.
	ReasonUpstream
	// ReasonConnect means the target was allowed but the connection to it
	// failed.
	ReasonConnect
)

// String returns the reason's name, as the proxy logs it.
func (r Reason) String() string {
	switch r {
	case ReasonNone:
		return "none"
	case ReasonPrivate:
		return "private"
	case ReasonUnresolved:
		return "unresolved"
	case ReasonUpstream:
		return "upstream"
	case ReasonConnect:
		return "connect"
	}
	return fmt.Sprintf("Reason(%d)", int(r))
}

// The errors a Policy wraps so the proxy can tell its refusals apart.
var (
	// ErrPrivate marks a refusal of a private network address.
	ErrPrivate = errors.New("private network address")
	// ErrUnresolved marks a host that could not be resolved to judge it.
	ErrUnresolved = errors.New("host could not be resolved to check it against the URL policy")
	// ErrUpstreamNotAllowed marks a connection the environment would send
	// through an upstream proxy while the policy does not allow one.
	ErrUpstreamNotAllowed = errors.New("upstream proxy not allowed")
)

// ReasonOf classifies an error the proxy got while routing or dialing a
// connection. An error that wraps none of the policy's errors and is not a
// *ConnectError counts as unresolved: the target could not be judged.
func ReasonOf(err error) Reason {
	var connectErr *ConnectError
	switch {
	case err == nil:
		return ReasonNone
	case errors.Is(err, ErrPrivate):
		return ReasonPrivate
	case errors.Is(err, ErrUpstreamNotAllowed):
		return ReasonUpstream
	case errors.As(err, &connectErr):
		return ReasonConnect
	}
	return ReasonUnresolved
}

// ConnectError reports an allowed target the proxy could not connect to.
type ConnectError struct {
	// Target is the host:port the connection was for.
	Target string
	// Upstream is set when the connection went through the upstream proxy,
	// so the failure was reaching the proxy or its answer, not the target.
	Upstream bool
	// Err is the cause.
	Err error
}

// Error returns "could not connect to <host>:<port>: <cause>", or "could not
// connect to <host>:<port> through the upstream proxy: <cause>", the text a
// tool reports for a navigation that failed this way. A cause that is a dial
// error is shown without the address the dial repeated.
func (e *ConnectError) Error() string {
	cause := e.Err
	if opErr, ok := cause.(*net.OpError); ok && opErr.Err != nil {
		cause = opErr.Err
	}
	via := ""
	if e.Upstream {
		via = " through the upstream proxy"
	}
	return fmt.Sprintf("could not connect to %s%s: %v", e.Target, via, cause)
}

// Unwrap returns the cause.
func (e *ConnectError) Unwrap() error {
	return e.Err
}

// Recorder is told of every connection a session listener refused or could
// not make, before the proxy closes the browser's connection, so the session
// can tell the browser's failure apart from others and log the refusal.
type Recorder interface {
	// Refused records that a connection to host on port was refused, or
	// failed, for reason; method is CONNECT for a tunnel and the request's
	// method for a plain request, and err is the policy's or the dial's
	// error.
	Refused(method, host string, port int, reason Reason, err error)
}
