// SPDX-License-Identifier: GPL-3.0-or-later

package link

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

func line(t *testing.T, s string) InboundLine {
	t.Helper()
	l, err := NewInboundLine([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func outLine(t *testing.T, s string) proto.OutboundLine {
	t.Helper()
	l, err := proto.NewOutboundLine([]byte(s), proto.DefaultLineBudget())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestInboundLine(t *testing.T) {
	cases := []struct {
		in   string
		kind InboundLineErrorKind
		ok   bool
	}{
		{":a PRIVMSG b :hi", 0, true},
		{"", InboundLineEmpty, false},
		{"a\rb", InboundLineForbiddenByte, false},
		{"a\nb", InboundLineForbiddenByte, false},
		{"a\x00b", InboundLineForbiddenByte, false},
		{string(make([]byte, MaxInboundLineLen+1)), InboundLineTooLong, false},
	}
	for _, c := range cases {
		l, err := NewInboundLine([]byte(c.in))
		var le *InboundLineError
		if c.ok != (err == nil) || (!c.ok && (!errors.As(err, &le) || le.Kind != c.kind)) {
			t.Errorf("%q: %v", c.in, err)
		}
		if c.ok && string(l.Bytes()) != c.in {
			t.Errorf("%q: bytes", c.in)
		}
	}
	long := make([]byte, MaxInboundLineLen)
	for i := range long {
		long[i] = 'a'
	}
	if _, err := NewInboundLine(long); err != nil {
		t.Fatal("max length refused")
	}
	buf := []byte("reuse")
	l, _ := NewInboundLine(buf)
	buf[0] = 'X'
	if string(l.Bytes()) != "reuse" {
		t.Fatal("line aliases the host buffer")
	}
	if !(InboundLine{}).IsZero() || l.IsZero() {
		t.Fatal("IsZero")
	}
}

// LT-5: FIFO in each direction.
func TestFIFO(t *testing.T) {
	l, h := New(LinkConfig{InboundCapacity: 4, OutboundCapacity: 4})
	ctx := context.Background()
	go func() {
		for i := range 1000 {
			h.Inbound.Deliver(ctx, LinkEvent{Kind: LinkLine, Epoch: LinkEpoch(i)})
		}
	}()
	go func() {
		for i := range 1000 {
			l.Outbound() <- OutboundItem{Epoch: LinkEpoch(i)}
		}
		l.Close()
	}()
	for i := range 1000 {
		if ev := <-l.Events(); ev.Epoch != LinkEpoch(i) {
			t.Fatalf("inbound %d got %d", i, ev.Epoch)
		}
	}
	i := 0
	for it := range h.Outbound.C() {
		if it.Epoch != LinkEpoch(i) {
			t.Fatalf("outbound %d got %d", i, it.Epoch)
		}
		i++
	}
	if i != 1000 {
		t.Fatal(i)
	}
}

// LT-1 and LT-2: the directions are independent. A full outbound queue with
// no reader does not stop inbound delivery, and a pending inbound read does
// not stop outbound sends.
func TestIndependentDirections(t *testing.T) {
	l, h := New(LinkConfig{InboundCapacity: 2, OutboundCapacity: 2})
	l.Outbound() <- OutboundItem{}
	l.Outbound() <- OutboundItem{} // full, nobody reading
	for i := range 10 {
		if err := h.Inbound.Deliver(context.Background(), LinkEvent{Epoch: LinkEpoch(i)}); err != nil {
			t.Fatal(err)
		}
		<-l.Events()
	}
	got := make(chan LinkEvent)
	go func() { got <- <-l.Events() }() // pending inbound read
	<-h.Outbound.C()
	l.Outbound() <- OutboundItem{}
	h.Inbound.Deliver(context.Background(), LinkEvent{Epoch: 99})
	if ev := <-got; ev.Epoch != 99 {
		t.Fatal(ev)
	}
}

// LT-6 in part: TryDeliver returns ErrFull and never waits.
func TestTryDeliver(t *testing.T) {
	l, h := New(LinkConfig{InboundCapacity: 1})
	if err := h.Inbound.TryDeliver(LinkEvent{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Inbound.TryDeliver(LinkEvent{}); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	<-l.Events()
	l.Close()
	if err := h.Inbound.TryDeliver(LinkEvent{}); !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
}

// Deliver gives up on ctx or close, and then the event was not delivered.
func TestDeliverCancellation(t *testing.T) {
	l, h := New(LinkConfig{InboundCapacity: 1})
	h.Inbound.TryDeliver(LinkEvent{Epoch: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.Inbound.Deliver(ctx, LinkEvent{Epoch: 2}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- h.Inbound.Deliver(context.Background(), LinkEvent{Epoch: 3}) }()
	time.Sleep(10 * time.Millisecond)
	l.Close()
	if err := <-done; !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
	if ev := <-l.Events(); ev.Epoch != 1 {
		t.Fatal("an abandoned delivery reached the library")
	}
	select {
	case ev := <-l.Events():
		t.Fatalf("unexpected %v", ev)
	default:
	}
}

func TestHostClose(t *testing.T) {
	l, h := New(LinkConfig{})
	h.Inbound.Close()
	h.Inbound.Close()
	select {
	case <-l.HostClosed():
	default:
		t.Fatal("HostClosed")
	}
	if err := h.Inbound.Deliver(context.Background(), LinkEvent{}); !errors.Is(err, ErrLinkClosed) {
		t.Fatal(err)
	}
	h.Outbound.Close()
	h.Outbound.Close()
	select {
	case <-l.ReaderClosed():
	default:
		t.Fatal("ReaderClosed")
	}
	l.Close()
	l.Close()
	if _, ok := <-h.Outbound.C(); ok {
		t.Fatal("outbound not closed")
	}
}

// LT-3: a receive from C() that loses a select consumes nothing, 10,000
// times over.
func TestReceiveCancelledInSelect(t *testing.T) {
	l, h := New(LinkConfig{OutboundCapacity: 64})
	const n = 10000
	go func() {
		for i := range n {
			l.Outbound() <- OutboundItem{Epoch: LinkEpoch(i)}
		}
		l.Close()
	}()
	other := make(chan struct{}, 1)
	next := 0
	for next < n {
		other <- struct{}{} // always ready: the receive competes with it
		select {
		case it, ok := <-h.Outbound.C():
			if !ok {
				t.Fatalf("closed at %d", next)
			}
			if it.Epoch != LinkEpoch(next) {
				t.Fatalf("got %d, want %d", it.Epoch, next)
			}
			next++
			<-other
		case <-other:
		}
	}
}

func TestClaimAndConcurrentDelivery(t *testing.T) {
	l, h := New(LinkConfig{})
	if !l.Claim() || l.Claim() {
		t.Fatal("claim")
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				h.Inbound.Deliver(context.Background(), LinkEvent{Epoch: LinkEpoch(g)})
			}
		}()
	}
	for range 800 {
		<-l.Events()
	}
	wg.Wait()
	_ = outLine(t, "PRIVMSG a :b")
	_ = line(t, "x")
}

func TestNames(t *testing.T) {
	for k := range linkEventKindCount + 1 {
		_ = k.String()
	}
	for r := range linkDownReasonCount + 1 {
		_ = r.String()
	}
	for c := range lineClassCount + 1 {
		_ = c.String()
	}
	for k := range inboundLineErrorKindCount + 1 {
		_ = k.String()
	}
	if LinkLine.String() != "Line" || ClassBestEffort.String() != "BestEffort" {
		t.Fatal("names")
	}
}

// A host may reuse its buffers once Deliver or TryDeliver returns: the nick
// slices of a delivered event are the link's own copies.
func TestDeliveredNicksAreCopied(t *testing.T) {
	l, host := New(LinkConfig{})
	own, nick := []byte("me"), []byte("you")
	if err := host.Inbound.Deliver(context.Background(), LinkEvent{Kind: LinkReady, OwnNick: own}); err != nil {
		t.Fatal(err)
	}
	if err := host.Inbound.TryDeliver(LinkEvent{Kind: LinkNickChanged, Nick: nick}); err != nil {
		t.Fatal(err)
	}
	copy(own, "XX")
	copy(nick, "XXX")
	if ev := <-l.Events(); string(ev.OwnNick) != "me" {
		t.Fatalf("OwnNick %q after the host reused its buffer", ev.OwnNick)
	}
	if ev := <-l.Events(); string(ev.Nick) != "you" {
		t.Fatalf("Nick %q after the host reused its buffer", ev.Nick)
	}
}
