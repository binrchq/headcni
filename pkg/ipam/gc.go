package ipam

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"k8s.io/klog/v2"
)

// PodValidator 接口用于验证 Pod 是否仍然存在
type PodValidator interface {
	PodExists(namespace, name string) (bool, error)
}

// GarbageCollector IPAM 垃圾回收器
type GarbageCollector struct {
	manager      *IPAMManager
	podValidator PodValidator
	gcInterval   time.Duration
	maxAge       time.Duration // 最大允许的"孤儿"记录年龄
}

// NewGarbageCollector 创建垃圾回收器
func NewGarbageCollector(manager *IPAMManager, validator PodValidator) *GarbageCollector {
	return &GarbageCollector{
		manager:      manager,
		podValidator: validator,
		gcInterval:   10 * time.Minute, // 每10分钟运行一次（更保守）
		maxAge:       15 * time.Minute, // 15分钟前创建的记录如果Pod不存在就清理（更安全）
	}
}

// SetGCInterval 设置GC间隔
func (gc *GarbageCollector) SetGCInterval(interval time.Duration) {
	gc.gcInterval = interval
}

// SetMaxAge 设置最大年龄
func (gc *GarbageCollector) SetMaxAge(age time.Duration) {
	gc.maxAge = age
}

// Start 启动垃圾回收器
func (gc *GarbageCollector) Start(ctx context.Context) {
	klog.Infof("Starting IPAM garbage collector (interval: %v, maxAge: %v)", gc.gcInterval, gc.maxAge)

	ticker := time.NewTicker(gc.gcInterval)
	defer ticker.Stop()

	// 启动时延迟一段时间再运行第一次 GC
	// 给 daemon 足够时间恢复状态，避免误删
	initialDelay := 2 * time.Minute
	klog.Infof("IPAM GC will start first run after %v", initialDelay)

	select {
	case <-time.After(initialDelay):
		gc.runGC(ctx)
	case <-ctx.Done():
		klog.Infof("IPAM garbage collector stopped before first run")
		return
	}

	for {
		select {
		case <-ctx.Done():
			klog.Infof("IPAM garbage collector stopped")
			return
		case <-ticker.C:
			gc.runGC(ctx)
		}
	}
}

// runGC 执行垃圾回收
func (gc *GarbageCollector) runGC(ctx context.Context) {
	klog.V(2).Infof("Running IPAM garbage collection...")

	gc.manager.mutex.Lock()
	defer gc.manager.mutex.Unlock()

	released := 0
	errors := 0
	checked := 0

	// 遍历所有已分配的 IP
	for key, allocation := range gc.manager.allocatedIPs {
		checked++

		// 检查分配记录的年龄
		age := time.Since(allocation.AllocatedAt)
		if age < gc.maxAge {
			// 太新的记录不检查，避免误删刚创建的 Pod
			klog.V(4).Infof("Skipping recent allocation %s (age: %v)", key, age)
			continue
		}

		// 验证 Pod 是否仍然存在
		exists, err := gc.podValidator.PodExists(allocation.PodNamespace, allocation.PodName)
		if err != nil {
			klog.Warningf("Failed to check if pod %s/%s exists: %v",
				allocation.PodNamespace, allocation.PodName, err)
			errors++
			continue
		}

		if !exists {
			// Pod 不存在，释放 IP
			klog.Infof("GC: Releasing orphaned IP %s for non-existent pod %s/%s (age: %v)",
				allocation.IP.String(), allocation.PodNamespace, allocation.PodName, age)

			// 从本地池释放
			gc.manager.localPool.Release(allocation.IP)

			// 从缓存删除
			delete(gc.manager.allocatedIPs, key)

			// 从本地存储删除
			if err := gc.deleteAllocationFile(key); err != nil {
				klog.Errorf("Failed to delete allocation file for %s: %v", key, err)
				errors++
			} else {
				released++
			}
		}
	}

	klog.Infof("IPAM GC completed: checked=%d, released=%d, errors=%d", checked, released, errors)
}

// deleteAllocationFile 删除分配记录文件
func (gc *GarbageCollector) deleteAllocationFile(podKey string) error {
	filePath := filepath.Join(gc.manager.storagePath,
		fmt.Sprintf("%s_%s.json", gc.manager.nodeName, podKey))

	err := os.Remove(filePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// RunOnce 手动触发一次垃圾回收（用于测试或手动清理）
func (gc *GarbageCollector) RunOnce(ctx context.Context) (int, error) {
	klog.Infof("Manually triggering IPAM garbage collection...")

	gc.manager.mutex.Lock()
	defer gc.manager.mutex.Unlock()

	released := 0

	for key, allocation := range gc.manager.allocatedIPs {
		exists, err := gc.podValidator.PodExists(allocation.PodNamespace, allocation.PodName)
		if err != nil {
			return released, fmt.Errorf("failed to check pod %s/%s: %v",
				allocation.PodNamespace, allocation.PodName, err)
		}

		if !exists {
			klog.Infof("Manual GC: Releasing IP %s for non-existent pod %s/%s",
				allocation.IP.String(), allocation.PodNamespace, allocation.PodName)

			gc.manager.localPool.Release(allocation.IP)
			delete(gc.manager.allocatedIPs, key)

			if err := gc.deleteAllocationFile(key); err != nil {
				klog.Errorf("Failed to delete allocation file: %v", err)
			} else {
				released++
			}
		}
	}

	klog.Infof("Manual GC completed: released %d IPs", released)
	return released, nil
}
