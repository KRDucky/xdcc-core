// SPDX-License-Identifier: GPL-3.0-or-later

package ircclient

import (
	"bytes"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// SASLMechanism selects the SASL mechanism (ircv3.net/specs/extensions/sasl-3.1).
type SASLMechanism uint8

const (
	// SASLNone: no SASL.
	SASLNone SASLMechanism = iota
	// SASLPlain: username and password (RFC 4616). Sent only over TLS.
	SASLPlain
	// SASLExternal: the TLS client certificate identifies the account
	// (RFC 4422 appendix A). Needs TLSConfig.Certificates.
	SASLExternal
	// SASLSCRAMSHA256: salted challenge-response (RFC 7677). The password
	// never crosses the wire, and the server proves it knows the account.
	// Names and passwords are used as given, without SASLprep, so they
	// should be ASCII.
	SASLSCRAMSHA256
	saslMechanismCount
)

var saslMechanismNames = [...]string{"", "PLAIN", "EXTERNAL", "SCRAM-SHA-256"}

// String returns the mechanism's IANA name, or "" for SASLNone.
func (m SASLMechanism) String() string {
	if m < saslMechanismCount {
		return saslMechanismNames[m]
	}
	return "unknown SASL mechanism"
}

// SASLConfig configures SASL. Any configured mechanism is required: if it
// is unavailable or fails, the client does not register without it.
type SASLConfig struct {
	// Mechanism is the mechanism. SASLNone disables SASL.
	Mechanism SASLMechanism
	// Username is the account name, for PLAIN and SCRAM-SHA-256.
	Username string
	// Password is the account password, for PLAIN and SCRAM-SHA-256.
	Password Secret
	// AuthzID is the identity to act as. Usually empty.
	AuthzID string
}

func (s *SASLConfig) check(c *Config) *ClientError {
	bad := func(d string) *ClientError { return clientErr(KindConfig, "SASL: "+d, nil) }
	switch s.Mechanism {
	case SASLNone:
		return nil
	case SASLPlain, SASLSCRAMSHA256:
		if s.Username == "" || s.Password.IsZero() {
			return bad("username and password are required")
		}
	case SASLExternal:
		if len(c.TLS.Certificates) == 0 {
			return bad("EXTERNAL needs a TLS client certificate")
		}
	default:
		return bad("unknown mechanism")
	}
	if strings.ContainsRune(s.Username, 0) || strings.ContainsRune(s.AuthzID, 0) || bytes.IndexByte(s.Password.v, 0) >= 0 {
		return bad("a NUL byte in a name or password")
	}
	return nil
}

// saslExchange runs one mechanism. step takes the server's decoded
// challenge and returns the decoded response.
type saslExchange interface {
	step(challenge []byte) ([]byte, error)
}

var errSASLServerProof = errors.New("SCRAM server signature does not match")

func newExchange(cfg SASLConfig) saslExchange {
	switch cfg.Mechanism {
	case SASLPlain:
		return &plainExchange{cfg: cfg}
	case SASLExternal:
		return &externalExchange{cfg: cfg}
	default:
		return &scramExchange{cfg: cfg}
	}
}

type plainExchange struct {
	cfg  SASLConfig
	done bool
}

func (p *plainExchange) step([]byte) ([]byte, error) {
	if p.done {
		return nil, errors.New("PLAIN takes one step")
	}
	p.done = true
	out := append([]byte(p.cfg.AuthzID), 0)
	out = append(out, p.cfg.Username...)
	out = append(out, 0)
	return append(out, p.cfg.Password.v...), nil
}

type externalExchange struct {
	cfg  SASLConfig
	done bool
}

func (e *externalExchange) step([]byte) ([]byte, error) {
	if e.done {
		return nil, errors.New("EXTERNAL takes one step")
	}
	e.done = true
	return []byte(e.cfg.AuthzID), nil
}

// SCRAM limits: fewer iterations than RFC 7677's 4096 weaken a stolen
// verifier, and more than this would let a server stall the client.
const (
	scramMinIterations = 4096
	scramMaxIterations = 1 << 20
	scramNonceBytes    = 18
)

type scramExchange struct {
	cfg   SASLConfig
	stage int
	nonce string // client nonce; tests set it
	gs2   string
	first string // client-first-message-bare
	sig   []byte // expected server signature
}

func scramName(s string) string {
	return strings.NewReplacer("=", "=3D", ",", "=2C").Replace(s)
}

func (s *scramExchange) step(challenge []byte) ([]byte, error) {
	switch s.stage {
	case 0:
		s.stage = 1
		if s.nonce == "" {
			b := make([]byte, scramNonceBytes)
			rand.Read(b)
			s.nonce = base64.RawStdEncoding.EncodeToString(b)
		}
		s.gs2 = "n,,"
		if s.cfg.AuthzID != "" {
			s.gs2 = "n,a=" + scramName(s.cfg.AuthzID) + ","
		}
		s.first = "n=" + scramName(s.cfg.Username) + ",r=" + s.nonce
		return []byte(s.gs2 + s.first), nil
	case 1:
		s.stage = 2
		return s.final(string(challenge))
	case 2:
		s.stage = 3
		attrs := scramAttrs(string(challenge))
		if e, ok := attrs["e"]; ok {
			return nil, errors.New("SCRAM server error: " + sanitize(e))
		}
		v, err := base64.StdEncoding.DecodeString(attrs["v"])
		if err != nil || !hmac.Equal(v, s.sig) {
			return nil, errSASLServerProof
		}
		return nil, nil
	}
	return nil, errors.New("SCRAM exchange is over")
}

func (s *scramExchange) final(serverFirst string) ([]byte, error) {
	attrs := scramAttrs(serverFirst)
	if _, ok := attrs["m"]; ok {
		return nil, errors.New("SCRAM: unsupported mandatory extension")
	}
	nonce := attrs["r"]
	if len(nonce) <= len(s.nonce) || !strings.HasPrefix(nonce, s.nonce) {
		return nil, errors.New("SCRAM: server nonce does not extend the client's")
	}
	salt, err := base64.StdEncoding.DecodeString(attrs["s"])
	if err != nil || len(salt) == 0 {
		return nil, errors.New("SCRAM: bad salt")
	}
	iter, err := strconv.Atoi(attrs["i"])
	if err != nil || iter < scramMinIterations || iter > scramMaxIterations {
		return nil, errors.New("SCRAM: iteration count out of range")
	}
	salted, err := pbkdf2.Key(sha256.New, string(s.cfg.Password.v), salt, iter, sha256.Size)
	if err != nil {
		return nil, err
	}
	clientKey := hmacSHA256(salted, []byte("Client Key"))
	stored := sha256.Sum256(clientKey)
	withoutProof := "c=" + base64.StdEncoding.EncodeToString([]byte(s.gs2)) + ",r=" + nonce
	auth := []byte(s.first + "," + serverFirst + "," + withoutProof)
	proof := hmacSHA256(stored[:], auth)
	subtle.XORBytes(proof, proof, clientKey)
	s.sig = hmacSHA256(hmacSHA256(salted, []byte("Server Key")), auth)
	return []byte(withoutProof + ",p=" + base64.StdEncoding.EncodeToString(proof)), nil
}

func hmacSHA256(key, msg []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(msg)
	return h.Sum(nil)
}

func scramAttrs(msg string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(msg, ",") {
		if len(part) >= 2 && part[1] == '=' {
			if _, dup := out[part[:1]]; !dup {
				out[part[:1]] = part[2:]
			}
		}
	}
	return out
}

// saslChunk is the AUTHENTICATE payload size.
const saslChunk = 400

// maxSASLChallenge bounds a reassembled server challenge.
const maxSASLChallenge = 8 << 10

// authenticateLines splits an encoded response into AUTHENTICATE lines,
// with "+" for an empty response or after a final chunk of exactly 400.
func authenticateLines(resp []byte) []string {
	enc := base64.StdEncoding.EncodeToString(resp)
	if enc == "" {
		return []string{"AUTHENTICATE +"}
	}
	var out []string
	for len(enc) > 0 {
		n := min(len(enc), saslChunk)
		out = append(out, "AUTHENTICATE "+enc[:n])
		enc = enc[n:]
		if n == saslChunk && enc == "" {
			out = append(out, "AUTHENTICATE +")
		}
	}
	return out
}

// sanitize keeps printable ASCII, for errors and logs built from server
// text.
func sanitize(s string) string {
	b := make([]byte, 0, min(len(s), 120))
	for i := 0; i < len(s) && len(b) < 120; i++ {
		if c := s[i]; c >= 0x20 && c < 0x7f {
			b = append(b, c)
		}
	}
	return string(b)
}
