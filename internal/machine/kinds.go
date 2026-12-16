// SPDX-License-Identifier: GPL-3.0-or-later

package machine

// ErrorKind names why a transfer failed. The order follows the
// ARCHITECTURE.md §8.7 sketch; kinds after KindResumeDecisionTimeout are the
// ones §7.8 needs and the sketch did not list.
type ErrorKind uint8

const (
	KindInternal ErrorKind = iota
	KindBotDenied
	KindInvalidPack
	KindOfferTimeout
	KindOfferChanged
	KindPolicyRefused
	KindResumeMismatch
	KindAcceptMismatch
	KindAcceptTimeout
	KindConnectFailed
	KindListenTimeout
	KindStalled
	KindEarlyEOF
	KindOverrun
	KindSizeMismatch
	KindHashMismatch
	KindDiskFull
	KindStorage
	KindDurabilityFailed
	KindFinalExists
	KindLinkLost
	KindLinkClosed
	KindLinkStalled
	KindMailboxOverflow
	KindResumeDecisionTimeout
	// KindQueueFull: the bot's queue or slots are full.
	KindQueueFull
	// KindQueueTimeout: the configured queue wait ran out.
	KindQueueTimeout
	// KindQueueRemoved: the bot removed the request from its queue.
	KindQueueRemoved
	// KindAlreadyRequested: the bot reports a request already pending.
	KindAlreadyRequested
	// KindClosingConnection: the bot announced it is closing the connection.
	KindClosingConnection
	// KindSizeChanged: the offered size differs from the sidecar's.
	KindSizeChanged
	// KindHeld: the partial is held for a host decision (§7.9).
	KindHeld
	// KindListenFailed: no passive listener could be opened, as when every
	// port in the range is taken.
	KindListenFailed
	// KindTooSlow: the sender stayed below the configured minimum rate
	// (SECURITY.md T8).
	KindTooSlow
	kindCount
)

var kindNames = [kindCount]string{
	"internal error",
	"bot denied the request",
	"invalid pack",
	"no offer in time",
	"offer changed",
	"refused by policy",
	"resume overlap mismatch",
	"ACCEPT mismatch",
	"no ACCEPT in time",
	"connect failed",
	"passive listen timed out",
	"transfer stalled",
	"connection closed early",
	"sender sent more than the offered size",
	"size mismatch",
	"hash mismatch",
	"disk full",
	"storage error",
	"durability failed",
	"final name exists",
	"IRC link lost",
	"IRC link closed",
	"IRC link stalled",
	"mailbox overflow",
	"resume decision timed out",
	"queue full",
	"queue wait ran out",
	"removed from queue",
	"already requested",
	"bot closing connection",
	"size changed from sidecar",
	"partial held",
	"passive listen failed",
	"transfer below the minimum rate",
}

func (k ErrorKind) String() string {
	if k < kindCount {
		return kindNames[k]
	}
	return "unknown error kind"
}

// RetryClass says whether a failure may be retried automatically (§7.8). The
// zero value is the cautious one.
type RetryClass uint8

const (
	RetryNever RetryClass = iota
	RetryResumable
	RetryAfterDelay
	retryCount
)

var retryNames = [retryCount]string{"never", "resumable", "after delay"}

func (c RetryClass) String() string {
	if c < retryCount {
		return retryNames[c]
	}
	return "unknown retry class"
}

// Classify gives the §7.8 retry class of a failure kind.
func Classify(k ErrorKind) RetryClass {
	switch k {
	case KindEarlyEOF, KindStalled, KindConnectFailed, KindListenTimeout, KindListenFailed,
		KindLinkLost, KindClosingConnection, KindOfferTimeout,
		KindAlreadyRequested, KindLinkStalled, KindMailboxOverflow,
		KindAcceptTimeout, KindTooSlow:
		return RetryResumable
	case KindQueueFull, KindQueueTimeout, KindQueueRemoved:
		return RetryAfterDelay
	default:
		return RetryNever
	}
}

// TerminalKind is the kind of a committed outcome. The zero value is never
// committed.
type TerminalKind uint8

const (
	TerminalNone TerminalKind = iota
	TerminalCompleted
	TerminalFailed
	TerminalCancelled
	// TerminalEndedUnverified: an offer without a size ended when the
	// sender closed. The file stays at its partial name, and nothing about
	// it is verified (ARCHITECTURE.md §7.4). Never a kind of completion.
	TerminalEndedUnverified
	terminalCount
)

var terminalNames = [terminalCount]string{"none", "completed", "failed", "cancelled", "ended unverified"}

func (k TerminalKind) String() string {
	if k < terminalCount {
		return terminalNames[k]
	}
	return "unknown terminal kind"
}

// IntegrityLevel is how strongly a completed file's content was checked
// (§7.5). The zero value is the weakest claim.
type IntegrityLevel uint8

const (
	IntegritySizeOnly IntegrityLevel = iota
	IntegrityCrc32Filename
	IntegrityMd5BotSupplied
	IntegritySha256HostSupplied
	integrityCount
)

var integrityNames = [integrityCount]string{"size only", "CRC32 from filename", "MD5 from bot", "SHA-256 from host"}

func (l IntegrityLevel) String() string {
	if l < integrityCount {
		return integrityNames[l]
	}
	return "unknown integrity level"
}

// Publication is how durable a completed file's final name is (§7.10). The
// zero value is the weakest claim.
type Publication uint8

const (
	PublicationNameUnconfirmed Publication = iota
	PublicationNameDurabilityUnknown
	PublicationDurable
	publicationCount
)

var publicationNames = [publicationCount]string{"name unconfirmed", "name durability unknown", "durable"}

func (p Publication) String() string {
	if p < publicationCount {
		return publicationNames[p]
	}
	return "unknown publication"
}
