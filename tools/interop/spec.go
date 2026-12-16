// SPDX-License-Identifier: GPL-3.0-or-later

package main

// ReceiverSpec is what one receiver run does. The driver writes it as JSON
// into the run's output directory, which the receiver container mounts at
// /out.
type ReceiverSpec struct {
	Server   string   // the ircd, "host:port" or "[v6]:port"
	Nick     string   // the receiver's nick
	Channels []string // joined at registration, by ircclient
	// JoinOnRequest are joined once the first XDCC request has gone out,
	// so that a contract sender, which offers when the receiver joins,
	// never offers before the library has a pending request.
	JoinOnRequest []string
	Bot           string // the sender's nick
	// WaitBot delays the requests until Bot is on IRC (ISON), so that a
	// sender that starts with the receiver is never asked too early.
	WaitBot     bool
	Packs       []uint32 // requested at once, in order; client senders get pack 1
	Style       string   // request form; see styles
	Passive     bool     // accept passive offers, advertising Advertise
	Advertise   string   // the receiver's own address, for passive
	PortFirst   uint16   // passive listener range
	PortLast    uint16
	Allow       []string // CIDR prefixes the NetPolicy allows (the test network)
	Ack         string   // "auto" (default, D9), "4" or "8"
	MaxFileSize uint64   // SecurityPolicy.MaxFileSize, 0 for none

	// InterruptAt cancels the first attempt once this many bytes are in
	// the file, keeping the partial, then requests the pack again with the
	// default resume policy. 0: no interruption.
	InterruptAt uint64
	// ResendTrigger sends "PRIVMSG <Bot> :resend" after the second
	// request has gone out: the contract's re-offer trigger.
	ResendTrigger bool
	// PartAt sends PART for every joined channel once this many bytes are
	// in the file, to see what a sender does with restrictsend. 0: never.
	PartAt uint64
	// QuitTrigger sends "PRIVMSG <Bot> :quit" when every transfer has
	// ended, so a contract sender that cannot tell the end of a transfer
	// (mIRC) leaves at once rather than at its timeout.
	QuitTrigger bool
	// QueueNick is a second receiver nick, with its own Client and IRC
	// connection, that requests the second pack once the first transfer
	// holds QueueAfter bytes. A Client sends one request per bot at a
	// time, so a queue at the sender needs a second one.
	QueueNick  string
	QueueAfter uint64
	// ReRequestDelayMS waits between the cancel and the second request.
	ReRequestDelayMS int

	TimeoutS     int    // the whole run
	CaptureIface string // tcpdump interface, "" for none
	OwnerUID     int    // files in /out are given to this owner at the end
	OwnerGID     int
	DownloadDir  string // inside the container
	OutDir       string // inside the container
}

// ReceiverResult is what the receiver writes to result.json.
type ReceiverResult struct {
	Started   string           // RFC 3339, UTC
	Error     string           // a harness failure, not a transfer outcome
	Transfers []TransferResult // one per request, in request order
	Capture   []CaptureStat    // tcpdump's own counters
}

// CaptureStat is one tcpdump process's report.
type CaptureStat struct {
	File    string
	Stderr  string // tcpdump's summary lines: captured, dropped
	Started bool
}

// TransferResult is one Request and its outcome.
type TransferResult struct {
	Pack        uint32
	Nick        string // the receiver nick that requested it
	Phase       string // "only", "first" (interrupted) or "resumed"
	Outcome     string // TerminalKind
	ErrorKind   string // TransferError.Kind, if failed
	Retry       string // TransferError.Retry, if failed
	Error       string // Err().Error()
	Path        string // Completed.Path
	Size        uint64 // Completed.Size
	Integrity   string
	Publication string
	Attempts    uint32
	SHA256      string // of the published file, computed by the receiver
	FileBytes   int64  // its length on disk
	// Position is the last Progress.Position seen, for the interrupted
	// phase: where the partial ended.
	Position   uint64
	DurationMS int64
	Events     []EventRecord
}

// EventRecord is one library event, flattened for JSON.
type EventRecord struct {
	MS       int64  // since the request
	Kind     string // EventKind
	Attempt  uint32 `json:",omitempty"`
	Position uint64 `json:",omitempty"`
	Size     uint64 `json:",omitempty"`
	Name     string `json:",omitempty"`
	Peer     string `json:",omitempty"`
	Notice   string `json:",omitempty"`
	Cause    string `json:",omitempty"`
	Queue    uint32 `json:",omitempty"`
	After    string `json:",omitempty"`
	Outcome  string `json:",omitempty"`
}
