// SPDX-License-Identifier: GPL-3.0-or-later

package rawline_test

import (
	"errors"
	"testing"

	"github.com/KRDucky/xdcc-core/internal/rawline"
	"github.com/KRDucky/xdcc-core/proto"
)

func TestNewValidatesAsProtoDoes(t *testing.T) {
	l, err := rawline.New[proto.OutboundLine]([]byte("JOIN #c"), proto.DefaultLineBudget())
	if err != nil || string(l.Bytes()) != "JOIN #c" {
		t.Fatalf("%v, %v", l, err)
	}
	if _, err := rawline.New[proto.OutboundLine]([]byte("JOIN #c\r\nQUIT"), proto.DefaultLineBudget()); !errors.Is(err, proto.OutboundError{Kind: proto.OutboundForbiddenByte}) {
		t.Fatalf("injection accepted: %v", err)
	}
	if _, err := rawline.New[string]([]byte("JOIN #c"), proto.DefaultLineBudget()); err == nil {
		t.Fatal("mismatched types accepted")
	}
}
