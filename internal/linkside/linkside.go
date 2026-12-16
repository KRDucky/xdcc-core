// SPDX-License-Identifier: GPL-3.0-or-later

// Package linkside is the library side of a link.Link: the channels and
// close signals the Client uses. It lives here, not in package link, so
// that hosts cannot reach it: a host has only link.Host. Package link
// creates the Core and registers an accessor, and the root package reaches a
// link's Core with Of.
//
// Core is generic over the event and outbound item types so that this
// package does not import link, which imports it.
package linkside

import "sync"

// Core holds a link's two channels and its close signals.
type Core[E, O any] struct {
	In  chan E // events from the host; never closed
	Out chan O // lines for the host; closed by Close

	LibDone     chan struct{} // closed by Close
	HostInDone  chan struct{} // closed by CloseHostIn
	HostOutDone chan struct{} // closed by CloseHostOut

	libOnce, hostInOnce, hostOutOnce, claimed sync.Once
}

// New creates a Core with the given channel capacities.
func New[E, O any](inCap, outCap int) *Core[E, O] {
	return &Core[E, O]{
		In:          make(chan E, inCap),
		Out:         make(chan O, outCap),
		LibDone:     make(chan struct{}),
		HostInDone:  make(chan struct{}),
		HostOutDone: make(chan struct{}),
	}
}

// Claim marks the link as consumed. It reports false if it already was, so
// one link never serves two clients.
func (c *Core[E, O]) Claim() bool {
	ok := false
	c.claimed.Do(func() { ok = true })
	return ok
}

// Events returns the inbound channel. It is never closed; see HostClosed.
func (c *Core[E, O]) Events() <-chan E { return c.In }

// HostClosed is closed once the host closes its inbound side.
func (c *Core[E, O]) HostClosed() <-chan struct{} { return c.HostInDone }

// ReaderClosed is closed once the host stops reading outbound items.
func (c *Core[E, O]) ReaderClosed() <-chan struct{} { return c.HostOutDone }

// Outbound returns the outbound channel for the library's single sender.
func (c *Core[E, O]) Outbound() chan<- O { return c.Out }

// Close ends the library side: the host's deliveries fail from now on, and
// the outbound channel is closed. Only the single outbound sender may call
// it, after its last send. Idempotent.
func (c *Core[E, O]) Close() {
	c.libOnce.Do(func() {
		close(c.LibDone)
		close(c.Out)
	})
}

// CloseHostIn records that the host will deliver nothing more. Idempotent.
func (c *Core[E, O]) CloseHostIn() { c.hostInOnce.Do(func() { close(c.HostInDone) }) }

// CloseHostOut records that the host will read nothing more. Idempotent.
func (c *Core[E, O]) CloseHostOut() { c.hostOutOnce.Do(func() { close(c.HostOutDone) }) }

var accessor func(link any) any

// Register sets the function that returns a link's Core, or nil. Package
// link calls it once, from init.
func Register(f func(link any) any) { accessor = f }

// Of returns the Core of link, or nil if link is not a non-nil *link.Link
// whose Core has these type parameters.
func Of[E, O any](link any) *Core[E, O] {
	if accessor == nil {
		return nil
	}
	c, _ := accessor(link).(*Core[E, O])
	return c
}
