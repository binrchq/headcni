//go:build !windows
// +build !windows

package iptables

import (
	"testing"

	"github.com/coreos/go-iptables/iptables"
)

func TestGetIptablesRestoreCommand(t *testing.T) {
	// Test IPv4
	cmd := getIptablesRestoreCommand(iptables.ProtocolIPv4)
	if cmd != ipTablesRestoreCmd {
		t.Errorf("Expected %s, got %s", ipTablesRestoreCmd, cmd)
	}

	// Test IPv6
	cmd = getIptablesRestoreCommand(iptables.ProtocolIPv6)
	if cmd != ip6TablesRestoreCmd {
		t.Errorf("Expected %s, got %s", ip6TablesRestoreCmd, cmd)
	}
}

func TestGetIptablesCommand(t *testing.T) {
	// Test IPv4
	cmd := getIptablesCommand(iptables.ProtocolIPv4)
	if cmd != ipTablesCmd {
		t.Errorf("Expected %s, got %s", ipTablesCmd, cmd)
	}

	// Test IPv6
	cmd = getIptablesCommand(iptables.ProtocolIPv6)
	if cmd != ip6TablesCmd {
		t.Errorf("Expected %s, got %s", ip6TablesCmd, cmd)
	}
}

func TestBuildIPTablesRestorePayload(t *testing.T) {
	rules := IPTablesRestoreRules{
		"nat": []IPTablesRestoreRuleSpec{
			{"-A", "POSTROUTING", "-j", "HEADCNI-POSTRTG"},
			{"-A", "HEADCNI-POSTRTG", "-j", "MASQUERADE"},
		},
		"filter": []IPTablesRestoreRuleSpec{
			{"-A", "FORWARD", "-j", "HEADCNI-FWD"},
		},
	}

	payload := buildIPTablesRestorePayload(rules)

	// Check that the payload contains expected content
	expectedContent := []string{
		"*nat",
		"-A POSTROUTING -j HEADCNI-POSTRTG",
		"-A HEADCNI-POSTRTG -j MASQUERADE",
		"COMMIT",
		"*filter",
		"-A FORWARD -j HEADCNI-FWD",
		"COMMIT",
	}

	for _, content := range expectedContent {
		if !contains(payload, content) {
			t.Errorf("Payload should contain %s", content)
		}
	}
}
