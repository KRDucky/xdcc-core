// SPDX-License-Identifier: GPL-3.0-or-later

package main

import "testing"

func TestReadyURL(t *testing.T) {
	for in, want := range map[string]string{":5510": "127.0.0.1:5510", "0.0.0.0:80": "127.0.0.1:80", "[::]:80": "127.0.0.1:80",
		"192.168.1.5:80": "192.168.1.5:80", "[::1]:80": "[::1]:80", "localhost:80": "localhost:80"} {
		if got, err := readyURL(in); err != nil || got != "http://"+want+"/api/v1/ready" {
			t.Errorf("readyURL(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := readyURL("5510"); err == nil {
		t.Error("an address without a port passed")
	}
}
