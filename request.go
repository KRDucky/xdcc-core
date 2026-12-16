// SPDX-License-Identifier: GPL-3.0-or-later

package xdcc

import (
	"github.com/KRDucky/xdcc-core/proto"
)

// PackRequest asks a bot for one pack (§8.2). Each With method returns a
// modified copy. The zero value is refused by Request.
type PackRequest struct {
	bot         proto.BotNick
	pack        proto.PackRef
	fileName    string
	sha256      *[32]byte
	size        uint64
	hasSize     bool
	acceptNicks []proto.BotNick
	conflict    ConflictPolicy
	resume      ResumePolicy
	hasResume   bool
	ack         AckPolicy
	hasAck      bool
}

// NewPackRequest creates a request for pack from bot.
func NewPackRequest(bot proto.BotNick, pack proto.PackRef) PackRequest {
	return PackRequest{bot: bot, pack: pack}
}

// WithFileName sets the final name. Request sanitises it as it does a name
// from an offer (policy.SafeNameFromBytes) and refuses a name that cannot be
// made safe with KindPolicyRefused. Without one, or with "", the name comes
// from the bot's offer.
func (r PackRequest) WithFileName(name string) PackRequest {
	r.fileName = name
	return r
}

// WithExpectedSHA256 sets a trusted digest that the file must match.
func (r PackRequest) WithExpectedSHA256(digest [32]byte) PackRequest {
	d := digest
	r.sha256 = &d
	return r
}

// WithExpectedSize refuses an offer of any other size, or without one,
// with KindSizeChanged.
func (r PackRequest) WithExpectedSize(size uint64) PackRequest {
	r.size, r.hasSize = size, true
	return r
}

// WithAcceptNicks also accepts the offer from these nicks, for bots that send
// from another nick than the one asked.
func (r PackRequest) WithAcceptNicks(nicks ...proto.BotNick) PackRequest {
	r.acceptNicks = append([]proto.BotNick(nil), nicks...)
	return r
}

// WithConflictPolicy sets what happens when the final name exists.
func (r PackRequest) WithConflictPolicy(c ConflictPolicy) PackRequest {
	r.conflict = c
	return r
}

// Bot returns the bot.
func (r PackRequest) Bot() proto.BotNick { return r.bot }

// Pack returns the pack.
func (r PackRequest) Pack() proto.PackRef { return r.pack }

// WithResumePolicy sets this request's resume policy, overriding
// Config.Resume.
func (r PackRequest) WithResumePolicy(p ResumePolicy) PackRequest {
	r.resume, r.hasResume = p, true
	return r
}

// WithAckPolicy sets this request's ACK policy, overriding Config.Ack, for
// a bot whose software needs another width (PROTOCOL_SPEC.md §11.4).
func (r PackRequest) WithAckPolicy(p AckPolicy) PackRequest {
	r.ack, r.hasAck = p, true
	return r
}

// IsZero reports whether r is the invalid zero value.
func (r PackRequest) IsZero() bool { return r.bot.IsZero() }
