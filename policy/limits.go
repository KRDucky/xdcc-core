// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"math/bits"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

// FilenameInputLen is the longest filename input. Not configurable.
const FilenameInputLen = MaxInput

// InboundLineLen is the longest inbound line. Not configurable.
const InboundLineLen = proto.MaxLineLen

// MaxCapacity is the most any queue or ring capacity, or tracked key count, may
// be.
const MaxCapacity = 1 << 20

// MaxConcurrentTransfers is the most concurrent transfers a configuration may
// allow.
const MaxConcurrentTransfers = 4096

// MaxReadBuffer is the largest read buffer.
const MaxReadBuffer = 16 << 20

// MaxBotNoticeBytes is the largest retained bot notice.
const MaxBotNoticeBytes = 8192

// MaxTotalBytes is the most memory the buffer and ring products may account
// for.
const MaxTotalBytes uint64 = 64 << 30

// LimitsConfig holds tunable limits. Start from [DefaultLimitsConfig], which
// matches SECURITY.md §10.
type LimitsConfig struct {
	// MaxConcurrentTransfers is how many transfers run at once.
	MaxConcurrentTransfers int
	// MaxPerBotTransfers is how many transfers run at once with one bot.
	MaxPerBotTransfers int
	// MaxFileSize is the largest file accepted, in bytes.
	MaxFileSize uint64
	// ReadBuffer is the bytes read from a socket at once.
	ReadBuffer int
	// EventRing is the events kept per transfer.
	EventRing int
	// TransferMailbox is the messages queued to a transfer.
	TransferMailbox int
	// StorageQueue is the jobs queued to a storage worker.
	StorageQueue int
	// IRCInbound is the messages queued from IRC.
	IRCInbound int
	// IRCOutbound is the messages queued to IRC.
	IRCOutbound int
	// FinishedOutcomes is the finished outcomes retained.
	FinishedOutcomes int
	// ReconcileAttempts is the reconciliation attempts per record.
	ReconcileAttempts int
	// BotNoticeBytes is the bytes of a bot notice retained.
	BotNoticeBytes int
	// OffersPerWindow is the offers a nick may make at once, and per window
	// when sustained.
	OffersPerWindow int
	// OfferWindow is the span over which OffersPerWindow is earned back.
	OfferWindow time.Duration
	// TrackedOfferKeys is the nicks the rate limiter tracks.
	TrackedOfferKeys int
}

// DefaultLimitsConfig returns the defaults, which match SECURITY.md §10.
func DefaultLimitsConfig() LimitsConfig {
	return LimitsConfig{
		MaxConcurrentTransfers: 4,
		MaxPerBotTransfers:     1,
		MaxFileSize:            64 << 30,
		ReadBuffer:             256 << 10,
		EventRing:              256,
		TransferMailbox:        64,
		StorageQueue:           8,
		IRCInbound:             256,
		IRCOutbound:            64,
		FinishedOutcomes:       1024,
		ReconcileAttempts:      8,
		BotNoticeBytes:         512,
		OffersPerWindow:        5,
		OfferWindow:            60 * time.Second,
		TrackedOfferKeys:       1024,
	}
}

// LimitsErrorKind says why a [LimitsConfig] was refused.
type LimitsErrorKind uint8

const (
	// LimitsZero: a limit that must be positive is zero. Field names it.
	LimitsZero LimitsErrorKind = iota
	// LimitsTooLarge: a limit is over its ceiling. Field names it.
	LimitsTooLarge
	// LimitsPerBotExceedsConcurrent: MaxPerBotTransfers exceeds
	// MaxConcurrentTransfers.
	LimitsPerBotExceedsConcurrent
	// LimitsMemoryProduct: buffers or rings for every transfer would overflow
	// or pass 64 GiB.
	LimitsMemoryProduct
	// LimitsRate: the rate fields are invalid. Rate says how.
	LimitsRate
	// LimitsNegative: a limit is negative. Field names it. Go only, since the
	// Rust fields were unsigned.
	LimitsNegative
)

// String returns a short fixed name for the kind.
func (k LimitsErrorKind) String() string {
	switch k {
	case LimitsZero:
		return "zero"
	case LimitsTooLarge:
		return "too-large"
	case LimitsPerBotExceedsConcurrent:
		return "per-bot-exceeds-concurrent"
	case LimitsMemoryProduct:
		return "memory-product"
	case LimitsRate:
		return "rate"
	case LimitsNegative:
		return "negative"
	default:
		return "invalid"
	}
}

// LimitsError reports why a [LimitsConfig] was refused.
type LimitsError struct {
	// Kind says what is wrong.
	Kind LimitsErrorKind
	// Field is the snake_case name of the field, as in the Rust
	// implementation, for LimitsZero, LimitsTooLarge and LimitsNegative. It is
	// fixed text, never input.
	Field string
	// Rate is the rate problem, for LimitsRate.
	Rate RateConfigError
}

// Error matches the Rust Display text.
func (e LimitsError) Error() string {
	switch e.Kind {
	case LimitsZero:
		return e.Field + " is zero"
	case LimitsTooLarge:
		return e.Field + " is too large"
	case LimitsPerBotExceedsConcurrent:
		return "per-bot transfers exceed concurrent transfers"
	case LimitsMemoryProduct:
		return "buffers for all transfers are too large"
	case LimitsRate:
		return "rate limit: " + e.Rate.Error()
	case LimitsNegative:
		return e.Field + " is negative"
	default:
		return "invalid limits"
	}
}

// Unwrap returns the rate error for LimitsRate, and nil otherwise.
func (e LimitsError) Unwrap() error {
	if e.Kind == LimitsRate {
		return e.Rate
	}
	return nil
}

// Limits is a validated set of limits. The zero value is not validated; use
// [NewLimits] or [DefaultLimits].
type Limits struct {
	config LimitsConfig
}

// DefaultLimits returns the default limits, which are valid.
func DefaultLimits() Limits { return Limits{config: DefaultLimitsConfig()} }

type namedInt struct {
	field string
	value int
}

// NewLimits checks every limit and keeps a copy of the configuration. It
// allocates nothing when the configuration is valid.
func NewLimits(config LimitsConfig) (Limits, error) {
	positive := [...]namedInt{
		{"max_concurrent_transfers", config.MaxConcurrentTransfers},
		{"max_per_bot_transfers", config.MaxPerBotTransfers},
		{"read_buffer", config.ReadBuffer},
		{"event_ring", config.EventRing},
		{"transfer_mailbox", config.TransferMailbox},
		{"storage_queue", config.StorageQueue},
		{"irc_inbound", config.IRCInbound},
		{"irc_outbound", config.IRCOutbound},
		{"finished_outcomes", config.FinishedOutcomes},
		{"reconcile_attempts", config.ReconcileAttempts},
		{"bot_notice_bytes", config.BotNoticeBytes},
	}
	for _, p := range positive {
		if p.value == 0 {
			return Limits{}, LimitsError{Kind: LimitsZero, Field: p.field}
		}
		if p.value < 0 {
			return Limits{}, LimitsError{Kind: LimitsNegative, Field: p.field}
		}
	}
	if config.MaxFileSize == 0 {
		return Limits{}, LimitsError{Kind: LimitsZero, Field: "max_file_size"}
	}
	if config.MaxPerBotTransfers > config.MaxConcurrentTransfers {
		return Limits{}, LimitsError{Kind: LimitsPerBotExceedsConcurrent}
	}
	if config.MaxConcurrentTransfers > MaxConcurrentTransfers {
		return Limits{}, LimitsError{Kind: LimitsTooLarge, Field: "max_concurrent_transfers"}
	}
	if config.ReadBuffer > MaxReadBuffer {
		return Limits{}, LimitsError{Kind: LimitsTooLarge, Field: "read_buffer"}
	}
	if config.BotNoticeBytes > MaxBotNoticeBytes {
		return Limits{}, LimitsError{Kind: LimitsTooLarge, Field: "bot_notice_bytes"}
	}
	capacities := [...]namedInt{
		{"event_ring", config.EventRing},
		{"transfer_mailbox", config.TransferMailbox},
		{"storage_queue", config.StorageQueue},
		{"irc_inbound", config.IRCInbound},
		{"irc_outbound", config.IRCOutbound},
		{"finished_outcomes", config.FinishedOutcomes},
		{"reconcile_attempts", config.ReconcileAttempts},
		{"tracked_offer_keys", config.TrackedOfferKeys},
	}
	for _, c := range capacities {
		if c.value > MaxCapacity {
			return Limits{}, LimitsError{Kind: LimitsTooLarge, Field: c.field}
		}
	}
	// Both factors are positive here.
	for _, each := range [...]int{config.ReadBuffer, config.EventRing} {
		hi, total := bits.Mul64(uint64(config.MaxConcurrentTransfers), uint64(each))
		if hi != 0 || total > MaxTotalBytes {
			return Limits{}, LimitsError{Kind: LimitsMemoryProduct}
		}
	}
	if err := rateOf(config).Validate(); err != nil {
		rate, _ := err.(RateConfigError)
		return Limits{}, LimitsError{Kind: LimitsRate, Rate: rate}
	}
	return Limits{config: config}, nil
}

func rateOf(config LimitsConfig) RateConfig {
	return RateConfig{
		Burst:       config.OffersPerWindow,
		Window:      config.OfferWindow,
		TrackedKeys: config.TrackedOfferKeys,
	}
}

// Config returns a copy of the validated values.
func (l Limits) Config() LimitsConfig { return l.config }

// RateConfig returns the rate limiter parameters these limits imply.
func (l Limits) RateConfig() RateConfig { return rateOf(l.config) }
