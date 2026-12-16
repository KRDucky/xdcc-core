// SPDX-License-Identifier: GPL-3.0-or-later

// Package link is the boundary between an IRC connection and the library
// (ARCHITECTURE.md §6, "IRC link contract"). It is a pair of independent
// bounded channels: the host delivers inbound events on one and reads
// outbound lines from the other, so reading and writing never block each
// other.
//
// The host owns the IRC socket. It delivers each line as a [LinkEvent]
// through [InboundTx] and writes each [OutboundItem] it reads from
// [OutboundRx] to the socket, discarding items whose epoch is not current.
// The library owns the [IrcLink] end, which a Client consumes.
package link

import (
	"context"
	"errors"
	"sync"

	"github.com/KRDucky/xdcc-core/proto"
)

// Default capacities (ARCHITECTURE.md §6).
const (
	DefaultInboundCapacity  = 256
	DefaultOutboundCapacity = 64
)

// MaxInboundLineLen is the longest line [NewInboundLine] accepts: 8191 bytes
// of tags plus 512, the message and its CRLF allowance.
const MaxInboundLineLen = proto.MaxTagSectionLen + 512

// ErrFull reports that [InboundTx.TryDeliver] found no capacity. The event
// was not delivered, which is equivalent to a lost IRC message.
var ErrFull = errors.New("link: inbound queue full")

// ErrLinkClosed reports that the library end is closed, or that the host
// closed its inbound side, so nothing more is accepted.
var ErrLinkClosed = errors.New("link: closed")

// LinkEpoch identifies one IRC connection. The host increments it on each
// connection.
type LinkEpoch uint64

// LinkEventKind says which fields of a [LinkEvent] are set.
type LinkEventKind uint8

const (
	// LinkReady: registered and able to send. OwnNick and CaseMapping are set.
	LinkReady LinkEventKind = iota
	// LinkLine: one inbound line. Line is set.
	LinkLine
	// LinkNickChanged: the host's own nick changed. Nick is set.
	LinkNickChanged
	// LinkDown: the connection is gone. Reason is set.
	LinkDown
	linkEventKindCount
)

var linkEventKindNames = [...]string{"Ready", "Line", "NickChanged", "Down"}

func (k LinkEventKind) String() string {
	if k < linkEventKindCount {
		return linkEventKindNames[k]
	}
	return "unknown link event"
}

// LinkDownReason says why a connection went down.
type LinkDownReason uint8

const (
	// DownConnectionLost: the socket failed or timed out.
	DownConnectionLost LinkDownReason = iota
	// DownServerClosed: the server closed the connection or sent ERROR.
	DownServerClosed
	// DownHostRequest: the host disconnected on purpose.
	DownHostRequest
	linkDownReasonCount
)

var linkDownReasonNames = [...]string{"ConnectionLost", "ServerClosed", "HostRequest"}

func (r LinkDownReason) String() string {
	if r < linkDownReasonCount {
		return linkDownReasonNames[r]
	}
	return "unknown down reason"
}

// InboundLine is one raw IRC line without CRLF, at most
// [MaxInboundLineLen] bytes, with no CR, LF or NUL. The zero value is
// invalid.
type InboundLine struct {
	line []byte
}

// InboundLineError is returned by [NewInboundLine].
type InboundLineError struct {
	Kind InboundLineErrorKind
}

// InboundLineErrorKind is the reason a line was refused.
type InboundLineErrorKind uint8

const (
	InboundLineEmpty InboundLineErrorKind = iota
	InboundLineTooLong
	InboundLineForbiddenByte
	inboundLineErrorKindCount
)

var inboundLineErrorText = [...]string{
	"inbound line is empty",
	"inbound line is too long",
	"inbound line contains CR, LF or NUL",
}

func (k InboundLineErrorKind) String() string {
	if k < inboundLineErrorKindCount {
		return inboundLineErrorText[k]
	}
	return "unknown inbound line error"
}

func (e *InboundLineError) Error() string { return e.Kind.String() }

// NewInboundLine copies raw, so the host may reuse its buffer.
func NewInboundLine(raw []byte) (InboundLine, error) {
	switch {
	case len(raw) == 0:
		return InboundLine{}, &InboundLineError{InboundLineEmpty}
	case len(raw) > MaxInboundLineLen:
		return InboundLine{}, &InboundLineError{InboundLineTooLong}
	}
	for _, b := range raw {
		if b == '\r' || b == '\n' || b == 0 {
			return InboundLine{}, &InboundLineError{InboundLineForbiddenByte}
		}
	}
	return InboundLine{line: append([]byte(nil), raw...)}, nil
}

// Bytes returns the line. The caller must not modify it.
func (l InboundLine) Bytes() []byte { return l.line }

// IsZero reports whether l is the invalid zero value.
func (l InboundLine) IsZero() bool { return len(l.line) == 0 }

// LinkEvent is one item from the host. Kind says which fields are set.
// Deliver and TryDeliver copy OwnNick and Nick, so the host may reuse those
// buffers once the call returns, as with [NewInboundLine].
type LinkEvent struct {
	Kind        LinkEventKind
	Epoch       LinkEpoch
	OwnNick     []byte            // LinkReady
	CaseMapping proto.CaseMapping // LinkReady
	Line        InboundLine       // LinkLine
	Nick        []byte            // LinkNickChanged
	Reason      LinkDownReason    // LinkDown
}

// owned returns ev with its nick slices copied. Line is already immutable.
func (ev LinkEvent) owned() LinkEvent {
	if ev.OwnNick != nil {
		ev.OwnNick = append([]byte(nil), ev.OwnNick...)
	}
	if ev.Nick != nil {
		ev.Nick = append([]byte(nil), ev.Nick...)
	}
	return ev
}

// LineClass says how a line may be treated under pressure.
type LineClass uint8

const (
	// ClassRequest: a request a transfer waits for, such as XDCC SEND.
	ClassRequest LineClass = iota
	// ClassReply: a reply to the bot, such as DCC RESUME.
	ClassReply
	// ClassBestEffort: XDCC CANCEL or XDCC REMOVE, dropped when full.
	ClassBestEffort
	lineClassCount
)

var lineClassNames = [...]string{"Request", "Reply", "BestEffort"}

func (c LineClass) String() string {
	if c < lineClassCount {
		return lineClassNames[c]
	}
	return "unknown line class"
}

// OutboundItem is one line for the host to send. The host discards it unless
// Epoch is the current connection's.
type OutboundItem struct {
	Epoch LinkEpoch
	Line  proto.OutboundLine
	Class LineClass
}

// LinkConfig sets the channel capacities. Zero means the default.
type LinkConfig struct {
	InboundCapacity  int
	OutboundCapacity int
}

// IrcLink is the library end. A Client consumes it; hosts only pass it on.
type IrcLink struct {
	in  chan LinkEvent
	out chan OutboundItem

	libDone     chan struct{} // closed by Close: Deliver returns ErrLinkClosed
	libOnce     sync.Once
	hostInDone  chan struct{} // closed by InboundTx.Close
	hostInOnce  sync.Once
	hostOutDone chan struct{} // closed by OutboundRx.Close
	hostOutOnce sync.Once
	claimed     sync.Once
}

// HostLink is the host end. Its two halves can be used from different
// goroutines.
type HostLink struct {
	Inbound  *InboundTx
	Outbound *OutboundRx
}

// InboundTx is the host's sending half. It is safe for concurrent use.
type InboundTx struct{ l *IrcLink }

// OutboundRx is the host's receiving half.
type OutboundRx struct{ l *IrcLink }

// New creates a link.
func New(config LinkConfig) (*IrcLink, HostLink) {
	inCap, outCap := config.InboundCapacity, config.OutboundCapacity
	if inCap <= 0 {
		inCap = DefaultInboundCapacity
	}
	if outCap <= 0 {
		outCap = DefaultOutboundCapacity
	}
	l := &IrcLink{
		in:          make(chan LinkEvent, inCap),
		out:         make(chan OutboundItem, outCap),
		libDone:     make(chan struct{}),
		hostInDone:  make(chan struct{}),
		hostOutDone: make(chan struct{}),
	}
	return l, HostLink{Inbound: &InboundTx{l}, Outbound: &OutboundRx{l}}
}

// Deliver waits for capacity, for ctx, or for the link to close. If it
// returns an error, the event was not delivered and the caller still holds
// it. Safe for concurrent use.
func (tx *InboundTx) Deliver(ctx context.Context, ev LinkEvent) error {
	if err := tx.closed(); err != nil {
		return err
	}
	ev = ev.owned()
	select {
	case tx.l.in <- ev:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-tx.l.libDone:
		return ErrLinkClosed
	case <-tx.l.hostInDone:
		return ErrLinkClosed
	}
}

// TryDeliver never waits. It returns [ErrFull] or [ErrLinkClosed].
func (tx *InboundTx) TryDeliver(ev LinkEvent) error {
	if err := tx.closed(); err != nil {
		return err
	}
	ev = ev.owned()
	select {
	case tx.l.in <- ev:
		return nil
	default:
		return ErrFull
	}
}

func (tx *InboundTx) closed() error {
	select {
	case <-tx.l.libDone:
		return ErrLinkClosed
	case <-tx.l.hostInDone:
		return ErrLinkClosed
	default:
		return nil
	}
}

// Close reports that the host will deliver nothing more. The library treats
// it as a permanent LinkDown. Idempotent.
func (tx *InboundTx) Close() { tx.l.hostInOnce.Do(func() { close(tx.l.hostInDone) }) }

// C returns the outbound channel. The library closes it after its last item,
// so a range over it ends when the Client shuts down.
func (rx *OutboundRx) C() <-chan OutboundItem { return rx.l.out }

// Close reports that the host will read nothing more. The library treats it
// as a permanent LinkDown. Idempotent.
func (rx *OutboundRx) Close() { rx.l.hostOutOnce.Do(func() { close(rx.l.hostOutDone) }) }

// The methods below are the library's side, used by the Client that consumed
// the link. A host has no reason to call them.

// Claim marks the link as consumed. It reports false if it already was, so
// one link never serves two clients.
func (l *IrcLink) Claim() bool {
	ok := false
	l.claimed.Do(func() { ok = true })
	return ok
}

// Events returns the inbound channel. It is never closed; see HostClosed.
func (l *IrcLink) Events() <-chan LinkEvent { return l.in }

// HostClosed is closed once the host closes its inbound side.
func (l *IrcLink) HostClosed() <-chan struct{} { return l.hostInDone }

// ReaderClosed is closed once the host stops reading outbound items.
func (l *IrcLink) ReaderClosed() <-chan struct{} { return l.hostOutDone }

// Outbound returns the outbound channel for the library's single sender.
func (l *IrcLink) Outbound() chan<- OutboundItem { return l.out }

// Close ends the library side: Deliver returns ErrLinkClosed from now on,
// and the outbound channel is closed. Only the single outbound sender may
// call it, after its last send. Idempotent.
func (l *IrcLink) Close() {
	l.libOnce.Do(func() {
		close(l.libDone)
		close(l.out)
	})
}
