// SPDX-License-Identifier: GPL-3.0-or-later

package link

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/internal/linkside"
	"github.com/KRDucky/xdcc-core/internal/rawline"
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
	l, err := rawline.New[proto.OutboundLine]([]byte(s), proto.DefaultLineBudget())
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
	l, h := New(Config{InboundCapacity: 4, OutboundCapacity: 4})
	ctx := context.Background()
	go func() {
		for i := range 1000 {
			h.Inbound.Deliver(ctx, Event{Kind: EventLine, Epoch: Epoch(i)})
		}
	}()
	go func() {
		for i := range 1000 {
			l.core.Outbound() <- OutboundItem{Epoch: Epoch(i)}
		}
		l.core.Close()
	}()
	for i := range 1000 {
		if ev := <-l.core.Events(); ev.Epoch != Epoch(i) {
			t.Fatalf("inbound %d got %d", i, ev.Epoch)
		}
	}
	i := 0
	for it := range h.Outbound.C() {
		if it.Epoch != Epoch(i) {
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
	l, h := New(Config{InboundCapacity: 2, OutboundCapacity: 2})
	l.core.Outbound() <- OutboundItem{}
	l.core.Outbound() <- OutboundItem{} // full, nobody reading
	for i := range 10 {
		if err := h.Inbound.Deliver(context.Background(), Event{Epoch: Epoch(i)}); err != nil {
			t.Fatal(err)
		}
		<-l.core.Events()
	}
	got := make(chan Event)
	go func() { got <- <-l.core.Events() }() // pending inbound read
	<-h.Outbound.C()
	l.core.Outbound() <- OutboundItem{}
	h.Inbound.Deliver(context.Background(), Event{Epoch: 99})
	if ev := <-got; ev.Epoch != 99 {
		t.Fatal(ev)
	}
}

// LT-6 in part: TryDeliver returns ErrFull and never waits.
func TestTryDeliver(t *testing.T) {
	l, h := New(Config{InboundCapacity: 1})
	if err := h.Inbound.TryDeliver(Event{}); err != nil {
		t.Fatal(err)
	}
	if err := h.Inbound.TryDeliver(Event{}); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	<-l.core.Events()
	l.core.Close()
	if err := h.Inbound.TryDeliver(Event{}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

// Deliver gives up on ctx or close, and then the event was not delivered.
func TestDeliverCancellation(t *testing.T) {
	l, h := New(Config{InboundCapacity: 1})
	h.Inbound.TryDeliver(Event{Epoch: 1})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := h.Inbound.Deliver(ctx, Event{Epoch: 2}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() { done <- h.Inbound.Deliver(context.Background(), Event{Epoch: 3}) }()
	time.Sleep(10 * time.Millisecond)
	l.core.Close()
	if err := <-done; !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if ev := <-l.core.Events(); ev.Epoch != 1 {
		t.Fatal("an abandoned delivery reached the library")
	}
	select {
	case ev := <-l.core.Events():
		t.Fatalf("unexpected %v", ev)
	default:
	}
}

func TestHostClose(t *testing.T) {
	l, h := New(Config{})
	h.Inbound.Close()
	h.Inbound.Close()
	select {
	case <-l.core.HostClosed():
	default:
		t.Fatal("HostClosed")
	}
	if err := h.Inbound.Deliver(context.Background(), Event{}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	h.Outbound.Close()
	h.Outbound.Close()
	select {
	case <-l.core.ReaderClosed():
	default:
		t.Fatal("ReaderClosed")
	}
	l.core.Close()
	l.core.Close()
	if _, ok := <-h.Outbound.C(); ok {
		t.Fatal("outbound not closed")
	}
}

// LT-3: a receive from C() that loses a select consumes nothing, 10,000
// times over.
func TestReceiveCancelledInSelect(t *testing.T) {
	l, h := New(Config{OutboundCapacity: 64})
	const n = 10000
	go func() {
		for i := range n {
			l.core.Outbound() <- OutboundItem{Epoch: Epoch(i)}
		}
		l.core.Close()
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
			if it.Epoch != Epoch(next) {
				t.Fatalf("got %d, want %d", it.Epoch, next)
			}
			next++
			<-other
		case <-other:
		}
	}
}

func TestClaimAndConcurrentDelivery(t *testing.T) {
	l, h := New(Config{})
	if !l.core.Claim() || l.core.Claim() {
		t.Fatal("claim")
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				h.Inbound.Deliver(context.Background(), Event{Epoch: Epoch(g)})
			}
		}()
	}
	for range 800 {
		<-l.core.Events()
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
	if EventLine.String() != "Line" || ClassBestEffort.String() != "BestEffort" {
		t.Fatal("names")
	}
}

// A host may reuse its buffers once Deliver or TryDeliver returns: the nick
// slices of a delivered event are the link's own copies.
func TestDeliveredNicksAreCopied(t *testing.T) {
	l, host := New(Config{})
	own, nick := []byte("me"), []byte("you")
	if err := host.Inbound.Deliver(context.Background(), Event{Kind: EventReady, OwnNick: own}); err != nil {
		t.Fatal(err)
	}
	if err := host.Inbound.TryDeliver(Event{Kind: EventNickChanged, Nick: nick}); err != nil {
		t.Fatal(err)
	}
	copy(own, "XX")
	copy(nick, "XXX")
	if ev := <-l.core.Events(); string(ev.OwnNick) != "me" {
		t.Fatalf("OwnNick %q after the host reused its buffer", ev.OwnNick)
	}
	if ev := <-l.core.Events(); string(ev.Nick) != "you" {
		t.Fatalf("Nick %q after the host reused its buffer", ev.Nick)
	}
}

// The library side is reachable only through internal/linkside, and only
// for a link made by New.
func TestLibrarySideOf(t *testing.T) {
	l, _ := New(Config{})
	if linkside.Of[Event, OutboundItem](l) != l.core {
		t.Fatal("Of does not return the link's core")
	}
	for _, x := range []any{&Link{}, (*Link)(nil), nil, "link"} {
		if linkside.Of[Event, OutboundItem](x) != nil {
			t.Fatalf("Of(%#v) is not nil", x)
		}
	}
	if linkside.Of[Event, int](l) != nil {
		t.Fatal("Of with other type parameters is not nil")
	}
}

// The zero values of the host halves are not links: they never panic, the
// inbound half accepts nothing, and the outbound channel is closed.
func TestZeroHostHalves(t *testing.T) {
	var tx InboundTx
	if err := tx.Deliver(context.Background(), Event{Kind: EventDown}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Deliver: %v", err)
	}
	if err := tx.TryDeliver(Event{Kind: EventDown}); !errors.Is(err, ErrClosed) {
		t.Fatalf("TryDeliver: %v", err)
	}
	tx.Close()
	var rx OutboundRx
	select {
	case _, ok := <-rx.C():
		if ok {
			t.Fatal("an item from a zero OutboundRx")
		}
	default:
		t.Fatal("a zero OutboundRx's channel is not closed")
	}
	rx.Close()
}
