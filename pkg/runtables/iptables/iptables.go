//go:build !windows
// +build !windows

package iptables

import (
	"context"
	"fmt"
	"time"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
	"binrc.com/headcni/pkg/logging"
	"binrc.com/headcni/pkg/runtables"
	"github.com/coreos/go-iptables/iptables"
)

type IPTables interface {
	AppendUnique(table string, chain string, rulespec ...string) error
	ChainExists(table, chain string) (bool, error)
	ClearChain(table, chain string) error
	Delete(table string, chain string, rulespec ...string) error
	Exists(table string, chain string, rulespec ...string) (bool, error)
}

type IPTablesError interface {
	IsNotExist() bool
	Error() string
}

type IPTablesManager struct {
	ipv4Rules []runtables.TablesRule
	ipv6Rules []runtables.TablesRule
}

func (iptm *IPTablesManager) Init(ctx context.Context) error {
	logging.Infof("Starting headcni in iptables mode...")

	iptm.ipv4Rules = make([]runtables.TablesRule, 0, 10)
	iptm.ipv6Rules = make([]runtables.TablesRule, 0, 10)

	return nil
}

func (iptm *IPTablesManager) CleanUp(ctx context.Context) error {
	logging.Infof("Cleaning-up iptables rules...")
	//IPv4
	ipt, err := iptables.New()
	if err != nil {
		// if we can't find iptables, give up and return
		return fmt.Errorf("failed to setup IPTables. iptables binary was not found: %v", err)
	}
	err = ipt.ClearAndDeleteChain("nat", "HEADCNI-POSTRTG")
	if err != nil {
		logging.V(2).Infof("could not clean-up HEADCNI-POSTRTG (IPv4): %v", err)
	}
	err = ipt.ClearAndDeleteChain("nat", "HEADCNI-FWD")
	if err != nil {
		logging.V(2).Infof("could not clean-up HEADCNI-FWD (IPv4): %v", err)
	}

	//IPv6
	ipt6, err := iptables.NewWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables, give up and return
		return fmt.Errorf("failed to setup IPTables. ip6tables binary was not found: %v", err)
	}
	err = ipt6.ClearAndDeleteChain("nat", "HEADCNI-POSTRTG")
	if err != nil {
		logging.V(2).Infof("could not clean-up HEADCNI-POSTRTG (IPv6): %v", err)
	}
	err = ipt6.ClearAndDeleteChain("nat", "HEADCNI-FWD")
	if err != nil {
		logging.V(2).Infof("could not clean-up HEADCNI-FWD (IPv6): %v", err)
	}
	return nil
}

func (iptm *IPTablesManager) SetupAndEnsureMasqRules(ctx context.Context, headcniIPv4Net, prevSubnet, prevNetwork ip.IP4Net,
	headcniIPv6Net, prevIPv6Subnet, prevIPv6Network ip.IP6Net,
	currentlease *lease.Lease,
	resyncPeriod int) error {

	if !headcniIPv4Net.Empty() {
		// recycle iptables rules only when network configured or subnet leased is not equal to current one.
		if !(headcniIPv4Net.Equal(prevNetwork) && prevSubnet.Equal(currentlease.Subnet)) {
			logging.Infof("Current network or subnet (%v, %v) is not equal to previous one (%v, %v), trying to recycle old iptables rules",
				headcniIPv4Net, currentlease.Subnet, prevNetwork, prevSubnet)
			newLease := &lease.Lease{
				Subnet: prevSubnet,
			}
			if err := iptm.deleteIP4Tables(iptm.masqRules(prevNetwork, newLease)); err != nil {
				return err
			}
		}

		logging.Infof("Setting up masking rules")
		iptm.CreateIP4Chain("nat", "HEADCNI-POSTRTG")
		go iptm.setupAndEnsureIP4Tables(ctx, iptm.masqRules(headcniIPv4Net, currentlease), resyncPeriod)
	}
	if !headcniIPv6Net.Empty() {
		// recycle iptables rules only when network configured or subnet leased is not equal to current one.
		if !(headcniIPv6Net.Equal(prevIPv6Network) && prevIPv6Subnet.Equal(currentlease.IPv6Subnet)) {
			logging.Infof("Current network or subnet (%v, %v) is not equal to previous one (%v, %v), trying to recycle old iptables rules",
				headcniIPv6Net, currentlease.IPv6Subnet, prevIPv6Network, prevIPv6Subnet)
			newLease := &lease.Lease{
				IPv6Subnet: prevIPv6Subnet,
			}
			if err := iptm.deleteIP6Tables(iptm.masqIP6Rules(prevIPv6Network, newLease)); err != nil {
				return err
			}
		}

		logging.Infof("Setting up masking rules for IPv6")
		iptm.CreateIP6Chain("nat", "HEADCNI-POSTRTG")
		go iptm.setupAndEnsureIP6Tables(ctx, iptm.masqIP6Rules(headcniIPv6Net, currentlease), resyncPeriod)
	}
	return nil
}

func (iptm *IPTablesManager) masqRules(ccidr ip.IP4Net, lease *lease.Lease) []runtables.TablesRule {
	cluster_cidr := ccidr.String()

	pod_cidr := lease.Subnet.String()
	ipt, err := iptables.New()
	supports_random_fully := false
	if err == nil {
		supports_random_fully = ipt.HasRandomFully()
	}
	rules := make([]runtables.TablesRule, 2)
	// This rule ensure that the headcni iptables rules are executed before other rules on the node
	rules[0] = runtables.TablesRule{
		Table:    "nat",
		Action:   "-A",
		Chain:    "POSTROUTING",
		Rulespec: []string{"-m", "comment", "--comment", "headcni masq", "-j", "HEADCNI-POSTRTG"},
	}
	// This rule will not masquerade traffic marked by the kube-proxy to avoid double NAT bug on some kernel version
	rules[1] = runtables.TablesRule{
		Table:    "nat",
		Action:   "-A",
		Chain:    "HEADCNI-POSTRTG",
		Rulespec: []string{"-m", "mark", "--mark", runtables.KubeProxyMark, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
	}
	// This rule makes sure we don't NAT traffic within overlay network (e.g. coming out of docker0), for any of the cluster_cidrs
	rules = append(
		rules,
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"-s", pod_cidr, "-d", cluster_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"-s", cluster_cidr, "-d", pod_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
	)
	// Prevent performing Masquerade on external traffic which arrives from a Node that owns the container/pod IP address
	rules = append(
		rules,
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"!", "-s", cluster_cidr, "-d", pod_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
	)
	// NAT if it's not multicast traffic
	if supports_random_fully {
		rules = append(
			rules,
			runtables.TablesRule{
				Table:  "nat",
				Action: "-A",
				Chain:  "HEADCNI-POSTRTG",
				Rulespec: []string{
					"-s",
					cluster_cidr,
					"!",
					"-d",
					"224.0.0.0/4",
					"-m",
					"comment",
					"--comment",
					"headcni masq",
					"-j",
					"MASQUERADE",
					"--random-fully",
				},
			},
		)
	} else {
		rules = append(rules, runtables.TablesRule{Table: "nat", Action: "-A", Chain: "HEADCNI-POSTRTG", Rulespec: []string{"-s", cluster_cidr, "!", "-d", "224.0.0.0/4", "-m", "comment", "--comment", "headcni masq", "-j", "MASQUERADE"}})
	}
	// Masquerade anything headed towards headcni from the host
	if supports_random_fully {
		rules = append(
			rules,
			runtables.TablesRule{
				Table:  "nat",
				Action: "-A",
				Chain:  "HEADCNI-POSTRTG",
				Rulespec: []string{
					"!",
					"-s",
					cluster_cidr,
					"-d",
					cluster_cidr,
					"-m",
					"comment",
					"--comment",
					"headcni masq",
					"-j",
					"MASQUERADE",
					"--random-fully",
				},
			},
		)
	} else {
		rules = append(rules, runtables.TablesRule{Table: "nat", Action: "-A", Chain: "HEADCNI-POSTRTG", Rulespec: []string{"!", "-s", cluster_cidr, "-d", cluster_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "MASQUERADE"}})
	}
	return rules
}

func (iptm *IPTablesManager) masqIP6Rules(ccidr ip.IP6Net, lease *lease.Lease) []runtables.TablesRule {
	cluster_cidr := ccidr.String()
	pod_cidr := lease.IPv6Subnet.String()
	ipt, err := iptables.NewWithProtocol(iptables.ProtocolIPv6)
	supports_random_fully := false
	if err == nil {
		supports_random_fully = ipt.HasRandomFully()
	}
	rules := make([]runtables.TablesRule, 2)

	// This rule ensure that the headcni iptables rules are executed before other rules on the node
	rules[0] = runtables.TablesRule{
		Table:    "nat",
		Action:   "-A",
		Chain:    "POSTROUTING",
		Rulespec: []string{"-m", "comment", "--comment", "headcni masq", "-j", "HEADCNI-POSTRTG"},
	}
	// This rule will not masquerade traffic marked by the kube-proxy to avoid double NAT bug on some kernel version
	rules[1] = runtables.TablesRule{
		Table:    "nat",
		Action:   "-A",
		Chain:    "HEADCNI-POSTRTG",
		Rulespec: []string{"-m", "mark", "--mark", runtables.KubeProxyMark, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
	}

	// This rule makes sure we don't NAT traffic within overlay network (e.g. coming out of docker0), for any of the cluster_cidrs
	rules = append(
		rules,
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"-s", pod_cidr, "-d", cluster_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"-s", cluster_cidr, "-d", pod_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
	)
	// Prevent performing Masquerade on external traffic which arrives from a Node that owns the container/pod IP address
	rules = append(
		rules,
		runtables.TablesRule{
			Table:    "nat",
			Action:   "-A",
			Chain:    "HEADCNI-POSTRTG",
			Rulespec: []string{"!", "-s", cluster_cidr, "-d", pod_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "RETURN"},
		},
	)
	// NAT if it's not multicast traffic
	if supports_random_fully {
		rules = append(
			rules,
			runtables.TablesRule{
				Table:  "nat",
				Action: "-A",
				Chain:  "HEADCNI-POSTRTG",
				Rulespec: []string{
					"-s",
					cluster_cidr,
					"!",
					"-d",
					"ff00::/8",
					"-m",
					"comment",
					"--comment",
					"headcni masq",
					"-j",
					"MASQUERADE",
					"--random-fully",
				},
			},
		)
	} else {
		rules = append(rules, runtables.TablesRule{Table: "nat", Action: "-A", Chain: "HEADCNI-POSTRTG", Rulespec: []string{"-s", cluster_cidr, "!", "-d", "ff00::/8", "-m", "comment", "--comment", "headcni masq", "-j", "MASQUERADE"}})
	}

	// Masquerade anything headed towards headcni from the host
	if supports_random_fully {
		rules = append(
			rules,
			runtables.TablesRule{
				Table:  "nat",
				Action: "-A",
				Chain:  "HEADCNI-POSTRTG",
				Rulespec: []string{
					"!",
					"-s",
					cluster_cidr,
					"-d",
					cluster_cidr,
					"-m",
					"comment",
					"--comment",
					"headcni masq",
					"-j",
					"MASQUERADE",
					"--random-fully",
				},
			},
		)
	} else {
		rules = append(rules, runtables.TablesRule{Table: "nat", Action: "-A", Chain: "HEADCNI-POSTRTG", Rulespec: []string{"!", "-s", cluster_cidr, "-d", cluster_cidr, "-m", "comment", "--comment", "headcni masq", "-j", "MASQUERADE"}})
	}

	return rules
}

func (iptm *IPTablesManager) SetupAndEnsureForwardRules(ctx context.Context, headcniIPv4Network ip.IP4Net, headcniIPv6Network ip.IP6Net, resyncPeriod int) {
	if !headcniIPv4Network.Empty() {
		logging.Infof("Changing default FORWARD chain policy to ACCEPT")
		iptm.CreateIP4Chain("filter", "HEADCNI-FWD")
		go iptm.setupAndEnsureIP4Tables(ctx, iptm.forwardRules(headcniIPv4Network.String()), resyncPeriod)
	}
	if !headcniIPv6Network.Empty() {
		logging.Infof("IPv6: Changing default FORWARD chain policy to ACCEPT")
		iptm.CreateIP6Chain("filter", "HEADCNI-FWD")
		go iptm.setupAndEnsureIP6Tables(ctx, iptm.forwardRules(headcniIPv6Network.String()), resyncPeriod)
	}
}

func (iptm *IPTablesManager) forwardRules(headcniNetwork string) []runtables.TablesRule {
	return []runtables.TablesRule{
		// This rule ensure that the headcni iptables rules are executed before other rules on the node
		{Table: "filter", Action: "-A", Chain: "FORWARD", Rulespec: []string{"-m", "comment", "--comment", "headcni forward", "-j", "HEADCNI-FWD"}},
		// These rules allow traffic to be forwarded if it is to or from the headcni network range.
		{
			Table:    "filter",
			Action:   "-A",
			Chain:    "HEADCNI-FWD",
			Rulespec: []string{"-s", headcniNetwork, "-m", "comment", "--comment", "headcni forward", "-j", "ACCEPT"},
		},
		{
			Table:    "filter",
			Action:   "-A",
			Chain:    "HEADCNI-FWD",
			Rulespec: []string{"-d", headcniNetwork, "-m", "comment", "--comment", "headcni forward", "-j", "ACCEPT"},
		},
	}
}

func (iptm *IPTablesManager) CreateIP4Chain(table, chain string) {
	ipt, err := iptables.New()
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IPTables. iptables binary was not found: %v", err)
		return
	}
	err = ipt.ClearChain(table, chain)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IPTables. Error on creating the chain: %v", err)
		return
	}
}

func (iptm *IPTablesManager) CreateIP6Chain(table, chain string) {
	ipt, err := iptables.NewWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IP6Tables. iptables binary was not found: %v", err)
		return
	}
	err = ipt.ClearChain(table, chain)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IP6Tables. Error on creating the chain: %v", err)
		return
	}
}

func TablesRulesExist(ipt IPTables, rules []runtables.TablesRule) (bool, error) {
	for _, rule := range rules {
		if rule.Chain == "HEADCNI-FWD" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-FWD" {
			chainExist, err := ipt.ChainExists(rule.Table, "HEADCNI-FWD")
			if err != nil {
				return false, fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExist {
				return false, nil
			}
		} else if rule.Chain == "HEADCNI-POSTRTG" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-POSTRTG" {
			chainExist, err := ipt.ChainExists(rule.Table, "HEADCNI-POSTRTG")
			if err != nil {
				return false, fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExist {
				return false, nil
			}
		}
		exists, err := ipt.Exists(rule.Table, rule.Chain, rule.Rulespec...)
		if err != nil {
			// this shouldn't ever happen
			return false, fmt.Errorf("failed to check rule existence: %v", err)
		}
		if !exists {
			return false, nil
		}
	}

	return true, nil
}

// ipTablesCleanAndBuild create from a list of iptables rules a transaction (as string) for iptables-restore for ordering the rules that effectively running
func ipTablesCleanAndBuild(ipt IPTables, rules []runtables.TablesRule) (IPTablesRestoreRules, error) {
	tablesRules := IPTablesRestoreRules{}

	// Build append and delete rules
	for _, rule := range rules {
		if rule.Chain == "HEADCNI-FWD" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-FWD" {
			chainExist, err := ipt.ChainExists(rule.Table, "HEADCNI-FWD")
			if err != nil {
				return nil, fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExist {
				err = ipt.ClearChain(rule.Table, "HEADCNI-FWD")
				if err != nil {
					return nil, fmt.Errorf("failed to create rule chain: %v", err)
				}
			}
		} else if rule.Chain == "HEADCNI-POSTRTG" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-POSTRTG" {
			chainExist, err := ipt.ChainExists(rule.Table, "HEADCNI-POSTRTG")
			if err != nil {
				return nil, fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExist {
				err = ipt.ClearChain(rule.Table, "HEADCNI-POSTRTG")
				if err != nil {
					return nil, fmt.Errorf("failed to create rule chain: %v", err)
				}
			}
		}
		exists, err := ipt.Exists(rule.Table, rule.Chain, rule.Rulespec...)
		if err != nil {
			// this shouldn't ever happen
			return nil, fmt.Errorf("failed to check rule existence: %v", err)
		}
		if exists {
			if _, ok := tablesRules[rule.Table]; !ok {
				tablesRules[rule.Table] = []IPTablesRestoreRuleSpec{}
			}
			// if the rule exists it's safer to delete it and then create them
			tablesRules[rule.Table] = append(tablesRules[rule.Table], append(IPTablesRestoreRuleSpec{"-D", rule.Chain}, rule.Rulespec...))
		}
		// with iptables-restore we can ensure that all rules created are in good order and have no external rule between them
		tablesRules[rule.Table] = append(tablesRules[rule.Table], append(IPTablesRestoreRuleSpec{rule.Action, rule.Chain}, rule.Rulespec...))
	}

	return tablesRules, nil
}

// ipTablesBootstrap init iptables rules using iptables-restore (with some cleaning if some rules already exists)
func ipTablesBootstrap(ipt IPTables, iptRestore IPTablesRestore, rules []runtables.TablesRule) error {
	tablesRules, err := ipTablesCleanAndBuild(ipt, rules)
	if err != nil {
		// if we can't find iptables or if we can check existing rules, give up and return
		return fmt.Errorf("failed to setup iptables-restore payload: %v", err)
	}

	logging.V(6).Infof("trying to run iptables-restore < %+v", tablesRules)

	err = iptRestore.ApplyWithoutFlush(tablesRules)
	if err != nil {
		return fmt.Errorf("failed to apply partial iptables-restore %v", err)
	}

	logging.Infof("bootstrap done")

	return nil
}

func (iptm *IPTablesManager) setupAndEnsureIP4Tables(ctx context.Context, rules []runtables.TablesRule, resyncPeriod int) {
	ipt, err := iptables.New()
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IPTables. iptables binary was not found: %v", err)
		return
	}
	iptRestore, err := NewIPTablesRestoreWithProtocol(iptables.ProtocolIPv4)
	if err != nil {
		// if we can't find iptables-restore, give up and return
		logging.Errorf("Failed to setup IPTables. iptables-restore binary was not found: %v", err)
		return
	}

	err = ipTablesBootstrap(ipt, iptRestore, rules)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to bootstrap IPTables: %v", err)
	}

	iptm.ipv4Rules = append(iptm.ipv4Rules, rules...)
	for {
		select {
		case <-ctx.Done():
			//clean-up is setup in Init
			return
		case <-time.After(time.Duration(resyncPeriod) * time.Second):
			// Ensure that all the iptables rules exist every 5 seconds
			if err := ensureIPTables(ipt, iptRestore, rules); err != nil {
				logging.Errorf("Failed to ensure iptables rules: %v", err)
			}
		}

	}
}

func (iptm *IPTablesManager) setupAndEnsureIP6Tables(ctx context.Context, rules []runtables.TablesRule, resyncPeriod int) {
	ipt, err := iptables.NewWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IP6Tables. iptables binary was not found: %v", err)
		return
	}
	iptRestore, err := NewIPTablesRestoreWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables-restore, give up and return
		logging.Errorf("Failed to setup iptables-restore: %v", err)
		return
	}

	err = ipTablesBootstrap(ipt, iptRestore, rules)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to bootstrap IPTables: %v", err)
	}
	iptm.ipv6Rules = append(iptm.ipv6Rules, rules...)

	for {
		select {
		case <-ctx.Done():
			//clean-up is setup in Init
			return
		case <-time.After(time.Duration(resyncPeriod) * time.Second):
			// Ensure that all the iptables rules exist every 5 seconds
			if err := ensureIPTables(ipt, iptRestore, rules); err != nil {
				logging.Errorf("Failed to ensure iptables rules: %v", err)
			}
		}
	}
}

// deleteIP4Tables delete specified iptables rules
func (iptm *IPTablesManager) deleteIP4Tables(rules []runtables.TablesRule) error {
	ipt, err := iptables.New()
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IPTables. iptables binary was not found: %v", err)
		return err
	}
	iptRestore, err := NewIPTablesRestoreWithProtocol(iptables.ProtocolIPv4)
	if err != nil {
		// if we can't find iptables-restore, give up and return
		logging.Errorf("Failed to setup iptables-restore: %v", err)
		return err
	}
	err = teardownIPTables(ipt, iptRestore, rules)
	if err != nil {
		logging.Errorf("Failed to teardown iptables: %v", err)
		return err
	}
	return nil
}

// deleteIP6Tables delete specified iptables rules
func (iptm *IPTablesManager) deleteIP6Tables(rules []runtables.TablesRule) error {
	ipt, err := iptables.NewWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables, give up and return
		logging.Errorf("Failed to setup IP6Tables. iptables binary was not found: %v", err)
		return err
	}

	iptRestore, err := NewIPTablesRestoreWithProtocol(iptables.ProtocolIPv6)
	if err != nil {
		// if we can't find iptables-restore, give up and return
		logging.Errorf("Failed to setup iptables-restore: %v", err)
		return err
	}
	err = teardownIPTables(ipt, iptRestore, rules)
	if err != nil {
		logging.Errorf("Failed to teardown iptables: %v", err)
		return err
	}
	return nil
}

func ensureIPTables(ipt IPTables, iptRestore IPTablesRestore, rules []runtables.TablesRule) error {
	exists, err := TablesRulesExist(ipt, rules)
	if err != nil {
		return fmt.Errorf("error checking rule existence: %v", err)
	}
	if exists {
		// if all the rules already exist, no need to do anything
		return nil
	}
	// Otherwise, teardown all the rules and set them up again
	// We do this because the order of the rules is important
	logging.Info("Some iptables rules are missing; deleting and recreating rules")
	err = ipTablesBootstrap(ipt, iptRestore, rules)
	if err != nil {
		// if we can't find iptables, give up and return
		return fmt.Errorf("error setting up rules: %v", err)
	}
	return nil
}

func teardownIPTables(ipt IPTables, iptr IPTablesRestore, rules []runtables.TablesRule) error {
	tablesRules := IPTablesRestoreRules{}

	// Build delete rules to a transaction for iptables restore
	for _, rule := range rules {
		if rule.Chain == "HEADCNI-FWD" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-FWD" {
			chainExists, err := ipt.ChainExists(rule.Table, "HEADCNI-FWD")
			if err != nil {
				// this shouldn't ever happen
				return fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExists {
				continue
			}
		} else if rule.Chain == "HEADCNI-POSTRTG" || rule.Rulespec[len(rule.Rulespec)-1] == "HEADCNI-POSTRTG" {
			chainExists, err := ipt.ChainExists(rule.Table, "HEADCNI-POSTRTG")
			if err != nil {
				// this shouldn't ever happen
				return fmt.Errorf("failed to check rule existence: %v", err)
			}
			if !chainExists {
				continue
			}
		}
		exists, err := ipt.Exists(rule.Table, rule.Chain, rule.Rulespec...)
		if err != nil {
			// this shouldn't ever happen
			return fmt.Errorf("failed to check rule existence: %v", err)
		}

		if exists {
			if _, ok := tablesRules[rule.Table]; !ok {
				tablesRules[rule.Table] = []IPTablesRestoreRuleSpec{}
			}
			tablesRules[rule.Table] = append(tablesRules[rule.Table], append(IPTablesRestoreRuleSpec{"-D", rule.Chain}, rule.Rulespec...))
		}
	}
	err := iptr.ApplyWithoutFlush(tablesRules) // ApplyWithoutFlush make a diff, Apply make a replace (desired state)
	if err != nil {
		return fmt.Errorf("unable to teardown iptables: %v", err)
	}

	return nil
}
