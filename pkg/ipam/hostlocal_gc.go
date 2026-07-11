// Copyright 2026 binrc Team
// Host-local IPAM garbage collector - cleans leaked IP allocation files

package ipam

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"binrc.com/headcni/pkg/logging"
)

const (
	// Host-local IPAM default data directory (via /proc/1/root from hostPID)
	hostRootPrefix        = "/proc/1/root"
	hostLocalDataDir      = "/var/lib/cni/networks"
	containerdRuntimePath = "/run/k3s/containerd/io.containerd.runtime.v2.task/k8s.io"
	// Fallback for non-k3s environments
	containerdRuntimePathStandard = "/run/containerd/io.containerd.runtime.v2.task/k8s.io"
)

// HostLocalGC cleans up leaked IP allocation files from host-local IPAM
type HostLocalGC struct {
	networkNames      []string      // CNI network names to scan (e.g., ["cbr0", "kilo"])
	maxAge            time.Duration // Only clean records older than this
	interval          time.Duration
	containerdRuntime string // Detected containerd runtime path
}

// NewHostLocalGC creates a new host-local IPAM garbage collector
func NewHostLocalGC(networkNames []string, interval, maxAge time.Duration) (*HostLocalGC, error) {
	if len(networkNames) == 0 {
		return nil, fmt.Errorf("at least one network name is required")
	}

	// Detect containerd runtime path
	runtimePath := ""
	k3sPath := hostRootPrefix + containerdRuntimePath
	standardPath := hostRootPrefix + containerdRuntimePathStandard

	if _, err := os.Stat(k3sPath); err == nil {
		runtimePath = k3sPath
		logging.Infof("Detected k3s containerd runtime at %s", runtimePath)
	} else if _, err := os.Stat(standardPath); err == nil {
		runtimePath = standardPath
		logging.Infof("Detected standard containerd runtime at %s", runtimePath)
	} else {
		return nil, fmt.Errorf("containerd runtime directory not found (tried %s and %s)", k3sPath, standardPath)
	}

	return &HostLocalGC{
		networkNames:      networkNames,
		maxAge:            maxAge,
		interval:          interval,
		containerdRuntime: runtimePath,
	}, nil
}

// Start runs the GC loop
func (gc *HostLocalGC) Start(ctx context.Context) error {
	logging.Infof("Host-local IPAM GC starting (networks=%v, interval=%v, maxAge=%v)",
		gc.networkNames, gc.interval, gc.maxAge)

	ticker := time.NewTicker(gc.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			logging.Infof("Host-local IPAM GC stopped")
			return ctx.Err()
		case <-ticker.C:
			if err := gc.runOnce(ctx); err != nil {
				logging.Errorf("Host-local IPAM GC run failed: %v", err)
			}
		}
	}
}

// runOnce performs a single GC cycle across all networks
func (gc *HostLocalGC) runOnce(ctx context.Context) error {
	startTime := time.Now()
	totalScanned := 0
	totalCleaned := 0
	totalErrors := 0

	logging.Infof("Host-local IPAM GC starting scan")

	for _, network := range gc.networkNames {
		scanned, cleaned, err := gc.cleanNetwork(ctx, network)
		totalScanned += scanned
		totalCleaned += cleaned
		if err != nil {
			logging.Errorf("Failed to clean network %s: %v", network, err)
			totalErrors++
		}
	}

	duration := time.Since(startTime)
	logging.Infof("Host-local IPAM GC completed: scanned=%d, cleaned=%d, errors=%d, duration=%v",
		totalScanned, totalCleaned, totalErrors, duration)

	return nil
}

// cleanNetwork cleans leaked IPs in a single network
func (gc *HostLocalGC) cleanNetwork(ctx context.Context, networkName string) (scanned, cleaned int, err error) {
	networkDir := filepath.Join(hostRootPrefix, hostLocalDataDir, networkName)

	// Check if network directory exists
	if _, statErr := os.Stat(networkDir); os.IsNotExist(statErr) {
		logging.V(4).Infof("Network directory not found, skipping: network=%s path=%s", networkName, networkDir)
		return 0, 0, nil
	}

	entries, err := os.ReadDir(networkDir)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read network directory %s: %w", networkDir, err)
	}

	for _, entry := range entries {
		if ctx.Err() != nil {
			return scanned, cleaned, ctx.Err()
		}

		// Skip special files (lock, last_reserved_ip.*)
		name := entry.Name()
		if name == "lock" || strings.HasPrefix(name, "last_reserved_ip") {
			continue
		}

		// Only process regular files (IP allocation records)
		if !entry.Type().IsRegular() {
			continue
		}

		scanned++
		filePath := filepath.Join(networkDir, name)

		// Check file age - safety protection
		info, err := entry.Info()
		if err != nil {
			logging.Warnf("Failed to get file info for %s: %v", filePath, err)
			continue
		}

		age := time.Since(info.ModTime())
		if age < gc.maxAge {
			continue // Too young, not safe to clean
		}

		// Read container ID from file
		containerID, err := gc.readContainerID(filePath)
		if err != nil {
			logging.Warnf("Failed to read container ID from %s: %v", filePath, err)
			continue
		}

		// Check if container is still alive
		if gc.isContainerAlive(containerID) {
			continue // Container is alive, don't touch
		}

		// Safe to clean: old file + dead container
		if err := os.Remove(filePath); err != nil {
			logging.Errorf("Failed to remove leaked IP file %s (ip=%s containerID=%s): %v",
				filePath, name, containerID, err)
			continue
		}

		cleaned++
		logging.Infof("Cleaned leaked IP allocation: network=%s ip=%s containerID=%s age=%v",
			networkName, name, containerID, age)
	}

	return scanned, cleaned, nil
}

// readContainerID reads the container ID from a host-local IP allocation file
// Format: <container-id>\r\n<interface-name> or just <container-id>
func (gc *HostLocalGC) readContainerID(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	if !scanner.Scan() {
		return "", fmt.Errorf("empty file")
	}

	// First line is container ID
	containerID := strings.TrimSpace(scanner.Text())
	if containerID == "" {
		return "", fmt.Errorf("empty container ID")
	}

	return containerID, nil
}

// isContainerAlive checks if a container is still running by checking containerd runtime directory
// Uses containerd runtime v2 task directory as the source of truth
func (gc *HostLocalGC) isContainerAlive(containerID string) bool {
	taskDir := filepath.Join(gc.containerdRuntime, containerID)
	_, err := os.Stat(taskDir)
	return err == nil
}
