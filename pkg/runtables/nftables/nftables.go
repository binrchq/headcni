//go:build !windows
// +build !windows

package nftables

import (
	"context"
	"fmt"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
	"binrc.com/headcni/pkg/logging"
	"sigs.k8s.io/knftables"
)

const (
	ipv4Table    = "headcni-ipv4"
	ipv6Table    = "headcni-ipv6"
	forwardChain = "forward"
	postrtgChain = "postrtg"
)

type NFTablesManager struct {
	nftv4 knftables.Interface
	nftv6 knftables.Interface
}

func (nftm *NFTablesManager) Init(ctx context.Context) error {
	logging.Info("Starting headcni in nftables mode...")
	var err error
	nftm.nftv4, err = initTable(ctx, knftables.IPv4Family, ipv4Table)
	if err != nil {
		return err
	}
	nftm.nftv6, err = initTable(ctx, knftables.IPv6Family, ipv6Table)
	if err != nil {
		return err
	}

	return nil
}

// create a new table and returns the interface to interact with it
func initTable(ctx context.Context, ipFamily knftables.Family, name string) (knftables.Interface, error) {
	nft, err := knftables.New(ipFamily, name)
	if err != nil {
		return nil, fmt.Errorf("no nftables support: %v", err)
	}
	tx := nft.NewTransaction()

	tx.Add(&knftables.Table{
		Comment: knftables.PtrTo("rules for " + name),
	})
	err = nft.Run(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("nftables: couldn't initialise table %s: %v", name, err)
	}
	return nft, nil
}

// It is needed when using nftables? accept seems to be the default
// warning: never add a default 'drop' policy on the forwardChain as it breaks connectivity to the node
func (nftm *NFTablesManager) SetupAndEnsureForwardRules(ctx context.Context,
	headcniIPv4Network ip.IP4Net, headcniIPv6Network ip.IP6Net, resyncPeriod int) {
	if !headcniIPv4Network.Empty() {
		logging.Infof("Changing default FORWARD chain policy to ACCEPT")
		tx := nftm.nftv4.NewTransaction()

		tx.Add(&knftables.Chain{
			Name:     forwardChain,
			Comment:  knftables.PtrTo("chain to accept headcni traffic"),
			Type:     knftables.PtrTo(knftables.FilterType),
			Hook:     knftables.PtrTo(knftables.ForwardHook),
			Priority: knftables.PtrTo(knftables.FilterPriority),
		})
		tx.Flush(&knftables.Chain{
			Name: forwardChain,
		})

		tx.Add(&knftables.Rule{
			Chain: forwardChain,
			Rule: knftables.Concat(
				"ip saddr", headcniIPv4Network.String(),
				"accept",
			),
		})
		tx.Add(&knftables.Rule{
			Chain: forwardChain,
			Rule: knftables.Concat(
				"ip daddr", headcniIPv4Network.String(),
				"accept",
			),
		})
		err := nftm.nftv4.Run(ctx, tx)
		if err != nil {
			logging.Errorf("nftables: couldn't setup forward rules: %v", err)
		}
	}
	if !headcniIPv6Network.Empty() {
		logging.Infof("Changing default FORWARD chain policy to ACCEPT (ipv6)")
		tx := nftm.nftv6.NewTransaction()

		tx.Add(&knftables.Chain{
			Name:     forwardChain,
			Comment:  knftables.PtrTo("chain to accept headcni traffic"),
			Type:     knftables.PtrTo(knftables.FilterType),
			Hook:     knftables.PtrTo(knftables.ForwardHook),
			Priority: knftables.PtrTo(knftables.FilterPriority),
		})
		tx.Flush(&knftables.Chain{
			Name: forwardChain,
		})

		tx.Add(&knftables.Rule{
			Chain: forwardChain,
			Rule: knftables.Concat(
				"ip6 saddr", headcniIPv6Network.String(),
				"accept",
			),
		})
		tx.Add(&knftables.Rule{
			Chain: forwardChain,
			Rule: knftables.Concat(
				"ip6 daddr", headcniIPv6Network.String(),
				"accept",
			),
		})
		err := nftm.nftv6.Run(ctx, tx)
		if err != nil {
			logging.Errorf("nftables: couldn't setup forward rules (ipv6): %v", err)
		}
	}
}

func (nftm *NFTablesManager) SetupAndEnsureMasqRules(ctx context.Context, headcniIPv4Net, prevSubnet, prevNetwork ip.IP4Net,
	headcniIPv6Net, prevIPv6Subnet, prevIPv6Network ip.IP6Net,
	currentlease *lease.Lease,
	resyncPeriod int) error {
	if !headcniIPv4Net.Empty() {
		logging.Infof("nftables: setting up masking rules (ipv4)")
		tx := nftm.nftv4.NewTransaction()

		tx.Add(&knftables.Chain{
			Name:     postrtgChain,
			Comment:  knftables.PtrTo("chain to manage traffic masquerading by headcni"),
			Type:     knftables.PtrTo(knftables.NATType),
			Hook:     knftables.PtrTo(knftables.PostroutingHook),
			Priority: knftables.PtrTo(knftables.SNATPriority),
		})
		// make sure that the chain is empty before adding our rules
		// => no need for the check and recycle part of iptables.go
		tx.Flush(&knftables.Chain{
			Name: postrtgChain,
		})
		err := nftm.addMasqRules(ctx, tx, headcniIPv4Net.String(), currentlease.Subnet.String(), knftables.IPv4Family)
		if err != nil {
			return fmt.Errorf("nftables: couldn't setup masq rules: %v", err)
		}
		err = nftm.nftv4.Run(ctx, tx)
		if err != nil {
			return fmt.Errorf("nftables: couldn't setup masq rules: %v", err)
		}
	}
	if !headcniIPv6Net.Empty() {
		logging.Infof("nftables: setting up masking rules (ipv6)")
		tx := nftm.nftv6.NewTransaction()

		tx.Add(&knftables.Chain{
			Name:     postrtgChain,
			Comment:  knftables.PtrTo("chain to manage traffic masquerading by headcni"),
			Type:     knftables.PtrTo(knftables.NATType),
			Hook:     knftables.PtrTo(knftables.PostroutingHook),
			Priority: knftables.PtrTo(knftables.SNATPriority),
		})
		// make sure that the chain is empty before adding our rules
		// => no need for the check and recycle part of iptables.go
		tx.Flush(&knftables.Chain{
			Name: postrtgChain,
		})
		err := nftm.addMasqRules(ctx, tx, headcniIPv6Net.String(), currentlease.IPv6Subnet.String(), knftables.IPv6Family)
		if err != nil {
			return fmt.Errorf("nftables: couldn't setup masq rules: %v", err)
		}
		err = nftm.nftv6.Run(ctx, tx)
		if err != nil {
			return fmt.Errorf("nftables: couldn't setup masq rules: %v", err)
		}
	}
	return nil
}

// add required masking rules to transaction tx
func (nftm *NFTablesManager) addMasqRules(ctx context.Context,
	tx *knftables.Transaction,
	clusterCidr, podCidr string,
	family knftables.Family) error {
	masquerade := "masquerade fully-random"
	if !nftm.checkRandomfully(ctx) {
		masquerade = "masquerade"
	}

	multicastCidr := "224.0.0.0/4"
	if family == knftables.IPv6Family {
		multicastCidr = "ff00::/8"
	}
	// This rule will not masquerade traffic marked
	// by the kube-proxy to avoid double NAT bug on some kernel version
	// 必须用掩码匹配 (mark & 0x4000) == 0x4000，与 iptables 侧的 0x4000/0x4000 语义一致；
	// kube-proxy 的 mark 寄存器可能同时置了其它 bit，精确匹配 "meta mark 0x4000" 会漏判 → 双重 NAT。
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			"meta mark", "and", "0x4000", "==", "0x4000",
			"return",
		),
	})
	// don't NAT traffic within overlay network
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			family, "saddr", podCidr,
			family, "daddr", clusterCidr,
			"return",
		),
	})
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			family, "saddr", clusterCidr,
			family, "daddr", podCidr,
			"return",
		),
	})
	// Prevent performing Masquerade on external traffic which arrives from a Node that owns the container/pod IP address
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			family, "saddr", "!=", podCidr,
			family, "daddr", clusterCidr,
			"return",
		),
	})
	// NAT if it's not multicast traffic
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			family, "saddr", clusterCidr,
			family, "daddr", "!=", multicastCidr,
			masquerade,
		),
	})
	// Masquerade anything headed towards headcni from the host
	tx.Add(&knftables.Rule{
		Chain: postrtgChain,
		Rule: knftables.Concat(
			family, "saddr", "!=", clusterCidr,
			family, "daddr", clusterCidr,
			masquerade,
		),
	})
	return nil
}

// clean-up all nftables states created by headcni by deleting all related tables
func (nftm *NFTablesManager) CleanUp(ctx context.Context) error {
	logging.Info("Cleaning-up nftables rules...")
	nft, err := knftables.New(knftables.IPv4Family, ipv4Table)
	if err == nil {
		tx := nft.NewTransaction()
		tx.Delete(&knftables.Table{})
		err = nft.Run(ctx, tx)
	}
	if err != nil {
		logging.V(2).Infof("nftables: couldn't delete table: %v", err)
	}

	nft, err = knftables.New(knftables.IPv6Family, ipv6Table)
	if err == nil {
		tx := nft.NewTransaction()
		tx.Delete(&knftables.Table{})
		err = nft.Run(ctx, tx)
	}
	if err != nil {
		logging.V(2).Infof("nftables (ipv6): couldn't delete table: %v", err)
	}

	return nil
}
