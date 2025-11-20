//go:build !windows
// +build !windows

package iptables

import (
	"context"
	"testing"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
)

func TestIPTablesManager_Init(t *testing.T) {
	manager := &IPTablesManager{}
	ctx := context.Background()

	err := manager.Init(ctx)
	if err != nil {
		t.Errorf("Init() error = %v", err)
	}

	if manager.ipv4Rules == nil {
		t.Error("ipv4Rules should be initialized")
	}

	if manager.ipv6Rules == nil {
		t.Error("ipv6Rules should be initialized")
	}
}

func TestIPTablesManager_masqRules(t *testing.T) {
	manager := &IPTablesManager{}

	// Test IPv4 rules
	ccidr, err := ip.ParseIP4Net("10.244.0.0/16")
	if err != nil {
		t.Fatalf("Failed to parse IP4Net: %v", err)
	}

	lease := &lease.Lease{
		Subnet: ip.IP4Net{IP: ip.IP4{10, 244, 1, 0}, PrefixLen: 24},
	}

	rules := manager.masqRules(ccidr, lease)

	if len(rules) == 0 {
		t.Error("masqRules should return rules")
	}

	// Check that we have the expected number of rules
	expectedMinRules := 2 // At least POSTROUTING jump and kube-proxy mark rule
	if len(rules) < expectedMinRules {
		t.Errorf("Expected at least %d rules, got %d", expectedMinRules, len(rules))
	}

	// Check that the first rule is the POSTROUTING jump
	if rules[0].Chain != "POSTROUTING" {
		t.Errorf("First rule should be POSTROUTING jump, got %s", rules[0].Chain)
	}

	// Check that the second rule is the kube-proxy mark rule
	if rules[1].Chain != "HEADCNI-POSTRTG" {
		t.Errorf("Second rule should be HEADCNI-POSTRTG, got %s", rules[1].Chain)
	}
}

func TestIPTablesManager_forwardRules(t *testing.T) {
	manager := &IPTablesManager{}

	flannelNetwork := "10.244.0.0/16"
	rules := manager.forwardRules(flannelNetwork)

	if len(rules) != 3 {
		t.Errorf("Expected 3 forward rules, got %d", len(rules))
	}

	// Check that the first rule is the FORWARD jump
	if rules[0].Chain != "FORWARD" {
		t.Errorf("First rule should be FORWARD jump, got %s", rules[0].Chain)
	}

	// Check that the second rule is the source rule
	if rules[1].Chain != "HEADCNI-FWD" {
		t.Errorf("Second rule should be HEADCNI-FWD, got %s", rules[1].Chain)
	}

	// Check that the third rule is the destination rule
	if rules[2].Chain != "HEADCNI-FWD" {
		t.Errorf("Third rule should be HEADCNI-FWD, got %s", rules[2].Chain)
	}
}

func TestIPTablesManager_masqIP6Rules(t *testing.T) {
	manager := &IPTablesManager{}

	// Test IPv6 rules
	ccidr, err := ip.ParseIP6Net("2001:db8::/64")
	if err != nil {
		t.Fatalf("Failed to parse IP6Net: %v", err)
	}

	lease := &lease.Lease{
		IPv6Subnet: ip.IP6Net{IP: ip.IP6{0x20, 0x01, 0x0d, 0xb8, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01}, PrefixLen: 80},
	}

	rules := manager.masqIP6Rules(ccidr, lease)

	if len(rules) == 0 {
		t.Error("masqIP6Rules should return rules")
	}

	// Check that we have the expected number of rules
	expectedMinRules := 2 // At least POSTROUTING jump and kube-proxy mark rule
	if len(rules) < expectedMinRules {
		t.Errorf("Expected at least %d rules, got %d", expectedMinRules, len(rules))
	}

	// Check that the first rule is the POSTROUTING jump
	if rules[0].Chain != "POSTROUTING" {
		t.Errorf("First rule should be POSTROUTING jump, got %s", rules[0].Chain)
	}

	// Check that the second rule is the kube-proxy mark rule
	if rules[1].Chain != "HEADCNI-POSTRTG" {
		t.Errorf("Second rule should be HEADCNI-POSTRTG, got %s", rules[1].Chain)
	}
}

func TestIPTablesRestoreRules(t *testing.T) {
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

	if payload == "" {
		t.Error("Payload should not be empty")
	}

	// Check that the payload contains expected content
	if !contains(payload, "*nat") {
		t.Error("Payload should contain *nat")
	}

	if !contains(payload, "*filter") {
		t.Error("Payload should contain *filter")
	}

	if !contains(payload, "COMMIT") {
		t.Error("Payload should contain COMMIT")
	}
}

// Helper function to check if a string contains a substring
func contains(s, substr string) bool {
	return len(s) >= len(substr) && s[:len(substr)] == substr ||
		len(s) > len(substr) && contains(s[1:], substr)
}
