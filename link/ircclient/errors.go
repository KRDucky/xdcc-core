// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

// ErrorKind says why a connection, or the client, failed.
type ErrorKind uint8

const (
	// KindConfig: the configuration is invalid. Returned by [New].
	KindConfig ErrorKind = iota
	// KindAlreadyRunning: [Client.Run] was called a second time.
	KindAlreadyRunning
	// KindDial: the TCP connection could not be made. Retried.
	KindDial
	// KindTLS: the TLS handshake failed for a reason other than the
	// certificate, such as a protocol error. Retried.
	KindTLS
	// KindCertificate: the server's certificate was refused: unknown
	// authority, wrong name, expired, or no pinned key. Fatal.
	KindCertificate
	// KindRegistrationTimeout: no welcome (001) within the registration
	// timeout. Retried.
	KindRegistrationTimeout
	// KindNickUnavailable: the server refuses the configured nicks
	// themselves: every one was refused as erroneous (432), or the server
	// saw no nick (431). Retrying would be refused again. Fatal. Nicks
	// refused as in use or unavailable are retried instead (see
	// Config.AltNicks).
	KindNickUnavailable
	// KindPasswordMismatch: the server refused the PASS password (464).
	// Fatal.
	KindPasswordMismatch
	// KindBanned: the server refuses this client (463, 465). Fatal.
	KindBanned
	// KindSASLFailed: SASL authentication failed (902, 904, 905 or 906),
	// the server's SCRAM proof was wrong, or its challenge was malformed.
	// Fatal. 908 (the server's mechanism list) is informational and not a
	// failure.
	KindSASLFailed
	// KindSASLUnavailable: SASL is configured and the server does not
	// offer it, or not the configured mechanism. Fatal.
	KindSASLUnavailable
	// KindSASLInsecure: SASL PLAIN was due on a plaintext connection, which
	// would send the password in the clear. Fatal.
	KindSASLInsecure
	// KindPingTimeout: nothing arrived within the liveness timeout after
	// the client's PING. Retried.
	KindPingTimeout
	// KindConnectionLost: the connection failed, or the server closed it
	// without ERROR. Retried.
	KindConnectionLost
	// KindServerError: the server sent ERROR and closed the link. Retried.
	KindServerError
	// KindProtocol is reserved for a server that breaks the protocol in a
	// way the client cannot survive. This version never returns it: input
	// that can be ignored is ignored, as the specifications require (a
	// malformed STS value on a TLS connection, for example), and what cannot
	// be survived has a more specific kind. Not fatal.
	KindProtocol
	errorKindCount
)

var errorKindText = [...]string{
	"invalid configuration",
	"client is already running",
	"cannot connect to the IRC server",
	"TLS handshake failed",
	"server certificate refused",
	"registration timed out",
	"no nick available",
	"server password refused",
	"banned from the server",
	"SASL authentication failed",
	"SASL not available",
	"SASL PLAIN refused on a plaintext connection",
	"ping timeout",
	"connection lost",
	"server closed the link",
	"IRC protocol error",
}

// String returns the kind's description.
func (k ErrorKind) String() string {
	if k < errorKindCount {
		return errorKindText[k]
	}
	return "unknown IRC client error"
}

// Fatal reports whether [Client.Run] stops on this kind instead of
// reconnecting. Retrying a refused certificate, password or erroneous nick
// would repeat the same refusal, and the host must change something first.
func (k ErrorKind) Fatal() bool {
	switch k {
	case KindConfig, KindAlreadyRunning, KindCertificate, KindNickUnavailable, KindPasswordMismatch,
		KindBanned, KindSASLFailed, KindSASLUnavailable, KindSASLInsecure:
		return true
	}
	return false
}

// ClientError is returned by [New] and [Client.Run].
type ClientError struct {
	Kind   ErrorKind // what failed; [ErrorKind.Fatal] says whether Run gave up
	Detail string    // a short, sanitised hint, such as the configuration field or the numeric
	Err    error     // the underlying cause, such as a certificate verification error, or nil
}

// Error returns the kind's text, with Detail and the cause if set.
func (e *ClientError) Error() string {
	s := "ircclient: " + e.Kind.String()
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

// Unwrap returns the cause.
func (e *ClientError) Unwrap() error { return e.Err }

func clientErr(k ErrorKind, detail string, cause error) *ClientError {
	return &ClientError{Kind: k, Detail: detail, Err: cause}
}
