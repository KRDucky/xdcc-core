// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"errors"
	"hash/maphash"
	"math"
	"strconv"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

// MaxProbe is the most slots examined for one key.
const MaxProbe = 16

// MaxNickLen is the longest nick that is tracked. Longer nicks skip hashing and
// use the shared bucket.
const MaxNickLen = 512

// MaxTrackedKeys is the most keys a limiter can track.
const MaxTrackedKeys = 1 << 20

// MaxBurst is the largest burst a limiter accepts.
const MaxBurst = 1 << 20

// MaxWindow is the longest window a limiter accepts.
const MaxWindow = 24 * time.Hour

// maxNowMS keeps now + tolerance + emission from saturating.
const maxNowMS = math.MaxUint64 / 2

// remembered is how many mappings are remembered while a change is carried.
const remembered = 3

// noMapping marks an empty remembered entry.
const noMapping = proto.CaseMapping(0xff)

// RateConfigErrorKind says why a [RateConfig] was refused.
type RateConfigErrorKind uint8

const (
	// RateZeroBurst: Burst is zero.
	RateZeroBurst RateConfigErrorKind = iota
	// RateBurstTooLarge: Burst exceeds MaxBurst.
	RateBurstTooLarge
	// RateZeroTrackedKeys: TrackedKeys is zero.
	RateZeroTrackedKeys
	// RateTooManyTrackedKeys: TrackedKeys exceeds MaxTrackedKeys.
	RateTooManyTrackedKeys
	// RateZeroWindow: Window is zero.
	RateZeroWindow
	// RateWindowTooLong: Window exceeds MaxWindow.
	RateWindowTooLong
	// RateWindowNotRepresentable: Window is not a whole number of
	// milliseconds.
	RateWindowNotRepresentable
	// RateEmissionIntervalZero: Window is under one millisecond, so the
	// emission interval would be zero.
	RateEmissionIntervalZero
	// RateNegativeBurst: Burst is negative. Go only.
	RateNegativeBurst
	// RateNegativeTrackedKeys: TrackedKeys is negative. Go only.
	RateNegativeTrackedKeys
	// RateNegativeWindow: Window is negative. Go only.
	RateNegativeWindow
)

// String returns the Rust variant name of the kind.
func (k RateConfigErrorKind) String() string {
	switch k {
	case RateZeroBurst:
		return "ZeroBurst"
	case RateBurstTooLarge:
		return "BurstTooLarge"
	case RateZeroTrackedKeys:
		return "ZeroTrackedKeys"
	case RateTooManyTrackedKeys:
		return "TooManyTrackedKeys"
	case RateZeroWindow:
		return "ZeroWindow"
	case RateWindowTooLong:
		return "WindowTooLong"
	case RateWindowNotRepresentable:
		return "WindowNotRepresentable"
	case RateEmissionIntervalZero:
		return "EmissionIntervalZero"
	case RateNegativeBurst:
		return "NegativeBurst"
	case RateNegativeTrackedKeys:
		return "NegativeTrackedKeys"
	case RateNegativeWindow:
		return "NegativeWindow"
	default:
		return "Invalid"
	}
}

// RateConfigError reports why a [RateConfig] was refused. It is one byte, so
// returning it as an error allocates nothing.
type RateConfigError struct {
	// Kind says what is wrong.
	Kind RateConfigErrorKind
}

// Error matches the Rust Display text.
func (e RateConfigError) Error() string {
	switch e.Kind {
	case RateZeroBurst:
		return "burst is zero"
	case RateBurstTooLarge:
		return "burst is too large"
	case RateZeroTrackedKeys:
		return "tracked keys is zero"
	case RateTooManyTrackedKeys:
		return "too many tracked keys"
	case RateZeroWindow:
		return "window is zero"
	case RateWindowTooLong:
		return "window is too long"
	case RateWindowNotRepresentable:
		return "window is not a whole number of milliseconds"
	case RateEmissionIntervalZero:
		return "emission interval rounds to zero"
	case RateNegativeBurst:
		return "burst is negative"
	case RateNegativeTrackedKeys:
		return "tracked keys is negative"
	case RateNegativeWindow:
		return "window is negative"
	default:
		return "invalid rate configuration"
	}
}

// ErrZeroSeed reports a maphash.Seed that was never initialised. Use
// maphash.MakeSeed.
var ErrZeroSeed = errors.New("policy: maphash seed is not initialised")

// ErrNilFingerprinter reports a nil Fingerprinter.
var ErrNilFingerprinter = errors.New("policy: fingerprinter is nil")

// ErrZeroLimiter reports a call on a nil or zero OfferRateLimiter.
var ErrZeroLimiter = errors.New("policy: rate limiter was not built by a constructor")

// RateConfig holds the parameters of an [OfferRateLimiter]. Start from
// [DefaultRateConfig] and assign fields.
type RateConfig struct {
	// Burst is the offers a key may make at once, and per Window when
	// sustained.
	Burst int
	// Window is the span over which Burst offers are earned back.
	Window time.Duration
	// TrackedKeys is how many keys the table is sized for.
	TrackedKeys int
}

// DefaultRateConfig returns 5 offers per 60 s, with 1024 tracked keys.
func DefaultRateConfig() RateConfig {
	return RateConfig{Burst: 5, Window: 60 * time.Second, TrackedKeys: 1024}
}

// emissionMS checks every field and returns the emission interval in
// milliseconds.
func (c RateConfig) emissionMS() (uint64, error) {
	switch {
	case c.Burst == 0:
		return 0, RateConfigError{RateZeroBurst}
	case c.Burst < 0:
		return 0, RateConfigError{RateNegativeBurst}
	case c.Burst > MaxBurst:
		return 0, RateConfigError{RateBurstTooLarge}
	case c.TrackedKeys == 0:
		return 0, RateConfigError{RateZeroTrackedKeys}
	case c.TrackedKeys < 0:
		return 0, RateConfigError{RateNegativeTrackedKeys}
	case c.TrackedKeys > MaxTrackedKeys:
		return 0, RateConfigError{RateTooManyTrackedKeys}
	case c.Window == 0:
		return 0, RateConfigError{RateZeroWindow}
	case c.Window < 0:
		return 0, RateConfigError{RateNegativeWindow}
	case c.Window > MaxWindow:
		return 0, RateConfigError{RateWindowTooLong}
	}
	millis := uint64(c.Window / time.Millisecond)
	if millis == 0 {
		return 0, RateConfigError{RateEmissionIntervalZero}
	}
	if c.Window%time.Millisecond != 0 {
		return 0, RateConfigError{RateWindowNotRepresentable}
	}
	burst := uint64(c.Burst)
	emission := (millis + burst - 1) / burst
	if emission == 0 {
		return 0, RateConfigError{RateEmissionIntervalZero}
	}
	return emission, nil
}

// Validate checks every field. The error is a [RateConfigError].
func (c RateConfig) Validate() error {
	_, err := c.emissionMS()
	return err
}

// RateDecision is what the limiter decided for one offer. The zero value is
// RateLimited, so an unset decision never allows.
type RateDecision uint8

const (
	// RateLimited: the key has used its budget.
	RateLimited RateDecision = iota
	// RateLimitedShared: the key has no slot and the shared overflow bucket
	// has no budget. This is the signature of a flood of distinct nicks.
	RateLimitedShared
	// RateAllowed: the offer is within the rate.
	RateAllowed
)

// IsAllowed reports whether d is RateAllowed.
func (d RateDecision) IsAllowed() bool { return d == RateAllowed }

// String returns the Rust variant name.
func (d RateDecision) String() string {
	switch d {
	case RateLimited:
		return "Limited"
	case RateLimitedShared:
		return "LimitedShared"
	case RateAllowed:
		return "Allowed"
	default:
		return "Invalid"
	}
}

// Fingerprinter maps a nick, already folded under the active casemapping, to a
// 64-bit fingerprint. It must not retain or modify folded, and it must not
// allocate if the limiter is to stay allocation-free after construction.
//
// A fingerprinter a remote party can predict lets it aim nicks at one probe
// window. Use [NewOfferRateLimiter], which keys maphash with a caller seed,
// unless a test needs a fixed function.
type Fingerprinter interface {
	Fingerprint(folded []byte) uint64 // the fingerprint of one folded nick
}

type maphashFingerprinter struct{ seed maphash.Seed }

func (m maphashFingerprinter) Fingerprint(folded []byte) uint64 {
	return maphash.Bytes(m.seed, folded)
}

type slot struct {
	used        bool
	fingerprint uint64
	// tat is the theoretical arrival time in milliseconds.
	tat uint64
}

type probeResult uint8

const (
	probeFound probeResult = iota
	probeFree
	probeFull
)

// OfferRateLimiter is a fixed-memory GCRA limiter keyed by IRC nick.
//
// See the package documentation for what it does and does not promise. It is
// not safe for concurrent use. A nil or zero OfferRateLimiter refuses every
// offer.
type OfferRateLimiter struct {
	fingerprinter Fingerprinter
	slots         []slot
	sharedTAT     uint64
	emission      uint64
	tolerance     uint64
	highWater     uint64
	mapping       proto.CaseMapping
	carryUntil    uint64
	remembered    [remembered]proto.CaseMapping
	folded        [MaxNickLen]byte
}

// NewOfferRateLimiter builds a limiter whose fingerprints are maphash keyed by
// seed. The seed should come from maphash.MakeSeed, so that a remote party
// cannot aim fingerprints at one probe window; a zero seed is refused with
// [ErrZeroSeed]. The Rust implementation drew a random key itself.
//
// All memory the limiter uses is allocated here.
func NewOfferRateLimiter(config RateConfig, seed maphash.Seed) (*OfferRateLimiter, error) {
	if seed == (maphash.Seed{}) {
		return nil, ErrZeroSeed
	}
	return NewOfferRateLimiterWithFingerprinter(config, maphashFingerprinter{seed})
}

// NewOfferRateLimiterWithFingerprinter builds a limiter with a chosen
// fingerprint function, for deterministic tests.
func NewOfferRateLimiterWithFingerprinter(config RateConfig, f Fingerprinter) (*OfferRateLimiter, error) {
	if f == nil {
		return nil, ErrNilFingerprinter
	}
	emission, err := config.emissionMS()
	if err != nil {
		return nil, err
	}
	burst := uint64(config.Burst)
	hi, tolerance := mulHi(burst-1, emission)
	if hi {
		tolerance = math.MaxUint64
	}
	size := 1
	for size < config.TrackedKeys {
		size <<= 1
	}
	l := &OfferRateLimiter{
		fingerprinter: f,
		slots:         make([]slot, size),
		emission:      emission,
		tolerance:     tolerance,
		mapping:       proto.CaseMappingRFC1459,
	}
	l.clearRemembered()
	return l, nil
}

func mulHi(a, b uint64) (bool, uint64) {
	if a != 0 && b > math.MaxUint64/a {
		return true, 0
	}
	return false, a * b
}

func satAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

func (l *OfferRateLimiter) valid() bool { return l != nil && len(l.slots) > 0 }

func (l *OfferRateLimiter) clearRemembered() {
	for i := range l.remembered {
		l.remembered[i] = noMapping
	}
}

// SlotCount returns the number of slots, which never changes. It is 0 for a
// nil or zero limiter.
func (l *OfferRateLimiter) SlotCount() int {
	if l == nil {
		return 0
	}
	return len(l.slots)
}

// CaseMapping returns the casemapping nicks are currently folded under.
func (l *OfferRateLimiter) CaseMapping() proto.CaseMapping {
	if l == nil {
		return proto.CaseMappingRFC1459
	}
	return l.mapping
}

// String shows the table size and mapping, and no nick.
func (l *OfferRateLimiter) String() string {
	return "OfferRateLimiter{slots: " + strconv.Itoa(l.SlotCount()) + ", mapping: " + l.CaseMapping().String() + "}"
}

// Check decides one offer from nick, at now since the caller's origin.
//
// It allocates nothing beyond what the Fingerprinter allocates. A nil or zero
// limiter returns RateLimited.
func (l *OfferRateLimiter) Check(nick []byte, now time.Duration) RateDecision {
	if !l.valid() {
		return RateLimited
	}
	ms := l.advance(now)
	if l.carryUntil <= ms {
		l.clearRemembered()
	}
	if len(nick) > MaxNickLen {
		return l.checkShared(ms, 0)
	}
	var floor uint64
	if l.carryAffects(nick) {
		floor = l.carryUntil
	}
	fingerprint := l.fingerprint(nick)
	result, index := l.probe(fingerprint, ms)
	switch result {
	case probeFound:
		s := &l.slots[index]
		if tat, ok := gcra(max(s.tat, floor), ms, l.emission, l.tolerance); ok {
			s.tat = tat
			return RateAllowed
		}
		return RateLimited
	case probeFree:
		// Inheriting the shared bucket stops a key from drawing on it and then
		// claiming a fresh slot for a second budget.
		start := max(floor, l.sharedTAT)
		if tat, ok := gcra(start, ms, l.emission, l.tolerance); ok {
			l.slots[index] = slot{used: true, fingerprint: fingerprint, tat: tat}
			return RateAllowed
		}
		// The shared bucket is the reason if it set the start.
		if l.sharedTAT > floor {
			return RateLimitedShared
		}
		return RateLimited
	default:
		return l.checkShared(ms, floor)
	}
}

// SetCaseMapping switches the casemapping that later nicks are folded under.
//
// Fingerprints already stored cannot be recomputed. A nick with a byte that
// folds differently under the old and new mapping would look new, so such nicks
// start with no spare budget until every existing bucket has refilled.
//
// It returns proto.ErrUnsupportedCaseMapping for a value that is not one of the
// three defined mappings, and ErrZeroLimiter for a nil or zero limiter; in both
// cases nothing changes.
func (l *OfferRateLimiter) SetCaseMapping(mapping proto.CaseMapping) error {
	if !l.valid() {
		return ErrZeroLimiter
	}
	switch mapping {
	case proto.CaseMappingRFC1459, proto.CaseMappingASCII, proto.CaseMappingRFC1459Strict:
	default:
		return proto.ErrUnsupportedCaseMapping
	}
	if mapping == l.mapping {
		return nil
	}
	if l.carryUntil <= l.highWater {
		l.clearRemembered()
	}
	newest := l.sharedTAT
	for i := range l.slots {
		if l.slots[i].used {
			newest = max(newest, l.slots[i].tat)
		}
	}
	l.carryUntil = max(l.carryUntil, newest)
	for i := range l.remembered {
		if l.remembered[i] == mapping {
			l.remembered[i] = noMapping
		}
	}
	old := l.mapping
	known := false
	for _, entry := range l.remembered {
		if entry == old {
			known = true
		}
	}
	if !known {
		stored := false
		for i := range l.remembered {
			if l.remembered[i] == noMapping {
				l.remembered[i] = old
				stored = true
				break
			}
		}
		// Unreachable while only three mappings exist. Failing closed keeps
		// differing nicks limited if more are ever added.
		if !stored {
			l.carryUntil = math.MaxUint64
		}
	}
	l.mapping = mapping
	return nil
}

// advance converts the caller's time and keeps it from running backwards.
func (l *OfferRateLimiter) advance(now time.Duration) uint64 {
	var millis uint64
	if now > 0 {
		millis = uint64(now / time.Millisecond)
	}
	effective := max(min(millis, maxNowMS), l.highWater)
	l.highWater = effective
	return effective
}

func (l *OfferRateLimiter) fingerprint(nick []byte) uint64 {
	n := copy(l.folded[:], nick)
	for i := range n {
		l.folded[i] = l.mapping.Fold(l.folded[i])
	}
	return l.fingerprinter.Fingerprint(l.folded[:n])
}

// carryAffects reports whether a remembered mapping would have folded nick
// differently.
func (l *OfferRateLimiter) carryAffects(nick []byte) bool {
	for _, old := range l.remembered {
		if old == noMapping || old == l.mapping {
			continue
		}
		for _, b := range nick {
			if old.Fold(b) != l.mapping.Fold(b) {
				return true
			}
		}
	}
	return false
}

// probe looks through the whole probe window before offering a free slot, so a
// key never gets a second slot.
func (l *OfferRateLimiter) probe(fingerprint, now uint64) (probeResult, int) {
	mask := uint64(len(l.slots) - 1)
	start := fingerprint & mask
	free := -1
	for step := range uint64(MaxProbe) {
		index := int((start + step) & mask)
		s := &l.slots[index]
		if s.used && s.fingerprint == fingerprint {
			return probeFound, index
		}
		// Only a fully refilled slot may be reused.
		if free < 0 && (!s.used || s.tat <= now) {
			free = index
		}
	}
	if free < 0 {
		return probeFull, 0
	}
	return probeFree, free
}

func (l *OfferRateLimiter) checkShared(now, floor uint64) RateDecision {
	if tat, ok := gcra(max(l.sharedTAT, floor), now, l.emission, l.tolerance); ok {
		l.sharedTAT = tat
		return RateAllowed
	}
	return RateLimitedShared
}

// gcra returns the new theoretical arrival time if an offer is allowed.
func gcra(tat, now, emission, tolerance uint64) (uint64, bool) {
	if tat <= satAdd(now, tolerance) {
		return satAdd(max(tat, now), emission), true
	}
	return 0, false
}
