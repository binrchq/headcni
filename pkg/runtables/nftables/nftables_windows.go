//go:build ignore
// +build ignore

package nftables

import (
	"context"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
	"binrc.com/headcni/pkg/logging"
)

type NFTablesManager struct{}

func (nftm *NFTablesManager) Init(ctx context.Context) error {
	logging.Info("Starting headcni in nftables mode... (Windows - not supported)")
	return nil
}

func (nftm *NFTablesManager) CleanUp(ctx context.Context) error {
	logging.Info("Cleaning-up nftables rules... (Windows - not supported)")
	return nil
}

func (nftm *NFTablesManager) SetupAndEnsureForwardRules(ctx context.Context, headcniIPv4Network ip.IP4Net, headcniIPv6Network ip.IP6Net, resyncPeriod int) {
	logging.Info("Setting up forward rules... (Windows - not supported)")
}

func (nftm *NFTablesManager) SetupAndEnsureMasqRules(ctx context.Context, headcniIPv4Net, prevSubnet, prevNetwork ip.IP4Net,
	headcniIPv6Net, prevIPv6Subnet, prevIPv6Network ip.IP6Net,
	currentlease *lease.Lease,
	resyncPeriod int) error {
	logging.Info("Setting up masking rules... (Windows - not supported)")
	return nil
}
