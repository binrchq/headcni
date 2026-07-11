// Copyright 2026 binrc Team
// Service wrapper for host-local IPAM garbage collector

package daemon

import (
	"context"
	"sync"
	"time"

	"binrc.com/headcni/pkg/constants"
	"binrc.com/headcni/pkg/ipam"
	"binrc.com/headcni/pkg/logging"
)

// HostLocalGCService manages the host-local IPAM garbage collector lifecycle.
// It cleans up leaked IP allocation files under /var/lib/cni/networks/<network>/
// that host-local IPAM leaves behind when a container is removed without a
// clean CNI DEL (e.g. force-killed pods, node reboots, containerd restarts).
type HostLocalGCService struct {
	gc      *ipam.HostLocalGC
	cancel  context.CancelFunc
	running bool
	mu      sync.RWMutex
}

// NewHostLocalGCService creates a new host-local GC service.
// Returns an error if the containerd runtime directory cannot be detected,
// so the caller can decide whether to continue without this service.
func NewHostLocalGCService() (*HostLocalGCService, error) {
	// Default configuration: conservative and safe
	// - Networks: cbr0 (k3s default bridge network name used by headcni)
	// - Interval: 10 minutes (aligned with the daemon-side IPAM GC)
	// - MaxAge: 15 minutes (only clean old leaks, never recent allocations)
	networks := []string{"cbr0"}
	interval := 10 * time.Minute
	maxAge := 15 * time.Minute

	gc, err := ipam.NewHostLocalGC(networks, interval, maxAge)
	if err != nil {
		return nil, err
	}

	logging.Infof("Host-local IPAM GC service created (networks=%v, interval=%v, maxAge=%v)",
		networks, interval, maxAge)

	return &HostLocalGCService{gc: gc}, nil
}

func (s *HostLocalGCService) Name() string { return constants.ServiceNameHostLocalGC }

// Start starts the host-local GC service in the background.
func (s *HostLocalGCService) Start(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.running {
		return nil
	}

	gcCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel

	go func() {
		if err := s.gc.Start(gcCtx); err != nil && err != context.Canceled {
			logging.Errorf("Host-local IPAM GC service exited with error: %v", err)
		}
	}()

	s.running = true
	logging.Infof("Host-local IPAM GC service started successfully")

	healthMgr := GetGlobalHealthManager()
	healthMgr.UpdateServiceStatus(s.Name(), true, nil)

	return nil
}

// Reload is a no-op: the GC has no reloadable configuration today.
func (s *HostLocalGCService) Reload(ctx context.Context) error {
	logging.Infof("Host-local IPAM GC service reload requested (no-op)")
	return nil
}

// Stop stops the host-local GC service.
func (s *HostLocalGCService) Stop(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return nil
	}

	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}

	s.running = false
	logging.Infof("Host-local IPAM GC service stopped")

	healthMgr := GetGlobalHealthManager()
	healthMgr.UpdateServiceStatus(s.Name(), false, nil)

	return nil
}

func (s *HostLocalGCService) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}
