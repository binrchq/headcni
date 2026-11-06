package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"binrc.com/headcni/pkg/logging"
)

// Service 定义了可管理服务的接口
type Service interface {
	Name() string
	Start(ctx context.Context) error
	Reload(ctx context.Context) error
	Stop(ctx context.Context) error
	IsRunning() bool
}

// BackgroundWaiter 可选接口：服务若持有后台协程，可实现该接口以便停机时等待其退出
// （防止 Stop() 仅置标志位、进程却因协程常驻而无法退出）
type BackgroundWaiter interface {
	WaitBackground(timeout time.Duration)
}

// ServiceManager 管理多个服务
type ServiceManager struct {
	services map[string]Service
	mu       sync.RWMutex
}

// NewServiceManager 创建新的 ServiceManager 实例
func NewServiceManager() *ServiceManager {
	return &ServiceManager{
		services: make(map[string]Service),
	}
}

// RegisterService 注册一个服务6
func (sm *ServiceManager) RegisterService(svc Service) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.services[svc.Name()] = svc
}

// StartAll 启动所有注册的服务
func (sm *ServiceManager) StartAll(ctx context.Context) error {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	for name, svc := range sm.services {
		if !svc.IsRunning() {
			logging.Infof("Starting service: %s", name)
			if err := svc.Start(ctx); err != nil {
				return fmt.Errorf("failed to start service %s: %v", name, err)
			}
		}
	}
	return nil
}

// ReloadAll 重载所有注册的服务
func (sm *ServiceManager) ReloadAll(ctx context.Context) error {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	var errs []error
	for name, svc := range sm.services {
		if svc.IsRunning() {
			logging.Infof("Reloading service: %s", name)
			if err := svc.Reload(ctx); err != nil {
				errs = append(errs, fmt.Errorf("failed to reload service %s: %v", name, err))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors reloading services: %v", errs)
	}
	return nil
}

// StopAll 停止所有注册的服务
func (sm *ServiceManager) StopAll() error {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	var errs []error
	for name, svc := range sm.services {
		if svc.IsRunning() {
			logging.Infof("Stopping service: %s", name)
			if err := svc.Stop(context.Background()); err != nil {
				errs = append(errs, fmt.Errorf("failed to stop service %s: %v", name, err))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("errors stopping services: %v", errs)
	}
	return nil
}

// WaitAll 等待所有实现了 BackgroundWaiter 的服务退出其后台协程，总时长不超过 timeout。
func (sm *ServiceManager) WaitAll(timeout time.Duration) {
	sm.mu.RLock()
	svcs := make([]Service, 0, len(sm.services))
	for _, svc := range sm.services {
		svcs = append(svcs, svc)
	}
	sm.mu.RUnlock()

	deadline := time.Now().Add(timeout)
	for _, svc := range svcs {
		w, ok := svc.(BackgroundWaiter)
		if !ok {
			continue
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			logging.Warnf("Timed out waiting for service %s background goroutines", svc.Name())
			return
		}
		w.WaitBackground(remaining)
	}
}
