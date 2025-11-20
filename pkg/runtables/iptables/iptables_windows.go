//go:build ignore
// +build ignore

package iptables

import (
	"context"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
	"binrc.com/headcni/pkg/logging"
	"binrc.com/headcni/pkg/runtables"
)

type IPTablesManager struct {
	ipv4Rules []runtables.IPTablesRule
	ipv6Rules []runtables.IPTablesRule
}

func (iptm *IPTablesManager) Init(ctx context.Context) error {
	logging.Infof("Starting headcni in iptables mode... (Windows - not supported)")
	return nil
}

func (iptm *IPTablesManager) CleanUp(ctx context.Context) error {
	logging.Infof("Cleaning-up iptables rules... (Windows - not supported)")
	return nil
}

func (iptm *IPTablesManager) SetupAndEnsureMasqRules(ctx context.Context, flannelIPv4Net, prevSubnet, prevNetwork ip.IP4Net,
	flannelIPv6Net, prevIPv6Subnet, prevIPv6Network ip.IP6Net,
	currentlease *lease.Lease,
	resyncPeriod int) error {
	logging.Infof("Setting up masking rules... (Windows - not supported)")
	return nil
}

func (iptm *IPTablesManager) SetupAndEnsureForwardRules(ctx context.Context, flannelIPv4Network ip.IP4Net, flannelIPv6Network ip.IP6Net, resyncPeriod int) {
	logging.Infof("Setting up forward rules... (Windows - not supported)")
}
