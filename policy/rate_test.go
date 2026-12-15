// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

func limiter(t testing.TB, burst int, windowS int, keys int) *OfferRateLimiter {
	t.Helper()
	l, err := NewOfferRateLimiterWithFingerprinter(RateConfig{Burst: burst, Window: time.Duration(windowS) * time.Second, TrackedKeys: keys}, FNV{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func at(secs int) time.Duration { return time.Duration(secs) * time.Second }

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func want(t *testing.T, got, expected RateDecision) {
	t.Helper()
	if got != expected {
		t.Fatalf("got %v, want %v", got, expected)
	}
}

func cfg(burst int, window time.Duration, keys int) RateConfig {
	return RateConfig{Burst: burst, Window: window, TrackedKeys: keys}
}

func TestEachCeilingIsAcceptedAndOneMoreIsRefused(t *testing.T) {
	day := 86_400 * time.Second
	if MaxWindow != day {
		t.Fatal(MaxWindow)
	}
	cases := []struct {
		c    RateConfig
		want error
	}{
		{cfg(MaxBurst, day, 1), nil},
		{cfg(MaxBurst+1, day, 1), RateConfigError{RateBurstTooLarge}},
		{cfg(1, time.Minute, MaxTrackedKeys), nil},
		{cfg(1, time.Minute, MaxTrackedKeys+1), RateConfigError{RateTooManyTrackedKeys}},
		{cfg(1, day+time.Millisecond, 1), RateConfigError{RateWindowTooLong}},
	}
	for _, c := range cases {
		if err := c.c.Validate(); err != c.want {
			t.Errorf("%+v: %v", c.c, err)
		}
	}
}

func TestANickOfTheMaximumLengthIsTrackedAndALongerOneIsNot(t *testing.T) {
	longest := bytes.Repeat([]byte("n"), MaxNickLen)
	l := limiter(t, 1, 60, 4)
	want(t, l.Check(longest, 0), RateAllowed)
	want(t, l.Check(longest, 0), RateLimited)
	over := bytes.Repeat([]byte("n"), MaxNickLen+1)
	want(t, l.Check(over, 0), RateAllowed)
	want(t, l.Check(over, 0), RateLimitedShared)
}

// Slots must spread across the table, or most of it would go unused.
func TestKeysSpreadAcrossTheWholeTable(t *testing.T) {
	for _, l := range []*OfferRateLimiter{limiter(t, 1, 60, 256), mustMaphash(t, 256)} {
		tracked := 0
		for i := range 200 {
			nick := []byte(fmt.Sprintf("nick%d", i))
			l.Check(nick, 0)
			if l.Check(nick, 0) == RateLimited {
				tracked++
			}
		}
		if tracked <= MaxProbe*4 {
			t.Fatal(tracked)
		}
	}
}

func mustMaphash(t testing.TB, keys int) *OfferRateLimiter {
	l, err := NewOfferRateLimiter(cfg(1, time.Minute, keys), maphash.MakeSeed())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestStringShowsSizeAndNoNick(t *testing.T) {
	l := limiter(t, 1, 60, 4)
	l.Check([]byte("secretnick"), 0)
	text := l.String()
	if !strings.Contains(text, "slots: 4") || strings.Contains(text, "secretnick") {
		t.Fatal(text)
	}
}

// A new key inherits the shared bucket even when a slot is free, so a key that
// spent the shared budget cannot take a fresh slot. The cost is that other new
// keys wait too, for at most one window.
func TestNewKeysWaitForTheSharedBucketEvenWithAFreeSlot(t *testing.T) {
	l := limiter(t, 3, 60, 1)
	want(t, l.Check([]byte("holder"), at(0)), RateAllowed)
	for range 3 {
		want(t, l.Check([]byte("flood"), at(19)), RateAllowed)
	}
	want(t, l.Check([]byte("flood"), at(19)), RateLimitedShared)
	want(t, l.Check([]byte("newcomer"), at(20)), RateLimitedShared)
	want(t, l.Check([]byte("newcomer"), at(38)), RateLimitedShared)
	want(t, l.Check([]byte("newcomer"), at(39)), RateAllowed)
}

func TestDefaultAdmitsFiveThenOneEveryTwelveSeconds(t *testing.T) {
	l := limiter(t, 5, 60, 16)
	for range 5 {
		want(t, l.Check([]byte("bot"), 0), RateAllowed)
	}
	want(t, l.Check([]byte("bot"), 0), RateLimited)
	want(t, l.Check([]byte("bot"), ms(11_999)), RateLimited)
	want(t, l.Check([]byte("bot"), at(12)), RateAllowed)
	want(t, l.Check([]byte("bot"), at(12)), RateLimited)
}

func TestNineOffersFitInOneWindow(t *testing.T) {
	l := limiter(t, 5, 60, 16)
	allowed := 0
	for _, s := range []int{0, 0, 0, 0, 0, 12, 24, 36, 48, 59} {
		if l.Check([]byte("bot"), at(s)).IsAllowed() {
			allowed++
		}
	}
	if allowed != 9 {
		t.Fatal(allowed)
	}
	want(t, l.Check([]byte("bot"), at(60)), RateAllowed)
}

func TestBackwardTimeNeitherRefillsNorPanics(t *testing.T) {
	l := limiter(t, 2, 60, 16)
	want(t, l.Check([]byte("a"), at(100)), RateAllowed)
	want(t, l.Check([]byte("a"), at(100)), RateAllowed)
	want(t, l.Check([]byte("a"), at(0)), RateLimited)
	want(t, l.Check([]byte("a"), 0), RateLimited)
	want(t, l.Check([]byte("a"), -time.Hour), RateLimited)
	want(t, l.Check([]byte("a"), at(130)), RateAllowed)
}

func TestExtremeTimesAreClamped(t *testing.T) {
	l := limiter(t, 2, 60, 16)
	top := time.Duration(math.MaxInt64)
	want(t, l.Check([]byte("a"), top), RateAllowed)
	want(t, l.Check([]byte("a"), top), RateAllowed)
	want(t, l.Check([]byte("a"), top), RateLimited)
}

func TestNicksFoldUnderTheCurrentMapping(t *testing.T) {
	l := limiter(t, 1, 60, 16)
	want(t, l.Check([]byte("Bot[1]"), 0), RateAllowed)
	want(t, l.Check([]byte("bot{1}"), 0), RateLimited)
	want(t, l.Check([]byte("BOT[1]"), 0), RateLimited)
}

func TestOversizedNicksUseTheSharedBucket(t *testing.T) {
	l := limiter(t, 1, 60, 16)
	long := bytes.Repeat([]byte("x"), MaxNickLen+1)
	want(t, l.Check(long, 0), RateAllowed)
	want(t, l.Check(long, 0), RateLimitedShared)
	want(t, l.Check([]byte("fine"), 0), RateLimitedShared)
	want(t, l.Check([]byte("fine"), at(60)), RateAllowed)
}

func TestCollidingFingerprintsShareOneBucketWhichOnlyLimitsMore(t *testing.T) {
	l, err := NewOfferRateLimiterWithFingerprinter(RateConfig{Burst: 1, Window: time.Minute, TrackedKeys: 16}, Constant{})
	if err != nil {
		t.Fatal(err)
	}
	want(t, l.Check([]byte("one"), 0), RateAllowed)
	want(t, l.Check([]byte("two"), 0), RateLimited)
}

func TestASlotWithBudgetLeftIsNeverEvicted(t *testing.T) {
	l := limiter(t, 5, 60, 1)
	for range 5 {
		want(t, l.Check([]byte("attacked"), 0), RateAllowed)
	}
	want(t, l.Check([]byte("other"), 0), RateAllowed)
	want(t, l.Check([]byte("attacked"), at(1)), RateLimited)
	want(t, l.Check([]byte("attacked"), at(11)), RateLimited)
}

func TestARefilledSlotIsReclaimed(t *testing.T) {
	l := limiter(t, 5, 60, 1)
	want(t, l.Check([]byte("first"), 0), RateAllowed)
	for range 5 {
		want(t, l.Check([]byte("second"), at(12)), RateAllowed)
	}
	want(t, l.Check([]byte("second"), at(12)), RateLimited)
}

func TestAFloodOfNewNicksDelaysANewNickButNotATrackedOne(t *testing.T) {
	l := limiter(t, 5, 60, 16)
	for key := range 16 {
		uses := 5
		if key == 0 {
			uses = 1
		}
		for range uses {
			want(t, l.Check([]byte(fmt.Sprintf("tracked%d", key)), 0), RateAllowed)
		}
	}
	for key := range 5 {
		want(t, l.Check([]byte(fmt.Sprintf("flood%d", key)), 0), RateAllowed)
	}
	want(t, l.Check([]byte("flood5"), 0), RateLimitedShared)
	want(t, l.Check([]byte("friend"), 0), RateLimitedShared)
	want(t, l.Check([]byte("friend"), ms(11_999)), RateLimitedShared)
	want(t, l.Check([]byte("tracked0"), 0), RateAllowed)
	want(t, l.Check([]byte("flood6"), at(12)), RateAllowed)
	want(t, l.Check([]byte("friend"), at(12)), RateLimitedShared)
	want(t, l.Check([]byte("friend"), at(60)), RateAllowed)
}

func TestChangingTheCasemappingDoesNotResetABudget(t *testing.T) {
	l := limiter(t, 1, 60, 16)
	if l.CaseMapping() != proto.CaseMappingRFC1459 {
		t.Fatal(l.CaseMapping())
	}
	want(t, l.Check([]byte("a[1]"), 0), RateAllowed)
	want(t, l.Check([]byte("plain"), 0), RateAllowed)
	if err := l.SetCaseMapping(proto.CaseMappingASCII); err != nil {
		t.Fatal(err)
	}
	if l.CaseMapping() != proto.CaseMappingASCII {
		t.Fatal(l.CaseMapping())
	}
	want(t, l.Check([]byte("a[1]"), 0), RateLimited)
	want(t, l.Check([]byte("plain"), 0), RateLimited)
	want(t, l.Check([]byte("newcomer"), 0), RateAllowed)
	want(t, l.Check([]byte("b[2]"), at(30)), RateLimited)
	want(t, l.Check([]byte("b[2]"), at(60)), RateAllowed)
	want(t, l.Check([]byte("a[1]"), at(120)), RateAllowed)
}

func TestSwitchingBackCannotRecoverASpentBudget(t *testing.T) {
	l := limiter(t, 2, 60, 16)
	want(t, l.Check([]byte("a[1]"), 0), RateAllowed)
	_ = l.SetCaseMapping(proto.CaseMappingASCII)
	want(t, l.Check([]byte("a[1]"), 0), RateAllowed)
	_ = l.SetCaseMapping(proto.CaseMappingRFC1459)
	want(t, l.Check([]byte("a[1]"), 0), RateLimited)
	_ = l.SetCaseMapping(proto.CaseMappingRFC1459)
	want(t, l.Check([]byte("a[1]"), 0), RateLimited)
	want(t, l.Check([]byte("a[1]"), at(30)), RateAllowed)
}

func TestTheCarryEndsWhenEverythingHasRefilled(t *testing.T) {
	l := limiter(t, 1, 60, 16)
	want(t, l.Check([]byte("a[1]"), 0), RateAllowed)
	_ = l.SetCaseMapping(proto.CaseMappingASCII)
	want(t, l.Check([]byte("b[1]"), at(60)), RateAllowed)
	want(t, l.Check([]byte("b[1]"), at(60)), RateLimited)
	want(t, l.Check([]byte("b[1]"), at(120)), RateAllowed)
}

func TestConfigValidationNamesEachProblem(t *testing.T) {
	base := DefaultRateConfig()
	cases := []struct {
		change func(*RateConfig)
		kind   RateConfigErrorKind
	}{
		{func(c *RateConfig) { c.Burst = 0 }, RateZeroBurst},
		{func(c *RateConfig) { c.Burst = MaxBurst + 1 }, RateBurstTooLarge},
		{func(c *RateConfig) { c.TrackedKeys = 0 }, RateZeroTrackedKeys},
		{func(c *RateConfig) { c.TrackedKeys = MaxTrackedKeys + 1 }, RateTooManyTrackedKeys},
		{func(c *RateConfig) { c.Window = 0 }, RateZeroWindow},
		{func(c *RateConfig) { c.Window = MaxWindow + time.Millisecond }, RateWindowTooLong},
		{func(c *RateConfig) { c.Window = 1500 * time.Microsecond }, RateWindowNotRepresentable},
		{func(c *RateConfig) { c.Window = 999 * time.Microsecond }, RateEmissionIntervalZero},
		{func(c *RateConfig) { c.Burst = -1 }, RateNegativeBurst},
		{func(c *RateConfig) { c.TrackedKeys = -1 }, RateNegativeTrackedKeys},
		{func(c *RateConfig) { c.Window = -time.Second }, RateNegativeWindow},
	}
	for _, c := range cases {
		config := base
		c.change(&config)
		if err := config.Validate(); err != (RateConfigError{c.kind}) {
			t.Errorf("%v: %v", c.kind, err)
		}
	}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	if e, _ := base.emissionMS(); e != 12_000 {
		t.Fatal(e)
	}
}

func TestEmissionRoundsUp(t *testing.T) {
	if e, _ := (RateConfig{Burst: 7, Window: 100 * time.Millisecond, TrackedKeys: 1024}).emissionMS(); e != 15 {
		t.Fatal(e)
	}
}

func TestErrorTextsMatchRust(t *testing.T) {
	texts := map[RateConfigErrorKind]string{
		RateZeroBurst:              "burst is zero",
		RateBurstTooLarge:          "burst is too large",
		RateZeroTrackedKeys:        "tracked keys is zero",
		RateTooManyTrackedKeys:     "too many tracked keys",
		RateZeroWindow:             "window is zero",
		RateWindowTooLong:          "window is too long",
		RateWindowNotRepresentable: "window is not a whole number of milliseconds",
		RateEmissionIntervalZero:   "emission interval rounds to zero",
	}
	for k, text := range texts {
		if (RateConfigError{k}).Error() != text {
			t.Errorf("%v", k)
		}
	}
}

func TestConstructorAndZeroValueGuards(t *testing.T) {
	if _, err := NewOfferRateLimiter(DefaultRateConfig(), maphash.Seed{}); err != ErrZeroSeed {
		t.Fatal(err)
	}
	if _, err := NewOfferRateLimiterWithFingerprinter(DefaultRateConfig(), nil); err != ErrNilFingerprinter {
		t.Fatal(err)
	}
	var zero OfferRateLimiter
	var nilLimiter *OfferRateLimiter
	for _, l := range []*OfferRateLimiter{&zero, nilLimiter} {
		want(t, l.Check([]byte("x"), 0), RateLimited)
		if l.SetCaseMapping(proto.CaseMappingASCII) != ErrZeroLimiter || l.SlotCount() != 0 {
			t.Fatal("zero limiter")
		}
	}
	l := limiter(t, 1, 60, 4)
	if l.SetCaseMapping(proto.CaseMapping(9)) != proto.ErrUnsupportedCaseMapping || l.CaseMapping() != proto.CaseMappingRFC1459 {
		t.Fatal("unsupported mapping")
	}
}

func TestTheDecisionZeroValueDoesNotAllow(t *testing.T) {
	var d RateDecision
	if d.IsAllowed() {
		t.Fatal()
	}
}
