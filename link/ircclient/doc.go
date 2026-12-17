// SPDX-License-Identifier: GPL-3.0-or-later

// Package ircclient is the built-in IRC client: a host for package link
// that owns the IRC connection, for applications that have none of their
// own (ARCHITECTURE.md §6, "IRC link contract").
//
// A [Client] connects to one server, registers, joins the configured
// channels and then pumps lines between the socket and a [link.Host],
// exactly as an embedding host would: each connection gets a new
// [link.Epoch], [link.EventReady] is delivered once registration and the
// joins are done, every later line is delivered as [link.EventLine], and
// [link.EventDown] follows when the connection ends. Outbound items whose
// epoch is not the current connection's are discarded, so a queued XDCC SEND
// never crosses a reconnect.
//
// What it does:
//
//   - TLS by default, verified against the system roots or configured roots,
//     or against pinned public keys. Plaintext only when
//     [Config.Plaintext] is set.
//   - IRCv3 capability negotiation (CAP LS 302) as far as SASL and STS need.
//     Message tags are tolerated on every line.
//   - SASL PLAIN, EXTERNAL (with a TLS client certificate) and
//     SCRAM-SHA-256. A configured mechanism that fails ends [Client.Run]: it
//     never falls back to an unauthenticated session.
//   - Registration (PASS, NICK, USER), with a deterministic sequence of
//     alternative nicks on 432, 433, 436 and 437, then random ones if the
//     nicks were in use; once ready, a slow, rate-limited attempt to take
//     the preferred nick back (with MONITOR if the server offers it).
//   - PING answers, and a client-side liveness PING with a timeout.
//   - Joins after each registration, and optionally after a KICK.
//   - STS (IRCv3 Strict Transport Security): an upgrade advertised on a
//     plaintext connection is followed at once, and a persistence policy
//     from a TLS connection is kept in an [STSStore].
//   - Reconnection with exponential backoff and jitter.
//   - Flood control by a token bucket, with the client's own control lines
//     ahead of the library's, which stay in order.
//
// What it does not do: track channel state beyond the configured channels,
// answer CTCP, or offer a general IRC API. A host that needs more embeds its
// own IRC client and drives package link directly.
//
// This is the only package of the module that imports crypto/tls.
package ircclient
