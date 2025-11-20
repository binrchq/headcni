package runtables

import (
	"context"
	"errors"

	"binrc.com/headcni/pkg/ip"
	"binrc.com/headcni/pkg/lease"
)

type TablesRule struct {
	Table    string
	Action   string
	Chain    string
	Rulespec []string
}

var (
	ErrUnimplemented = errors.New("unimplemented")
)

const KubeProxyMark string = "0x4000/0x4000"

type Runtables interface {
	// Initialize the TrafficManager
	Init(ctx context.Context) error
	// Clean-up existing tables and rules
	CleanUp(ctx context.Context) error
	// Install kernel rules to forward the traffic to and from the headcni network range.
	// This is done for IPv4 and/or IPv6 based on whether headcniIPv4Network and headcniIPv6Network are set.
	// SetupAndEnsureForwardRules starts a go routine that
	// rewrites these rules every resyncPeriod seconds if needed
	SetupAndEnsureForwardRules(ctx context.Context, headcniIPv4Network ip.IP4Net, headcniIPv6Network ip.IP6Net, resyncPeriod int)
	// Install kernel rules to setup NATing of packets sent to the headcni interface
	// This is done for IPv4 and/or IPv6 based on whether headcniIPv4Network and headcniIPv6Network are set.
	// prevSubnet,prevNetworks, prevIPv6Subnet, prevIPv6Networks are used
	// to determine whether the existing rules need to be replaced.
	// SetupAndEnsureMasqRules starts a go routine that
	// rewrites these rules every resyncPeriod seconds if needed
	SetupAndEnsureMasqRules(ctx context.Context,
		headcniIPv4Net, prevSubnet, prevNetwork ip.IP4Net,
		headcniIPv6Net, prevIPv6Subnet, prevIPv6Network ip.IP6Net,
		currentlease *lease.Lease,
		resyncPeriod int) error
}
