// SPDX-License-Identifier: GPL-3.0-or-later

package policy

import (
	"errors"
	"testing"
	"time"

	"github.com/KRDucky/xdcc-core/proto"
)

func TestTheRateConfigCarriesTheConfiguredValues(t *testing.T) {
	c := DefaultLimitsConfig()
	c.OffersPerWindow, c.OfferWindow, c.TrackedOfferKeys = 7, 90*time.Second, 33
	limits, err := NewLimits(c)
	if err != nil {
		t.Fatal(err)
	}
	if r := limits.RateConfig(); r != (RateConfig{7, 90 * time.Second, 33}) {
		t.Fatal(r)
	}
}

func TestDefaultsAreValidAndMatchTheSecurityTable(t *testing.T) {
	limits, err := NewLimits(DefaultLimitsConfig())
	if err != nil || limits != DefaultLimits() {
		t.Fatal(err)
	}
	c := limits.Config()
	if c.MaxConcurrentTransfers != 4 || c.MaxFileSize != 64<<30 || c.ReadBuffer != 256<<10 || c.OfferWindow != time.Minute {
		t.Fatal(c)
	}
	if FilenameInputLen != 512 || InboundLineLen != proto.MaxLineLen || limits.RateConfig() != DefaultRateConfig() {
		t.Fatal()
	}
}

func refusedLimits(t *testing.T, change func(*LimitsConfig)) error {
	t.Helper()
	c := DefaultLimitsConfig()
	change(&c)
	_, err := NewLimits(c)
	if err == nil {
		t.Fatal("accepted")
	}
	return err
}

func TestEveryZeroIsRefused(t *testing.T) {
	cases := []struct {
		field  string
		change func(*LimitsConfig)
	}{
		{"max_concurrent_transfers", func(c *LimitsConfig) { c.MaxConcurrentTransfers = 0 }},
		{"max_per_bot_transfers", func(c *LimitsConfig) { c.MaxPerBotTransfers = 0 }},
		{"max_file_size", func(c *LimitsConfig) { c.MaxFileSize = 0 }},
		{"read_buffer", func(c *LimitsConfig) { c.ReadBuffer = 0 }},
		{"event_ring", func(c *LimitsConfig) { c.EventRing = 0 }},
		{"transfer_mailbox", func(c *LimitsConfig) { c.TransferMailbox = 0 }},
		{"storage_queue", func(c *LimitsConfig) { c.StorageQueue = 0 }},
		{"irc_inbound", func(c *LimitsConfig) { c.IRCInbound = 0 }},
		{"irc_outbound", func(c *LimitsConfig) { c.IRCOutbound = 0 }},
		{"finished_outcomes", func(c *LimitsConfig) { c.FinishedOutcomes = 0 }},
		{"reconcile_attempts", func(c *LimitsConfig) { c.ReconcileAttempts = 0 }},
		{"bot_notice_bytes", func(c *LimitsConfig) { c.BotNoticeBytes = 0 }},
	}
	for _, c := range cases {
		if err := refusedLimits(t, c.change); err != (LimitsError{Kind: LimitsZero, Field: c.field}) {
			t.Errorf("%s: %v", c.field, err)
		}
	}
	rate := func(k RateConfigErrorKind) error { return LimitsError{Kind: LimitsRate, Rate: RateConfigError{k}} }
	if err := refusedLimits(t, func(c *LimitsConfig) { c.OffersPerWindow = 0 }); err != rate(RateZeroBurst) {
		t.Error(err)
	}
	if err := refusedLimits(t, func(c *LimitsConfig) { c.OfferWindow = 0 }); err != rate(RateZeroWindow) {
		t.Error(err)
	}
	err := refusedLimits(t, func(c *LimitsConfig) { c.TrackedOfferKeys = 0 })
	if err != rate(RateZeroTrackedKeys) {
		t.Error(err)
	}
	var r RateConfigError
	if !errors.As(err, &r) || r.Kind != RateZeroTrackedKeys || err.Error() != "rate limit: tracked keys is zero" {
		t.Error(err)
	}
	if err := refusedLimits(t, func(c *LimitsConfig) { c.ReadBuffer = -1 }); err != (LimitsError{Kind: LimitsNegative, Field: "read_buffer"}) {
		t.Error(err)
	}
}

func TestCeilingsAndRelationsAreEnforced(t *testing.T) {
	cases := []struct {
		change func(*LimitsConfig)
		want   error
	}{
		{func(c *LimitsConfig) { c.MaxPerBotTransfers = 5 }, LimitsError{Kind: LimitsPerBotExceedsConcurrent}},
		{func(c *LimitsConfig) { c.ReadBuffer = MaxReadBuffer + 1 }, LimitsError{Kind: LimitsTooLarge, Field: "read_buffer"}},
		{func(c *LimitsConfig) { c.BotNoticeBytes = MaxBotNoticeBytes + 1 }, LimitsError{Kind: LimitsTooLarge, Field: "bot_notice_bytes"}},
		{func(c *LimitsConfig) { c.EventRing = MaxCapacity + 1 }, LimitsError{Kind: LimitsTooLarge, Field: "event_ring"}},
		{func(c *LimitsConfig) { c.TrackedOfferKeys = MaxCapacity + 1 }, LimitsError{Kind: LimitsTooLarge, Field: "tracked_offer_keys"}},
		{func(c *LimitsConfig) { c.MaxConcurrentTransfers = MaxConcurrentTransfers + 1 }, LimitsError{Kind: LimitsTooLarge, Field: "max_concurrent_transfers"}},
		{func(c *LimitsConfig) { c.OfferWindow = 86_401 * time.Second }, LimitsError{Kind: LimitsRate, Rate: RateConfigError{RateWindowTooLong}}},
		{func(c *LimitsConfig) { c.OfferWindow = 1500 * time.Microsecond }, LimitsError{Kind: LimitsRate, Rate: RateConfigError{RateWindowNotRepresentable}}},
		{func(c *LimitsConfig) { c.OfferWindow = 10 * time.Microsecond }, LimitsError{Kind: LimitsRate, Rate: RateConfigError{RateEmissionIntervalZero}}},
	}
	for _, c := range cases {
		if err := refusedLimits(t, c.change); err != c.want {
			t.Errorf("%v, want %v", err, c.want)
		}
	}
}

func TestTheCeilingsKeepTheMemoryProductAtOrUnderTheCap(t *testing.T) {
	c := DefaultLimitsConfig()
	c.MaxConcurrentTransfers, c.ReadBuffer = MaxConcurrentTransfers, MaxReadBuffer
	if _, err := NewLimits(c); err != nil {
		t.Fatal(err)
	}
	c.ReadBuffer++
	if _, err := NewLimits(c); err != (LimitsError{Kind: LimitsTooLarge, Field: "read_buffer"}) {
		t.Fatal(err)
	}
	if uint64(MaxConcurrentTransfers*MaxReadBuffer) != MaxTotalBytes {
		t.Fatal()
	}
}

func TestLimitsErrorTexts(t *testing.T) {
	cases := map[string]LimitsError{
		"read_buffer is zero":                           {Kind: LimitsZero, Field: "read_buffer"},
		"read_buffer is too large":                      {Kind: LimitsTooLarge, Field: "read_buffer"},
		"per-bot transfers exceed concurrent transfers": {Kind: LimitsPerBotExceedsConcurrent},
		"buffers for all transfers are too large":       {Kind: LimitsMemoryProduct},
		"rate limit: burst is zero":                     {Kind: LimitsRate, Rate: RateConfigError{RateZeroBurst}},
	}
	for want, e := range cases {
		if e.Error() != want {
			t.Errorf("%q", e.Error())
		}
	}
}
