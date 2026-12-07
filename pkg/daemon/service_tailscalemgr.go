package daemon

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"binrc.com/headcni/cmd/daemon/config"
	"binrc.com/headcni/pkg/backend/tailscale"
	"binrc.com/headcni/pkg/constants"
	hnodes "github.com/hibare/headscale-client-go/v1/nodes"
	hpreauth "github.com/hibare/headscale-client-go/v1/preauthkeys"
	husers "github.com/hibare/headscale-client-go/v1/users"
	"binrc.com/headcni/pkg/logging"
	"binrc.com/headcni/pkg/utils"
	"github.com/vishvananda/netlink"
	coreV1 "k8s.io/api/core/v1"
)

// TailscaleServiceState 服务状态（避免与 services.go 中的 ServiceState 冲突）
type TailscaleServiceState string

const (
	TailscaleServiceStateInitializing TailscaleServiceState = "initializing"
	TailscaleServiceStateRunning      TailscaleServiceState = "running"
	TailscaleServiceStateError        TailscaleServiceState = "error"
	TailscaleServiceStateRestarting   TailscaleServiceState = "restarting"
	TailscaleServiceStateStopped      TailscaleServiceState = "stopped"
)

type TailscaleEnv struct {
	isDaemon     bool
	configDir    string
	socketPath   string
	statePath    string
	pidPath      string
	hostNamePath string
	hostName     string
	tailscaleNic string
}

// TailscaleService 管理 Tailscale 服务进程，实现 Service 接口
type TailscaleService struct {
	preparer           *Preparer
	authKey            string
	authKeyExpiredTime time.Time
	hostname           string
	serviceName        string

	// 状态管理
	tailscaleEnv *TailscaleEnv
	state        TailscaleServiceState
	stateMu      sync.RWMutex
	lastError    error
	startTime    time.Time

	// 重试配置
	maxRetries    int
	retryInterval time.Duration
	retryCount    int

	// 健康检查
	healthCheckInterval time.Duration

	// 控制
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	monitorOnce sync.Once  // 保证周期协程只启动一次（setupAndManageRoutes 会被健康检查重试反复调用）
	mu          sync.Mutex // 保护 isRunning
	isRunning   bool
}

// NewTailscaleService 创建新的 Tailscale 服务
func NewTailscaleService(
	preparer *Preparer,
) *TailscaleService {
	ctx, cancel := context.WithCancel(context.Background())
	return &TailscaleService{
		preparer:            preparer,
		serviceName:         constants.DefaultTailscaleServiceName,
		state:               TailscaleServiceStateInitializing,
		maxRetries:          5,
		retryInterval:       30 * time.Second,
		healthCheckInterval: 30 * time.Second,
		ctx:                 ctx,
		cancel:              cancel,
	}
}

// =============================================================================
// Service 接口实现
// =============================================================================

// Name 返回服务名称 (Service 接口)
func (tsm *TailscaleService) Name() string {
	return constants.ServiceNameTailscale
}

// =============================================================================
// 公共工具函数
// =============================================================================

// updateHealthStatus 更新健康状态（消除重复代码）
func (tsm *TailscaleService) updateHealthStatus(healthy bool, err error) {
	healthMgr := GetGlobalHealthManager()
	healthMgr.UpdateServiceStatus(tsm.Name(), healthy, err)
}

// updateHealthStatusWithLog 更新健康状态并记录日志
func (tsm *TailscaleService) updateHealthStatusWithLog(healthy bool, err error, format string, args ...interface{}) {
	if err != nil {
		logging.Errorf(format, args...)
	} else {
		logging.Infof(format, args...)
	}
	tsm.updateHealthStatus(healthy, err)
}

// getTailscaleEnv 获取 Tailscale 环境配置
func (tsm *TailscaleService) getTailscaleEnv() *TailscaleEnv {
	return tsm.tailscaleEnv
}

// setTailscaleEnv 设置 Tailscale 环境配置
func (tsm *TailscaleService) setTailscaleEnv(tailscaleEnv *TailscaleEnv) {
	tsm.tailscaleEnv = tailscaleEnv
}

// cleanupExpiredAuthKey 清理过期的认证密钥
func (tsm *TailscaleService) cleanupExpiredAuthKey() {
	if tsm.authKey != "" && !tsm.authKeyExpiredTime.IsZero() && tsm.authKeyExpiredTime.Before(time.Now()) {
		logging.Infof("清理过期的认证密钥 (过期时间: %v)", tsm.authKeyExpiredTime)
		tsm.authKey = ""
		tsm.authKeyExpiredTime = time.Time{}
	}
}

// validateAuthKey 验证认证密钥是否有效
func (tsm *TailscaleService) validateAuthKey() bool {
	if tsm.authKey == "" {
		return false
	}

	if tsm.authKeyExpiredTime.IsZero() {
		return false
	}

	return tsm.authKeyExpiredTime.After(time.Now())
}

// initTailscaleEnv 初始化 Tailscale 环境配置
func (tsm *TailscaleService) initTailscaleEnv(node *coreV1.Node) *TailscaleEnv {
	isHost := tsm.preparer.GetConfig().Tailscale.Mode == "host"
	if isHost {
		// 验证 host 模式的路径
		configDir := filepath.Dir(constants.DefaultTailscaleHostSocketPath)
		if configDir == "" || configDir == "." {
			logging.Warnf("Invalid config directory path derived from socket path: %s", constants.DefaultTailscaleHostSocketPath)
			configDir = "/var/run/headcni" // 使用默认路径作为后备
		}

		tailscaleEnv := &TailscaleEnv{
			isDaemon:     isHost,
			configDir:    configDir,
			socketPath:   constants.DefaultTailscaleHostSocketPath,
			statePath:    "",
			pidPath:      "",
			hostNamePath: "",
			hostName:     node.Name,
			tailscaleNic: "tailscale0",
		}
		logging.Infof("Initialized host mode environment - ConfigDir: %s, SocketPath: %s", configDir, constants.DefaultTailscaleHostSocketPath)
		return tailscaleEnv
	} else {
		// 验证 daemon 模式的路径
		stateDir := constants.DefaultTailscaleDaemonStateDir
		hostnamePath := filepath.Join(stateDir, "hostname")

		// 在 daemon 模式下，确保使用独特的接口名称
		interfaceName := tsm.preparer.GetConfig().Tailscale.InterfaceName
		if interfaceName == "" {
			// 使用默认的 headcni01 接口名称
			interfaceName = "headcni01"
		}
		configDir := filepath.Dir(tsm.preparer.GetConfig().Tailscale.Socket.Path)

		tailscaleEnv := &TailscaleEnv{
			isDaemon:     !isHost,
			configDir:    configDir,
			socketPath:   tsm.preparer.GetConfig().Tailscale.Socket.Path,
			statePath:    constants.DefaultTailscaleDaemonStateFile,
			pidPath:      filepath.Join(configDir, "tailscaled.pid"),
			hostNamePath: hostnamePath,
			hostName:     tsm.readHostNameInDomain(hostnamePath),
			tailscaleNic: interfaceName,
		}
		logging.Infof("Initialized daemon mode environment - ConfigDir: %s, StateDir: %s, SocketPath: %s, Interface: %s", configDir, stateDir, tsm.preparer.GetConfig().Tailscale.Socket.Path, interfaceName)
		return tailscaleEnv
	}
}

// readHostNameInDomain 从文件读取主机名，如果文件不存在则生成新的
func (tsm *TailscaleService) readHostNameInDomain(path string) string {
	if path == "" {
		return ""
	}

	// 生成主机名的辅助函数
	generateHostname := func() string {
		return tsm.preparer.GetConfig().Tailscale.Hostname.Prefix + "-" + utils.RandomBase32Low(5)
	}

	// 验证主机名格式的辅助函数
	isValidHostname := func(hostname string) bool {
		return strings.HasPrefix(hostname, tsm.preparer.GetConfig().Tailscale.Hostname.Prefix) &&
			len(hostname) <= 63 &&
			regexp.MustCompile("^[a-z0-9-]+$").MatchString(hostname)
	}

	// 尝试读取现有主机名（必须 TrimSpace：文件常带尾部换行，否则会被 ^[a-z0-9-]+$
	// 判为无效而重新生成新名，导致节点在 Headscale 反复重注册、遗留僵尸节点）
	if hostnameBytes, err := os.ReadFile(path); err == nil {
		hostname := strings.TrimSpace(string(hostnameBytes))
		if isValidHostname(hostname) {
			return hostname
		}
	}

	// 生成新主机名并写入文件
	hostname := generateHostname()
	if err := os.WriteFile(path, []byte(hostname), 0644); err != nil {
		logging.Warnf("Failed to persist generated hostname to %s: %v", path, err)
	}
	return hostname
}

// Start 启动服务 (Service 接口)
func (tsm *TailscaleService) Start(ctx context.Context) error {
	tsm.mu.Lock()
	defer tsm.mu.Unlock()

	if tsm.isRunning {
		return nil
	}

	// 获取当前节点信息
	nodeName, err := tsm.preparer.GetK8sClient().GetCurrentNodeName()
	if err != nil {
		tsm.updateHealthStatus(false, err)
		return tsm.handleErrorWithLog(err, "Failed to get current node name: %w", err)
	}

	node, err := tsm.preparer.GetK8sClient().Nodes().Get(context.Background(), nodeName)
	if err != nil {
		tsm.updateHealthStatus(false, err)
		return tsm.handleErrorWithLog(err, "Failed to get current node: %w", err)
	}

	tsm.tailscaleEnv = tsm.initTailscaleEnv(node)
	tsm.hostname = node.Name

	// Headscale.AuthKey 是用于调用 Headscale API 的密钥，不是 Tailscale 登录密钥
	// 这里不需要设置 tsm.authKey，它会在需要时从 Headscale 获取

	// 根据配置模式选择启动方式
	mode := tsm.preparer.GetConfig().Tailscale.Mode
	var startErr error
	switch mode {
	case "host":
		startErr = tsm.startHostModeWithRoutes(node)
	case "daemon":
		startErr = tsm.startDaemonModeWithRoutes(node)
	default:
		startErr = fmt.Errorf("unknown tailscale mode: %s", mode)
	}

	if startErr != nil {
		tsm.updateHealthStatus(false, startErr)
		return fmt.Errorf("failed to start %s mode: %v", mode, startErr)
	}

	tsm.isRunning = true
	tsm.state = TailscaleServiceStateRunning
	tsm.startTime = time.Now()

	// 启动认证密钥过期监控
	go tsm.monitorAuthKeyExpiration(tsm.ctx)

	// 冷启动时，主动执行一次 MTU 扫描对齐，防止旧遗留 veth/cni0 网卡 MTU 不一致
	go func() {
		time.Sleep(5 * time.Second) // 等待网络接口稳定后执行
		logging.Infof("Executing initial cold-start MTU enforcement scan")
		if err := tsm.enforceNetworkMTU(); err != nil {
			logging.Warnf("Failed to enforce initial MTU scan: %v", err)
		}
	}()

	tsm.updateHealthStatus(true, nil)
	logging.Infof("Tailscale service started successfully for node: %s in %s mode", tsm.hostname, mode)
	return nil
}

func (tsm *TailscaleService) Reload(ctx context.Context) error {
	tsm.mu.Lock()
	defer tsm.mu.Unlock()

	logging.Infof("Reloading Tailscale service")

	if !tsm.isRunning {
		return fmt.Errorf("service is not running")
	}

	// 尝试重新加载配置文件
	newConfig := tsm.preparer.GetConfig()
	if newConfig != nil && newConfig.ConfigPath != "" {
		if cfg, err := config.LoadConfig(newConfig.ConfigPath); err == nil {
			newConfig = cfg
		} else {
			logging.Warnf("Failed to reload config, using existing config: %v", err)
		}
	}

	if !tsm.checkConfigChanged() {
		logging.Infof("Tailscale configuration unchanged, no reload needed")
		return nil
	}

	// 热更新路径：仅 MTU 变化时，不需要全量重启
	if tsm.isMTUOnlyChange() {
		logging.Infof("Detected MTU-only config change, attempting hot update")
		if err := tsm.hotUpdateMTU(ctx); err != nil {
			logging.Warnf("Hot MTU update failed (%v), falling back to full restart", err)
		} else {
			logging.Infof("Hot MTU update completed successfully")
			return nil
		}
	}

	logging.Infof("Tailscale configuration changed (structural), performing full restart")

	// 全量重启路径
	if err := tsm.Stop(ctx); err != nil {
		logging.Errorf("Failed to stop service during reload: %v", err)
	}
	if err := tsm.Start(ctx); err != nil {
		logging.Errorf("Failed to restart service during reload: %v", err)
		return err
	}

	logging.Infof("Tailscale service reloaded successfully")
	return nil
}

// hotUpdateMTU 热更新 MTU，不中断已运行的 Pod:
//  1. 对所有现有 veth (vthXXXX) 接口通过 netlink 热改 MTU
//  2. 对 TUN 接口 (headcni01) 进行 graceful restart（仅重启 tailscaled，不删除 Pod veth）
func (tsm *TailscaleService) hotUpdateMTU(ctx context.Context) error {
	newConfig := tsm.preparer.GetConfig()
	newNetworkMTU := newConfig.Network.MTU
	newTunMTU := newConfig.Tailscale.MTU
	oldConfig := tsm.preparer.GetOldConfig()

	// ── 步骤 1：热改所有 veth (vthXXXX) 接口的 MTU ──────────────────────────
	if newNetworkMTU > 0 && newNetworkMTU != oldConfig.Network.MTU {
		if err := tsm.enforceNetworkMTU(); err != nil {
			return fmt.Errorf("failed to enforce network MTU: %v", err)
		}
	}

	// ── 步骤 2：TUN 接口 (headcni01) MTU 需要通过重启 tailscaled 更新 ─────────
	// tailscaled 通过 TS_DEBUG_MTU 环境变量在启动时设置 TUN MTU，
	// 无法热改，需要 graceful restart（不影响 Pod veth）。
	if newTunMTU > 0 && newTunMTU != oldConfig.Tailscale.MTU {
		logging.Infof("TUN MTU changed (%d → %d), performing graceful tailscaled restart",
			oldConfig.Tailscale.MTU, newTunMTU)
		if err := tsm.gracefulRestartTailscaled(ctx, newTunMTU); err != nil {
			return fmt.Errorf("graceful tailscaled restart failed: %v", err)
		}
	}

	return nil
}

// enforceNetworkMTU 执行网络接口（veth/cni0）MTU 对齐扫描
func (tsm *TailscaleService) enforceNetworkMTU() error {
	newConfig := tsm.preparer.GetConfig()
	newNetworkMTU := newConfig.Network.MTU
	if newNetworkMTU <= 0 {
		return nil
	}

	updated, skipped, failed := 0, 0, 0
	links, err := netlink.LinkList()
	if err != nil {
		return fmt.Errorf("failed to list network links: %v", err)
	}
	for _, link := range links {
		name := link.Attrs().Name
		// 处理由 headcni 创建的 veth（前缀 "veth"）以及网桥接口 "cni0"
		if !strings.HasPrefix(name, "veth") && name != "cni0" {
			skipped++
			continue
		}
		if link.Attrs().MTU == newNetworkMTU {
			skipped++
			continue
		}
		if err := netlink.LinkSetMTU(link, newNetworkMTU); err != nil {
			logging.Warnf("Failed to set MTU %d on %s: %v", newNetworkMTU, name, err)
			failed++
		} else {
			logging.Infof("Enforced MTU %d → %d on %s", link.Attrs().MTU, newNetworkMTU, name)
			updated++
		}
	}
	logging.Infof("Network MTU enforcement summary: updated=%d skipped=%d failed=%d", updated, skipped, failed)
	return nil
}

// gracefulRestartTailscaled 优雅重启 tailscaled 以使新 TUN MTU 生效。
// 仅停止/重启 tailscaled 进程，不删除 Pod veth pair，已有 Pod 不中断。
func (tsm *TailscaleService) gracefulRestartTailscaled(ctx context.Context, newMTU int) error {
	if tsm.tailscaleEnv == nil {
		return fmt.Errorf("tailscaleEnv not initialized")
	}

	// 停止旧的 tailscaled 进程（只 kill 进程，不清理 veth）
	sm := tsm.preparer.GetTailscaleService()
	if err := sm.StopService(ctx, tsm.serviceName); err != nil {
		logging.Warnf("Failed to stop tailscale service during graceful restart: %v", err)
		// 继续重启，不因 stop 失败而中止
	}

	// 等待旧进程和 socket 完全释放
	time.Sleep(2 * time.Second)

	// 用新 MTU 启动 tailscaled
	_, err := sm.StartService(ctx, tsm.serviceName, tailscale.ServiceOptions{
		Hostname:   tsm.tailscaleEnv.hostName,
		Interface:  tsm.tailscaleEnv.tailscaleNic,
		AuthKey:    "", // 复用现有认证状态
		ControlURL: tsm.preparer.GetConfig().Tailscale.URL,
		SocketPath: tsm.tailscaleEnv.socketPath,
		StateFile:  tsm.tailscaleEnv.statePath,
		ConfigDir:  tsm.tailscaleEnv.configDir,
		MTU:        newMTU,
		Mode:       tailscale.ModeStandaloneTailscaled,
	})
	if err != nil {
		return fmt.Errorf("failed to restart tailscaled with MTU %d: %v", newMTU, err)
	}

	logging.Infof("Graceful tailscaled restart completed with TUN MTU=%d", newMTU)
	return nil
}

// IsRunning 检查服务是否正在运行 (Service 接口)
func (tsm *TailscaleService) IsRunning() bool {
	tsm.stateMu.RLock()
	defer tsm.stateMu.RUnlock()
	return tsm.state == TailscaleServiceStateRunning
}

// Stop 停止服务 (Service 接口)
func (tsm *TailscaleService) Stop(ctx context.Context) error {
	tsm.mu.Lock()
	defer tsm.mu.Unlock()

	if !tsm.isRunning {
		return nil
	}

	// 关键：优雅关闭（pod 停止/滚动升级）时【绝不】销毁数据面。
	// headcni01 接口、ip rule(3151-3155)、tailscaled 进程都必须保留，
	// 否则本节点所有 Pod 网络会随 pod 关闭而中断，滚动升级会逐节点拖垮集群。
	// tailscaled 通过 PID 文件(checkExistingProcess) 在新 pod 启动时被重新接管，
	// 因此这里只停掉本进程内的周期协程，不碰内核网络状态。
	//
	// 不调用 cleanupIPRules()：保留策略路由规则。
	// 不调用 StopService()：保留 tailscaled 进程与 headcni01 接口。
	// 真正需要销毁数据面的场景（如卸载 CNI）应由独立的显式清理入口处理，
	// 不能挂在常规 Stop() 上。

	// 仅取消上下文，停掉 monitorAndMaintainRules 等 30s 周期协程。
	if tsm.cancel != nil {
		tsm.cancel()
	}

	tsm.isRunning = false
	tsm.state = TailscaleServiceStateStopped

	// 更新健康状态
	healthMgr := GetGlobalHealthManager()
	healthMgr.UpdateServiceStatus(tsm.Name(), false, nil)

	logging.Infof("Tailscale service stopped (data plane preserved: headcni01 interface, ip rules and tailscaled kept alive)")
	return nil
}

// =============================================================================
// Host 模式相关函数
// =============================================================================

// startHostModeWithRoutes 启动 host 模式（监听主机 tailscaled + 路由管理）
func (tsm *TailscaleService) startHostModeWithRoutes(node *coreV1.Node) error {
	logging.Infof("Starting Tailscale service in host mode with route management")

	// 检查主机 tailscaled 是否运行
	if err := tsm.checkTailscaledHealth(); err != nil {
		return fmt.Errorf("host tailscaled health check failed: %v", err)
	}

	// 启动健康检查协程（包含等待就绪和路由设置）
	go tsm.hostModeHealthCheck(node)

	logging.Infof("Host mode started successfully")
	return nil
}

// [HOST] checkHostTailscaledHealth 检查主机 tailscaled 健康状态
func (tsm *TailscaleService) checkTailscaledHealth() error {
	socketPath := tsm.tailscaleEnv.socketPath
	// 检查 socket 文件是否存在
	if _, err := os.Stat(socketPath); os.IsNotExist(err) {
		return fmt.Errorf("host tailscaled socket not found: %s", socketPath)
	}

	// 获取状态之后 判断状态是否为Running
	status, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background())
	if err != nil {
		return fmt.Errorf("failed to get tailscale status: %v", err)
	}
	if status.BackendState != "Running" {
		return fmt.Errorf("host tailscaled not running")
	}

	logging.Infof("Host tailscaled health check passed")
	return nil
}

// [HOST] hostModeHealthCheck host 模式健康检查协程（包含等待就绪和路由设置）
func (tsm *TailscaleService) hostModeHealthCheck(node *coreV1.Node) {
	// 尝试初始设置
	hostReady := tsm.tryInitialSetup(node)

	// 开始定期健康检查
	logging.Infof("Starting periodic health checks...")
	ticker := time.NewTicker(tsm.healthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-tsm.ctx.Done():
			return
		case <-ticker.C:
			// 执行健康检查
			if err := tsm.performHealthCheck(); err != nil {
				tsm.updateHealthStatusWithLog(false, err, "Host mode health check failed: %v", err)
				// 如果未就绪，尝试重新设置
				if !hostReady {
					hostReady = tsm.tryInitialSetup(node)
				}
			} else {
				tsm.updateHealthStatusWithLog(true, nil, "Host mode health check passed")
				// 如果健康检查成功但之前未就绪，现在尝试设置
				if !hostReady {
					hostReady = tsm.tryInitialSetup(node)
				}
			}
		}
	}
}

// tryInitialSetup 尝试初始设置（等待就绪 + 设置路由）
func (tsm *TailscaleService) tryInitialSetup(node *coreV1.Node) bool {
	// 等待主机 tailscaled 准备就绪
	if err := tsm.waitForHostReady(); err != nil {
		logging.Errorf("Host tailscaled not ready: %v", err)
		tsm.updateHealthStatus(false, err)
		return false
	}

	logging.Infof("Host tailscaled is ready, setting up routes...")
	if err := tsm.setupAndManageRoutes(node); err != nil {
		logging.Warnf("Route management failed: %v", err)
		return false
	}

	logging.Infof("Initial setup completed successfully")
	return true
}

// [HOST] waitForHostReady 等待主机 tailscaled 准备就绪
func (tsm *TailscaleService) waitForHostReady() error {
	condition := func() (bool, error) {
		status, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background())
		if err != nil {
			return false, err
		}

		// 检查是否处于运行状态
		switch status.BackendState {
		case "Running":
			// 验证是否有有效的 IP 地址
			if status.Self != nil && len(status.Self.TailscaleIPs) > 0 {
				logging.Infof("Host tailscaled is ready with IP: %v", status.Self.TailscaleIPs)
				return true, nil
			}
		case "NeedsLogin":
			return false, fmt.Errorf("host tailscaled needs login")
		}

		return false, nil
	}
	return tsm.waitForCondition(condition, 60*time.Second, 3*time.Second, 20, "host tailscaled")
}

// performHealthCheck 通用健康检查函数（合并 host 和 daemon 模式）
func (tsm *TailscaleService) performHealthCheck() error {

	if err := tsm.checkTailscaledHealth(); err != nil {
		return fmt.Errorf("host health check failed: %v", err)
	}

	// 2. 检查本地 Pod CIDR 应用状态
	if err := tsm.checkLocalPodCIDRApplied(); err != nil {
		logging.Warnf("Local Pod CIDR check failed: %v", err)
		// 不返回错误，继续运行
	}

	// 3. 检查 Headscale 路由状态
	if err := tsm.checkHeadscaleRoutes(); err != nil {
		logging.Warnf("Headscale routes check failed: %v", err)
		// 不返回错误，继续运行
	}

	return nil
}

// =============================================================================
// Daemon 模式相关函数
// =============================================================================

// [DAEMON] startDaemonModeWithRoutes 启动 daemon 模式（完整管理逻辑 + 路由管理）
func (tsm *TailscaleService) startDaemonModeWithRoutes(node *coreV1.Node) error {
	logging.Infof("Starting Tailscale service in daemon mode with route management")

	// 1. 检查配置目录下的文件状态
	if err := tsm.checkDaemonConfigFiles(tsm.tailscaleEnv.configDir); err != nil {
		return fmt.Errorf("daemon config files check failed: %v", err)
	}

	// 2. 启动守护进程监控协程
	go tsm.daemonModeTailscaledKeepAlive()

	// 3. 启动健康检查协程（包含等待就绪和路由设置）
	go tsm.daemonModeHealthCheck(node)

	logging.Infof("Daemon mode started successfully")
	return nil
}

// [DAEMON] daemonModeTailscaledKeepAlive 守护进程保活监控
func (tsm *TailscaleService) daemonModeTailscaledKeepAlive() error {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	logging.Infof("Starting Tailscale daemon keep-alive monitor")

	for {
		select {
		case <-ticker.C:
			if err := tsm.monitorAndMaintainTailscaled(); err != nil {
				logging.Warnf("Tailscale daemon maintenance failed: %v", err)
			}
		case <-tsm.ctx.Done():
			logging.Infof("Tailscale daemon keep-alive monitor stopped")
			return nil
		}
	}
}

// [DAEMON] monitorAndMaintainTailscaled 监控并维护 Tailscale 守护进程
func (tsm *TailscaleService) monitorAndMaintainTailscaled() error {
	// 检查系统状态
	socketExists, stateExists, processExists, interfaceExists := tsm.checkSystemState()

	// 根据状态决定采取的行动
	return tsm.determineAndExecuteAction(socketExists, stateExists, processExists, interfaceExists)
}

// [DAEMON] checkSystemState 检查系统状态（合并多个检查函数）
func (tsm *TailscaleService) checkSystemState() (socketExists, stateExists, processExists, interfaceExists bool) {
	// 检查 socket 文件
	if _, err := os.Stat(tsm.tailscaleEnv.socketPath); err == nil {
		socketExists = true
		logging.Debugf("Socket file exists: %s", tsm.tailscaleEnv.socketPath)
	}

	// 检查state文件
	if _, err := os.Stat(tsm.tailscaleEnv.statePath); err == nil {
		stateExists = true
		logging.Debugf("State file exists: %s", tsm.tailscaleEnv.statePath)
	}

	// 检查进程文件
	if pidData, err := os.ReadFile(tsm.tailscaleEnv.pidPath); err == nil {
		if pidStr := strings.TrimSpace(string(pidData)); pidStr != "" {
			if pid, err := strconv.Atoi(pidStr); err == nil {
				if process, err := os.FindProcess(pid); err == nil {
					// 使用 syscall.Signal(0) (kill -0) 检测进程是否存活，os.Signal(nil) 无效
					if err := process.Signal(syscall.Signal(0)); err == nil {
						processExists = true
						logging.Debugf("Process file exists and process is running (PID: %d)", pid)
					}
				}
			}
		}
	}

	// 检查网络接口
	interfaceName := tsm.tailscaleEnv.tailscaleNic
	if interfaceName == "" {
		logging.Debugf("No interface name specified, skipping interface check")
		return
	}
	if _, err := os.Stat(fmt.Sprintf("/sys/class/net/%s", interfaceName)); err == nil {
		interfaceExists = true
		logging.Debugf("Tailscale interface exists: %s", interfaceName)
	}

	return
}

// [DAEMON] determineAndExecuteAction 根据状态决定并执行相应的行动
func (tsm *TailscaleService) determineAndExecuteAction(socketExists, stateExists, processExists, interfaceExists bool) error {
	// 情况1: 从未运行过 - socket, state, pid 文件都没有
	if !socketExists && !stateExists && !processExists && !interfaceExists {
		logging.Infof("Tailscale daemon never started, starting fresh")
		return tsm.startFreshTailscaled()
	}

	// 情况2: 进程死了但 socket 和 state 文件还在 - 复用现有数据启动
	if socketExists && stateExists && !processExists {
		logging.Infof("Tailscale daemon process died but socket and state files exist, reusing existing data to restart")
		return tsm.restartWithExistingData()
	}

	// 情况3: socket 文件丢失但 state 文件存在 - 复用状态数据重新启动
	if !socketExists && stateExists && !processExists {
		logging.Infof("Socket file missing but state file exists, reusing state data to restart")
		return tsm.restartWithExistingData()
	}

	// 情况4: 需要重新认证 - 进程存在但状态异常
	if socketExists && stateExists && processExists && interfaceExists {
		if err := tsm.checkTailscaledHealth(); err != nil {
			logging.Infof("Tailscale daemon needs re-authentication: %v", err)
			return tsm.handleReAuthentication()
		}
		logging.Debugf("Tailscale daemon is running normally")
		return nil
	}

	// 情况5: 文件不存在但接口存在 - 清理接口后重新启动
	if !socketExists && !stateExists && !processExists && interfaceExists {
		logging.Infof("Files missing but interface exists, cleaning up interface and starting fresh")
		return tsm.cleanupInterfaceAndStartFresh()
	}

	// 情况6 前的保护：只要 tailscaled 进程仍在且健康，就绝不 kill+重启。
	// 否则一些良性的状态组合（如接口名与 config.InterfaceName 不完全一致、
	// state 文件落盘位置不同）会落到 catch-all，把一个健康运行的 tailscaled
	// 每 15s 反复清理+重启，造成持续的数据面抖动。
	if processExists {
		if err := tsm.checkTailscaledHealth(); err == nil {
			logging.Debugf("Tailscale daemon process healthy despite unusual state (socket=%v state=%v iface=%v), leaving it running",
				socketExists, stateExists, interfaceExists)
			return nil
		}
	}

	// 情况6: 其他异常情况，需要清理和重建
	logging.Infof("Abnormal Tailscale daemon state detected, cleaning up and restarting")
	return tsm.cleanupAndRestartTailscaled()
}

// [DAEMON] startFreshTailscaled 启动全新的 Tailscale 守护进程
func (tsm *TailscaleService) startFreshTailscaled() error {
	logging.Infof("Starting fresh Tailscale daemon")

	// 清理可能存在的残留文件
	tsm.cleanupTailscaleFiles()

	// 启动新的 tailscaled 进程
	_, err := tsm.preparer.GetTailscaleService().StartService(context.Background(), tsm.serviceName, tailscale.ServiceOptions{
		Hostname:   tsm.tailscaleEnv.hostName,
		Interface:  tsm.tailscaleEnv.tailscaleNic,
		AuthKey:    "", // 空字符串表示使用现有认证
		ControlURL: tsm.preparer.GetConfig().Tailscale.URL,
		SocketPath: tsm.tailscaleEnv.socketPath,
		StateFile:  tsm.tailscaleEnv.statePath,
		ConfigDir:  tsm.tailscaleEnv.configDir, // 添加配置目录字段
		MTU:        tsm.preparer.GetConfig().Tailscale.MTU,
		Mode:       tailscale.ModeStandaloneTailscaled,
	})
	if err != nil {
		return fmt.Errorf("failed to start tailscale service: %v", err)
	}
	return nil
}

// [DAEMON] cleanupAndRestartTailscaled 清理并重启 Tailscale 守护进程
func (tsm *TailscaleService) cleanupAndRestartTailscaled() error {
	logging.Infof("Cleaning up and restarting Tailscale daemon")

	// 清理所有文件
	tsm.cleanupTailscaleFiles()

	// 重启服务
	if err := tsm.preparer.GetTailscaleService().StopService(context.Background(), tsm.serviceName); err != nil {
		logging.Warnf("Failed to stop existing service: %v", err)
	}

	// 启动新服务
	return tsm.startFreshTailscaled()
}

// [DAEMON] cleanupTailscaleFiles 清理 Tailscale 相关文件
func (tsm *TailscaleService) cleanupTailscaleFiles() {
	if tsm.preparer.GetConfig().Tailscale.Mode == "host" {
		return
	}

	// 安全检查：确保不会清理系统文件
	files := []string{
		tsm.tailscaleEnv.socketPath,
		tsm.tailscaleEnv.statePath,
		tsm.tailscaleEnv.pidPath,
	}

	for _, file := range files {
		if file != "" {
			// 额外安全检查：确保不会删除系统文件
			if strings.Contains(file, "/var/lib/tailscale") ||
				strings.Contains(file, "/usr") ||
				strings.Contains(file, "/opt") ||
				strings.Contains(file, "/var/run/tailscale") {
				logging.Warnf("跳过系统文件清理: %s", file)
				continue
			}

			if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
				logging.Warnf("Failed to remove file %s: %v", file, err)
			} else {
				logging.Debugf("Cleaned up file: %s", file)
			}
		}
	}
}

// [DAEMON] handleReAuthentication 处理重新认证
func (tsm *TailscaleService) handleReAuthentication() error {
	logging.Infof("Handling Tailscale re-authentication")

	// 尝试自动登录
	if err := tsm.attemptLogin(); err != nil {
		return fmt.Errorf("re-authentication failed: %v", err)
	}

	return nil
}

// [DAEMON] restartWithExistingData 复用现有数据重启 Tailscale 守护进程
func (tsm *TailscaleService) restartWithExistingData() error {
	logging.Infof("Restarting Tailscale daemon with existing data")

	// 直接启动服务，复用现有的 socket、state、pid 文件
	_, err := tsm.preparer.GetTailscaleService().StartService(context.Background(), tsm.serviceName, tailscale.ServiceOptions{
		Hostname:   tsm.tailscaleEnv.hostName,
		Interface:  tsm.tailscaleEnv.tailscaleNic,
		AuthKey:    "", // 空字符串表示使用现有认证
		ControlURL: tsm.preparer.GetConfig().Tailscale.URL,
		SocketPath: tsm.tailscaleEnv.socketPath,
		StateFile:  tsm.tailscaleEnv.statePath,
		ConfigDir:  tsm.tailscaleEnv.configDir, // 添加配置目录字段
		MTU:        tsm.preparer.GetConfig().Tailscale.MTU,
		Mode:       tailscale.ModeStandaloneTailscaled,
	})
	if err != nil {
		return fmt.Errorf("failed to restart with existing data: %v", err)
	}

	logging.Infof("Successfully restarted Tailscale daemon with existing data")
	return nil
}

// [DAEMON] cleanupInterfaceAndStartFresh 清理接口后重新启动
func (tsm *TailscaleService) cleanupInterfaceAndStartFresh() error {
	logging.Infof("Cleaning up Tailscale interface and starting fresh")

	// 清理 Tailscale 网络接口
	if err := tsm.cleanupTailscaleInterface(); err != nil {
		logging.Warnf("Failed to cleanup interface: %v", err)
	}

	// 启动全新的服务
	return tsm.startFreshTailscaled()
}

// [DAEMON] cleanupTailscaleInterface 清理 Tailscale 网络接口
func (tsm *TailscaleService) cleanupTailscaleInterface() error {
	if tsm.preparer.GetConfig().Tailscale.Mode == "host" {
		return nil
	}

	interfaceName := tsm.tailscaleEnv.tailscaleNic
	if interfaceName == "" {
		logging.Warnf("No interface name specified, skipping interface cleanup")
		return nil
	}

	// 安全检查：避免误删系统接口
	protectedInterfaces := []string{
		"tailscale0", // 主机 Tailscale 接口
		"eth0",       // 主要网络接口
		"ens",        // 现代 Linux 网络接口前缀
		"eno",        // 板载网络接口
		"enp",        // PCI 网络接口
		"lo",         // 回环接口
		"docker0",    // Docker 网桥
		"br-",        // Docker 网桥前缀
		"veth",       // 虚拟以太网接口
		"cali",       // Calico 接口
		"flannel",    // Flannel 接口
		"cni0",       // CNI 接口
		"weave",      // Weave 接口
	}

	// 检查是否为受保护的系统接口
	for _, protected := range protectedInterfaces {
		if strings.HasPrefix(interfaceName, protected) || interfaceName == protected {
			logging.Warnf("Skipping cleanup of protected system interface: %s", interfaceName)
			return nil
		}
	}

	// 在 Pod 环境中，ip 命令可能不可用，改用 netlink
	// 使用 netlink 删除网络接口
	links, err := netlink.LinkList()
	if err != nil {
		logging.Warnf("Failed to list network links: %v", err)
		return nil
	}

	// 查找并删除指定的接口
	for _, link := range links {
		if link.Attrs().Name == interfaceName {
			if err := netlink.LinkDel(link); err != nil {
				// 如果删除失败，记录警告但不返回错误
				logging.Warnf("Failed to delete interface %s: %v", interfaceName, err)
			} else {
				logging.Infof("Successfully cleaned up Tailscale interface: %s", interfaceName)
			}
			return nil
		}
	}

	logging.Debugf("Interface %s not found, nothing to clean up", interfaceName)
	return nil
}

// [DAEMON] checkDaemonConfigFiles 检查 daemon 模式配置文件
func (tsm *TailscaleService) checkDaemonConfigFiles(configDir string) error {
	logging.Infof("Checking daemon config files in: %s", configDir)

	// 验证配置目录路径
	if configDir == "" {
		return fmt.Errorf("config directory path is empty")
	}

	// 检查配置目录是否存在
	if _, err := os.Stat(configDir); os.IsNotExist(err) {
		logging.Infof("Config directory does not exist, creating: %s", configDir)
		if err := os.MkdirAll(configDir, 0755); err != nil {
			return fmt.Errorf("failed to create config directory '%s': %v", configDir, err)
		}
		logging.Infof("Successfully created config directory: %s", configDir)
	} else if err != nil {
		return fmt.Errorf("failed to check config directory '%s': %v", configDir, err)
	}

	return nil
}

// checkConfigChanged 检查配置是否发生变化（通用函数）
func (tsm *TailscaleService) checkConfigChanged() bool {
	newConfig := tsm.preparer.GetConfig()
	oldConfig := tsm.preparer.GetOldConfig()

	if oldConfig == nil || newConfig == nil {
		return false
	}

	// 检查所有关键配置
	return newConfig.Tailscale.Mode != oldConfig.Tailscale.Mode ||
		newConfig.Tailscale.Socket.Path != oldConfig.Tailscale.Socket.Path ||
		newConfig.Headscale.URL != oldConfig.Headscale.URL ||
		newConfig.Tailscale.MTU != oldConfig.Tailscale.MTU ||
		newConfig.Network.MTU != oldConfig.Network.MTU
}

// isMTUOnlyChange 判断本次配置变更是否仅为 MTU 变更（可热更新，无需全量重启）
func (tsm *TailscaleService) isMTUOnlyChange() bool {
	newConfig := tsm.preparer.GetConfig()
	oldConfig := tsm.preparer.GetOldConfig()
	if oldConfig == nil || newConfig == nil {
		return false
	}
	// 非 MTU 字段必须全部不变
	structuralChanged := newConfig.Tailscale.Mode != oldConfig.Tailscale.Mode ||
		newConfig.Tailscale.Socket.Path != oldConfig.Tailscale.Socket.Path ||
		newConfig.Headscale.URL != oldConfig.Headscale.URL
	if structuralChanged {
		return false
	}
	// MTU 至少有一项发生变化
	return newConfig.Tailscale.MTU != oldConfig.Tailscale.MTU ||
		newConfig.Network.MTU != oldConfig.Network.MTU
}

// handleErrorWithLog 通用错误处理函数，消除重复的错误处理模式
func (tsm *TailscaleService) handleErrorWithLog(err error, format string, args ...interface{}) error {
	if err != nil {
		logging.Errorf(format, args...)
		tsm.lastError = err
		tsm.state = TailscaleServiceStateError
	}
	return err
}

// [DAEMON] daemonModeHealthCheck daemon 模式健康检查协程（包含等待就绪和路由设置）
func (tsm *TailscaleService) daemonModeHealthCheck(node *coreV1.Node) {
	// 尝试初始设置
	daemonReady := tsm.tryDaemonInitialSetup(node)

	// 开始定期健康检查
	logging.Infof("Starting periodic health checks...")
	ticker := time.NewTicker(tsm.healthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-tsm.ctx.Done():
			return
		case <-ticker.C:
			// 执行健康检查
			if err := tsm.performHealthCheck(); err != nil {
				tsm.updateHealthStatusWithLog(false, err, "Daemon mode health check failed: %v", err)
				// 如果未就绪，尝试重新设置
				if !daemonReady {
					daemonReady = tsm.tryDaemonInitialSetup(node)
				}
			} else {
				tsm.updateHealthStatusWithLog(true, nil, "Daemon mode health check passed")
				// 如果健康检查成功但之前未就绪，现在尝试设置
				if !daemonReady {
					daemonReady = tsm.tryDaemonInitialSetup(node)
				}
			}
		}
	}
}

// tryDaemonInitialSetup 尝试 daemon 模式初始设置（等待就绪 + 设置路由）
func (tsm *TailscaleService) tryDaemonInitialSetup(node *coreV1.Node) bool {
	// 等待守护进程就绪
	if err := tsm.waitForDaemonReady(); err != nil {
		logging.Errorf("Daemon not ready: %v", err)
		tsm.updateHealthStatus(false, err)
		return false
	}

	logging.Infof("Daemon is ready, setting up routes...")
	if err := tsm.setupAndManageRoutes(node); err != nil {
		logging.Warnf("Route management failed: %v", err)
		return false
	}

	logging.Infof("Daemon initial setup completed successfully")
	return true
}

// [DAEMON] waitForDaemonReady 等待 daemon 模式 tailscaled 准备就绪
func (tsm *TailscaleService) waitForDaemonReady() error {
	condition := func() (bool, error) {
		status, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background())
		if err != nil {
			return false, err
		}

		// 检查连接状态
		switch status.BackendState {
		case "Running":
			// 验证是否有有效的 IP 地址
			if status.Self != nil && len(status.Self.TailscaleIPs) > 0 {
				logging.Infof("Daemon tailscaled is ready with IP: %v", status.Self.TailscaleIPs)
				return true, nil
			}
		case "NeedsLogin":
			logging.Infof("Daemon tailscaled needs login, attempting auto-login with auth key")
			// 尝试使用认证密钥登录
			if err := tsm.attemptLogin(); err != nil {
				logging.Warnf("Auto-login failed: %v", err)
			}
		}

		return false, nil
	}

	return tsm.waitForCondition(condition, 3*time.Minute, 5*time.Second, 36, "daemon tailscaled")
}

// =============================================================================
// Public 模式相关函数
// =============================================================================

// [PUBLIC] setupAndManageRoutes 设置和管理路由（两种模式共用）
func (tsm *TailscaleService) setupAndManageRoutes(node *coreV1.Node) error {
	logging.Infof("Setting up and managing routes for node: %s", node.Name)

	podLocalCIDR, err := tsm.preparer.GetK8sClient().Nodes().GetPodCIDR(node.Name)
	if err != nil {
		return fmt.Errorf("failed to get Pod CIDR for node %s: %w", node.Name, err)
	}
	if podLocalCIDR == "" {
		return fmt.Errorf("no Pod CIDR found for node %s", node.Name)
	}

	logging.Infof("Node %s Pod CIDR: %s", node.Name, podLocalCIDR)

	// 1. 获取 Tailscale IP 和节点密钥
	tailscaleIP, nodeKey, err := tsm.getTailscaleInfo()
	if err != nil {
		return fmt.Errorf("failed to get tailscale info: %v", err)
	}

	logging.Infof("Tailscale IP: %s, Node Key: %s...", tailscaleIP.String(), nodeKey[:min(10, len(nodeKey))])

	// 2. 设置客户端路由偏好
	if err := tsm.setupClientRoutePreferences(); err != nil {
		logging.Warnf("Failed to setup client route preferences: %v", err)
		// 不返回错误，继续执行
	}

	// 3. 配置路由通告（通过 manageHeadscaleRoutes 处理）
	if err := tsm.manageHeadscaleRoutes(podLocalCIDR, tailscaleIP.String()); err != nil {
		logging.Warnf("Failed to configure route advertisement: %v", err)
		// 不返回错误，继续执行
	}

	// 4. 等待路由同步到 Headscale
	if err := tsm.waitForRouteSync(podLocalCIDR); err != nil {
		logging.Warnf("Route sync failed: %v", err)
		// 不返回错误，继续执行
	}

	// 5. 管理 Headscale 路由（批准路由）
	if err := tsm.manageHeadscaleRoutes(podLocalCIDR, tailscaleIP.String()); err != nil {
		logging.Warnf("Failed to manage headscale routes: %v", err)
		// 不返回错误，继续执行
	}

	// 6. 上传 Tailscale 信息到节点注解
	if err := tsm.uploadTailscaleInfo(tailscaleIP, nodeKey); err != nil {
		logging.Warnf("Failed to upload tailscale info: %v", err)
		// 不返回错误，继续执行
	}

	// 启动规则监控和维护
	// 幂等：setupAndManageRoutes 会被 daemonModeHealthCheck 的重试路径反复调用，
	// 若每次都起一个 30s 周期协程，会造成协程与内存无限增长（曾经导致 1Gi cgroup OOM）。
	tsm.monitorOnce.Do(func() {
		tsm.wg.Add(1)
		go func() {
			defer tsm.wg.Done()
			tsm.monitorAndMaintainRules()
		}()
	})

	logging.Infof("Route setup completed")
	return nil
}

func isSameNetwork(ip1, ip2 net.IP) bool {
	// 如果都是IPv4，检查前2个字节是否相同 (相当于/16网段)
	if ip1.To4() != nil && ip2.To4() != nil {
		ip1v4 := ip1.To4()
		ip2v4 := ip2.To4()
		return ip1v4[0] == ip2v4[0] && ip1v4[1] == ip2v4[1]
	}
	return false
}

// removeLegacyCatchAllRule 删除旧版 fork 遗留的 catch-all 规则。
//
// 旧 fork 的 baseIPRules 里有一条 `Priority: 70`（配 ipPolicyPrefBase=3200 即
// pref 3270）的 `from all lookup 53` 规则，正是把宿主↔宿主 / 宿主→公网流量
// 劫持进 headcni 隧道、导致宿主实例退到 DERP 的根因。
//
// 新版 fork 已删除它，但 tailscaled 的 delIPRules 只按自己认识的 pref 删除
// （3210/3230/3250），不会碰 3270，所以升级后它会**残留**，表现为
// “补丁改了但现网毫无变化”。必须在 daemon 侧主动清理。
//
// 识别条件：pref 在 3200-3299、table==53、且无 src/dst。新版该区间的三条
// bypass 规则分別指向 main(254)/default(253)/unreachable，均不会误中。
func (tsm *TailscaleService) removeLegacyCatchAllRule() {
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		logging.Warnf("Failed to list ip rules for legacy cleanup: %v", err)
		return
	}
	for _, r := range rules {
		if r.Priority < 3200 || r.Priority > 3299 {
			continue
		}
		if r.Table != 53 || r.Dst != nil || r.Src != nil {
			continue
		}
		rc := r
		if err := netlink.RuleDel(&rc); err != nil {
			logging.Warnf("Failed to delete legacy catch-all ip rule (pref %d, lookup 53): %v", r.Priority, err)
		} else {
			logging.Infof("Removed legacy headcni catch-all ip rule: pref %d, from all lookup 53", r.Priority)
		}
	}
}

func (tsm *TailscaleService) addIPRuleInHost() error {
	// 升级兼容：清掉旧 fork 留下的 catch-all（pref 3270 → lookup 53）。
	tsm.removeLegacyCatchAllRule()

	//ip rule add from <tailscale_ip> lookup 53 priority 153
	//ip rule add to <pod_local_cidr> table main priority 152
	tailscaleIP, err := tsm.preparer.GetTailscaleClient().GetIP(context.Background())
	if err != nil {
		logging.Warnf("Failed to get tailscale ip: %v", err)
		return err
	}

	nodeName, err := tsm.preparer.GetK8sClient().GetCurrentNodeName()
	if err != nil {
		tsm.updateHealthStatus(false, err)
		return tsm.handleErrorWithLog(err, "Failed to get current node name: %w", err)
	}
	podLocalCIDR, err := tsm.preparer.GetK8sClient().Nodes().GetPodCIDR(nodeName)
	if err != nil {
		logging.Warnf("Failed to get pod local cidr: %v", err)
		return err
	}
	// 将 podLocalCIDR 转换为 *net.IPNet
	_, podLocalCIDRNet, err := net.ParseCIDR(podLocalCIDR)
	if err != nil {
		logging.Warnf("Failed to parse pod local cidr: %v", err)
		return err
	}

	// 检查当前规则列表
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		logging.Warnf("Failed to get rules: %v", err)
		return err
	}

	// 检查机器上是否有tailscale0的ip并添加双向互访保护规则
	localIP, err := tsm.preparer.GetTailscaleClient().GetLocalIP(context.Background())
	if err == nil && localIP.IsValid() {
		if localIP.String() != tailscaleIP.String() {
			if err := tsm.manageRule(rules, localIP, nil, 52, 3152, "from"); err != nil {
				logging.Warnf("Failed to add local IP rule: %v", err)
			}
			// 3154: to <host_tailscale_ip> lookup main
			hostTSNet := &net.IPNet{IP: net.IP(localIP.AsSlice()), Mask: net.CIDRMask(32, 32)}
			if err := tsm.manageRule(rules, netip.Addr{}, hostTSNet, 254, 3154, "to"); err != nil {
				logging.Warnf("Failed to add host TS IP bypass rule: %v", err)
			}
		}
	}

	// 添加两个规则（并行执行，互不影响）
	if err := tsm.manageRule(rules, tailscaleIP, nil, 53, 3153, "from"); err != nil {
		logging.Warnf("Failed to add tailscale IP rule: %v", err)
	}

	// 3155: to <pod_tailscale_ip> lookup main
	podTSNet := &net.IPNet{IP: net.IP(tailscaleIP.AsSlice()), Mask: net.CIDRMask(32, 32)}
	if err := tsm.manageRule(rules, netip.Addr{}, podTSNet, 254, 3155, "to"); err != nil {
		logging.Warnf("Failed to add pod TS IP bypass rule: %v", err)
	}

	if err := tsm.manageRule(rules, netip.Addr{}, podLocalCIDRNet, 254, 3151, "to"); err != nil {
		// 重要：3151（本机 Pod → main）是 3156 基址规则的安全前提。
		// 基址规则把整个 POD_CIDR 拉向 table 53，只有靠 3151 更小的 pref
		// 才能把本机 Pod 拦回 main 表。如果 3151 没装上，下一条基址规则
		// 会把本机 Pod 流量卷进 table 53（53 无本机网段 → 落到 5270 →
		// 宿主 table 52 的 tailscale0），造成本机 Pod 异常。
		// 因此这里必须直接返回，宁可本次不下发基址规则。
		logging.Warnf("Failed to add pod CIDR rule (pref 3151): %v; skipping pod base rule this round to protect local pods", err)
		return nil
	}

	// 3156+：远端 Pod 网段 → headcni 自己的路由表（fork 中已由 52 改为 53）。
	//
	// 旧方案完全依赖 fork 里 baseIPRules 的 catch-all（"from all lookup 53"）
	// 把 Pod 流量导入 table 53；但那条 catch-all 的优先级排在宿主 tailscaled 的
	// 52xx 之前，会把宿主↔宿主 / 宿主→公网的流量一起劫持，导致宿主实例的 UDP
	// socket 长期空闲、NAT 映射老化，最终退到 DERP。因此那两条已在 fork 中删除，
	// 改由这里按目的网段精确下发。
	if err := tsm.syncRemotePodRules(podLocalCIDR); err != nil {
		logging.Warnf("Failed to sync remote pod routing rules: %v", err)
	}

	return nil
}

const (
	// remotePodRulePrefBase/Max 界定"远端 Pod 网段"规则的优先级区间。
	// 必须 > 3151（否则会抢掉本机 Pod 的 lookup main），且远低于宿主
	// tailscaled 的 5210-5270。
	remotePodRulePrefBase = 3156
	remotePodRulePrefMax  = 3199
	// podSourceRulePref: "from <POD_CIDR> lookup 53"，回程路径必需，见 syncRemotePodRules。
	podSourceRulePref = 3160
	// headcni 的 tailscaled fork 把路由表从 52 改成了 53。
	remotePodRuleTable = 53
)

// desiredRemotePodCIDRs 计算"应当经 headcni 隧道转发"的远端网段集合。
//
// 来源两处，合并去重：
//  1. K8s 各节点 PodCIDR（排除本节点）——覆盖集群主网段
//  2. tailscaled 已接受的 peer PrimaryRoutes——覆盖额外宣告的网段
//     （例如 10.3.0.0/24、10.90.0.0/24 这类 subnet router 路由）
//
// 绝不含本机 PodCIDR，也绝不接受 0.0.0.0/0（那是 exit-node 的语义，不属于这里）。
func (tsm *TailscaleService) desiredRemotePodCIDRs(localPodCIDR string) []netip.Prefix {
	set := make(map[netip.Prefix]struct{}, 16)

	// 只收落在 Pod 基础网段（config.network.podCIDR.base，即 POD_CIDR）内的路由。
	// 宿主 subnet router 宣告的业务网段（例如 10.3.0.0/24、10.90.0.0/24）
	// 不属于 Pod 流量，不应由 headcni 的隧道承载，直接过滤掉。
	podBase, ok := tsm.podBasePrefix()
	if !ok {
		logging.Warnf("Pod CIDR base is unset; remote pod routes will not be filtered to the pod range")
	}

	add := func(p netip.Prefix) {
		if !p.IsValid() || p.Bits() == 0 {
			return
		}
		p = p.Masked()
		if podBase.IsValid() && (p.Bits() < podBase.Bits() || !podBase.Contains(p.Addr())) {
			return
		}
		set[p] = struct{}{}
	}

	if cidrs, err := tsm.preparer.GetK8sClient().Nodes().GetAllPodCIDRs(); err != nil {
		logging.Warnf("Failed to list node pod CIDRs: %v", err)
	} else {
		for _, c := range cidrs {
			if c == "" || c == localPodCIDR {
				continue
			}
			if p, err := netip.ParsePrefix(c); err == nil {
				add(p)
			}
		}
	}

	if status, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background()); err == nil && status != nil {
		for _, peer := range status.Peer {
			if peer == nil || peer.PrimaryRoutes == nil {
				continue
			}
			for i := 0; i < peer.PrimaryRoutes.Len(); i++ {
				add(peer.PrimaryRoutes.At(i))
			}
		}
	} else if err != nil {
		logging.Warnf("Failed to get tailscale status for remote routes: %v", err)
	}

	// 本机 Pod 网段必须显式排除：否则会覆盖 3151 的直连语义，
	// 把本机 Pod 流量绕进隧道。
	if localPodCIDR != "" {
		if lp, err := netip.ParsePrefix(localPodCIDR); err == nil {
			delete(set, lp.Masked())
		}
	}

	out := make([]netip.Prefix, 0, len(set))
	for p := range set {
		out = append(out, p)
	}
	// 稳定排序，保证同一集合每次分配到的优先级一致，避免无意义的增删。
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// reconcileRemotePodRules 幂等维护 "to <remotePodCIDR> lookup 53 pref 3156..3199"。
//
// 在 30s 周期里反复调用（新增节点 → 新增规则，节点下线 → 删除规则）。
// 优先级采用“稳定分配”：已在区间内的网段保持原有 pref 不变，新网段只占用
// 最小空闲槽位。这样新增一个排在中间的网段时，不会把所有后续规则重排一遍。
func (tsm *TailscaleService) reconcileRemotePodRules(localPodCIDR string) error {
	want := tsm.desiredRemotePodCIDRs(localPodCIDR)

	wantSet := make(map[string]struct{}, len(want))
	for _, p := range want {
		wantSet[p.String()] = struct{}{}
	}

	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return fmt.Errorf("failed to list ip rules: %w", err)
	}

	// 该区间内的规则只可能由本函数创建（3151-3155 / 31xx bypass 均已避开）。
	existing := make(map[string]netlink.Rule, len(rules))
	usedPref := make(map[int]string, len(rules))
	for _, r := range rules {
		if r.Priority < remotePodRulePrefBase || r.Priority > remotePodRulePrefMax {
			continue
		}
		if r.Table != remotePodRuleTable || r.Dst == nil || r.Src != nil {
			continue
		}
		p, err := netip.ParsePrefix(r.Dst.String())
		if err != nil {
			continue
		}
		key := p.Masked().String()
		existing[key] = r
		usedPref[r.Priority] = key
	}

	// 1) 删除已不需要的网段（节点下线 / 路由撤回），并释放优先级槽位
	removed := 0
	for key, r := range existing {
		if _, ok := wantSet[key]; ok {
			continue
		}
		rc := r
		if err := netlink.RuleDel(&rc); err != nil {
			logging.Warnf("Failed to delete stale remote pod rule %s pref %d: %v", key, r.Priority, err)
			continue
		}
		logging.Infof("Removed stale remote pod rule: to %s lookup %d priority %d", key, remotePodRuleTable, r.Priority)
		delete(usedPref, r.Priority)
		delete(existing, key)
		removed++
	}

	// 2) 为新网段分配最小空闲优先级并下发；已存在的不动
	nextFreePref := func() int {
		for p := remotePodRulePrefBase; p <= remotePodRulePrefMax; p++ {
			if _, ok := usedPref[p]; !ok {
				return p
			}
		}
		return -1
	}

	added := 0
	for _, p := range want {
		key := p.String()
		if _, ok := existing[key]; ok {
			continue // 已存在，保持原优先级
		}
		pref := nextFreePref()
		if pref < 0 {
			logging.Warnf("Remote pod rule priority window %d-%d exhausted, skipping %s",
				remotePodRulePrefBase, remotePodRulePrefMax, key)
			break
		}

		nr := netlink.NewRule()
		nr.Priority = pref
		nr.Table = remotePodRuleTable
		nr.Dst = &net.IPNet{
			IP:   net.IP(p.Addr().AsSlice()),
			Mask: net.CIDRMask(p.Bits(), p.Addr().BitLen()),
		}
		if err := netlink.RuleAdd(nr); err != nil {
			logging.Warnf("Failed to add remote pod rule to %s lookup %d pref %d: %v", key, remotePodRuleTable, pref, err)
			continue
		}
		logging.Infof("Added remote pod rule: to %s lookup %d priority %d", key, remotePodRuleTable, pref)
		usedPref[pref] = key
		existing[key] = *nr
		added++
	}

	if added > 0 || removed > 0 {
		logging.Infof("Reconciled remote pod CIDR rules: %d desired, %d added, %d removed", len(want), added, removed)
	}
	return nil
}

// podBasePrefix 返回 config.network.podCIDR.base（POD_CIDR）对应的前缀。
func (tsm *TailscaleService) podBasePrefix() (netip.Prefix, bool) {
	base := tsm.preparer.GetConfig().Network.PodCIDR.Base
	if base == "" {
		return netip.Prefix{}, false
	}
	p, err := netip.ParsePrefix(base)
	if err != nil {
		return netip.Prefix{}, false
	}
	return p.Masked(), true
}

// syncRemotePodRules 维护“远端 Pod 网段 → headcni 的 table 53”的路由规则。
//
// 默认只下发一条基址规则：
//
//	pref 3156: to <POD_CIDR> lookup 53
//
// 为什么不逐网段下发：
//   - ip rule 只能匹配单个 prefix，N 个节点就需要 N-1 条，而优先级窗口有限；
//   - 每加/删节点都要变更规则，产生无意义的 churn；
//   - 所有 Pod 网段本来都在 POD_CIDR 内，一条基址规则语义等价；
//   - 本机 Pod 由 pref 3151（更小，先命中）的 "to <localPodCIDR> lookup main" 兜住；
//   - 落在 /16 之外的非 Pod 网段（如 10.3.0.0/24）自然落回宿主自己的 table 52。
//
// 未分配的 Pod IP 在 table 53 查不到路由时，内核会继续落到 5270，
// 与逐条实现的行为一致，不会黑洞。
//
// 仅当 POD_CIDR 缺失或非法时，才退回逐网段枚举（reconcileRemotePodRules）。
func (tsm *TailscaleService) syncRemotePodRules(localPodCIDR string) error {
	base, ok := tsm.podBasePrefix()
	if !ok {
		logging.Warnf("Pod CIDR base unset or invalid; falling back to per-node pod CIDR enumeration")
		return tsm.reconcileRemotePodRules(localPodCIDR)
	}

	// 安全闸：基址规则会把整个 POD_CIDR 指向 table 53。只有当本机 PodCIDR
	// 确实落在该基址内、且本机例外规则（to <localPodCIDR> lookup main）
	// 确实存在时，才能保证本机 Pod 不被卷入。任一条件不满足，就退回
	// 逐网段枚举（它天然排除本机网段，不会误伤）。
	localPrefix, err := netip.ParsePrefix(localPodCIDR)
	if err != nil {
		logging.Warnf("Local pod CIDR %q unparsable; falling back to per-node pod CIDR enumeration", localPodCIDR)
		return tsm.reconcileRemotePodRules(localPodCIDR)
	}
	localPrefix = localPrefix.Masked()
	if localPrefix.Bits() < base.Bits() || !base.Contains(localPrefix.Addr()) {
		logging.Warnf("Local pod CIDR %s is not inside POD_CIDR %s; falling back to per-node enumeration", localPrefix, base)
		return tsm.reconcileRemotePodRules(localPodCIDR)
	}

	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return fmt.Errorf("failed to list ip rules: %w", err)
	}

	// 本机例外规则必须存在，否则不下发基址规则。
	localExempt := false
	for _, r := range rules {
		if r.Priority != 3151 || r.Table != 254 || r.Dst == nil || r.Src != nil {
			continue
		}
		if p, err := netip.ParsePrefix(r.Dst.String()); err == nil && p.Masked() == localPrefix {
			localExempt = true
			break
		}
	}
	if !localExempt {
		logging.Warnf("Local pod exception rule (to %s lookup main pref 3151) is missing; skipping pod base rule to protect local pods", localPrefix)
		return nil
	}

	// 删除区间内与目标不符的规则：既包括上一版逐网段实现留下的残留，
	// 也包括 POD_CIDR 变更后失效的旧基址规则。
	found := false
	for _, r := range rules {
		if r.Priority < remotePodRulePrefBase || r.Priority > remotePodRulePrefMax {
			continue
		}
		if r.Table != remotePodRuleTable || r.Dst == nil || r.Src != nil {
			continue
		}
		p, err := netip.ParsePrefix(r.Dst.String())
		if err != nil {
			continue
		}
		if r.Priority == remotePodRulePrefBase && p.Masked() == base {
			found = true
			continue
		}
		rc := r
		if err := netlink.RuleDel(&rc); err != nil {
			logging.Warnf("Failed to delete superseded remote pod rule to %s pref %d: %v", p.Masked(), r.Priority, err)
		} else {
			logging.Infof("Removed superseded remote pod rule: to %s lookup %d priority %d", p.Masked(), remotePodRuleTable, r.Priority)
		}
	}

	if !found {
		nr := netlink.NewRule()
		nr.Priority = remotePodRulePrefBase
		nr.Table = remotePodRuleTable
		nr.Dst = &net.IPNet{
			IP:   net.IP(base.Addr().AsSlice()),
			Mask: net.CIDRMask(base.Bits(), base.Addr().BitLen()),
		}
		if err := netlink.RuleAdd(nr); err != nil {
			return fmt.Errorf("failed to add pod base rule to %s lookup %d pref %d: %w",
				base, remotePodRuleTable, remotePodRulePrefBase, err)
		}
		logging.Infof("Added pod base rule: to %s lookup %d priority %d", base, remotePodRuleTable, remotePodRulePrefBase)
	}

	// 3160: from <POD_CIDR> lookup 53 —— 回程必需。
	//
	// 本机 Pod 发往 tailnet IP（10.2.x）的包，典型场景是远端节点经 envoy 访问本机
	// traefik 后、traefik pod 回给 10.2.x 的响应。若按默认规则落到宿主 tailscaled
	// 的 table 52，宿主的 tailscaled 会因源地址 10.42.x 不属于它自己的地址或宣告
	// 网段而丢包，表现为“请求能到、回程全无”。
	// 指到 table 53 即由 headcni 的 tailscaled 发出（它宣告了该 Pod 网段，源地址
	// 合法），跨节点 Pod↔宿主双向才通。
	srcFound := false
	for _, r := range rules {
		if r.Priority != podSourceRulePref || r.Table != remotePodRuleTable {
			continue
		}
		if r.Src == nil || r.Dst != nil {
			continue
		}
		if p, err := netip.ParsePrefix(r.Src.String()); err == nil && p.Masked() == base {
			srcFound = true
			break
		}
	}
	if !srcFound {
		nr := netlink.NewRule()
		nr.Priority = podSourceRulePref
		nr.Table = remotePodRuleTable
		nr.Src = &net.IPNet{
			IP:   net.IP(base.Addr().AsSlice()),
			Mask: net.CIDRMask(base.Bits(), base.Addr().BitLen()),
		}
		if err := netlink.RuleAdd(nr); err != nil {
			return fmt.Errorf("failed to add pod source rule from %s lookup %d pref %d: %w",
				base, remotePodRuleTable, podSourceRulePref, err)
		}
		logging.Infof("Added pod source rule: from %s lookup %d priority %d", base, remotePodRuleTable, podSourceRulePref)
	}
	return nil
}

// 通用的规则管理函数
func (tsm *TailscaleService) manageRule(existingRules []netlink.Rule, srcIP netip.Addr, dstNet *net.IPNet, table, priority int, ruleType string) error {
	// 检查是否已存在完全匹配的规则
	for _, rule := range existingRules {
		if tsm.isRuleMatch(rule, srcIP, dstNet, table, priority, ruleType) {
			logging.Infof("%s rule already exists: %s %s lookup %d priority %d",
				strings.Title(ruleType), ruleType, tsm.getRuleDescription(srcIP, dstNet), table, priority)
			return nil
		}
	}

	// 删除同网段的旧规则
	if err := tsm.deleteOldRules(existingRules, srcIP, dstNet, table, priority, ruleType); err != nil {
		return err
	}

	// 添加新规则
	return tsm.addNewRule(srcIP, dstNet, table, priority, ruleType)
}

// 检查规则是否匹配
func (tsm *TailscaleService) isRuleMatch(rule netlink.Rule, srcIP netip.Addr, dstNet *net.IPNet, table, priority int, ruleType string) bool {
	if rule.Priority != priority || rule.Table != table {
		return false
	}

	if ruleType == "from" {
		return rule.Src != nil &&
			srcIP.IsValid() &&
			rule.Src.IP.Equal(srcIP.AsSlice()) &&
			rule.Src.Mask.String() == net.CIDRMask(32, 32).String() &&
			rule.Dst == nil
	} else { // to rule
		return rule.Dst != nil &&
			dstNet != nil &&
			rule.Dst.IP.Equal(dstNet.IP) &&
			rule.Dst.Mask.String() == dstNet.Mask.String() &&
			rule.Src == nil
	}
}

// 删除旧规则
func (tsm *TailscaleService) deleteOldRules(existingRules []netlink.Rule, srcIP netip.Addr, dstNet *net.IPNet, table, priority int, ruleType string) error {
	var rulesToDelete []*netlink.Rule

	for _, rule := range existingRules {
		if rule.Priority == priority && rule.Table == table {
			if ruleType == "from" && rule.Src != nil && rule.Dst == nil {
				if isSameNetwork(rule.Src.IP, srcIP.AsSlice()) && !rule.Src.IP.Equal(srcIP.AsSlice()) {
					ruleCopy := rule
					rulesToDelete = append(rulesToDelete, &ruleCopy)
					logging.Infof("Found old from rule in same network to delete: from %s lookup %d priority %d",
						rule.Src.IP.String(), table, priority)
				}
			} else if ruleType == "to" && rule.Dst != nil && rule.Src == nil {
				if rule.Dst.String() == dstNet.String() {
					ruleCopy := rule
					rulesToDelete = append(rulesToDelete, &ruleCopy)
					logging.Infof("Found old to rule to delete: to %s table main priority %d",
						rule.Dst.String(), priority)
				}
			}
		}
	}

	// 删除旧规则
	for _, rule := range rulesToDelete {
		if err := netlink.RuleDel(rule); err != nil {
			logging.Warnf("Failed to delete old %s rule %v: %v", ruleType, rule, err)
		} else {
			logging.Infof("Deleted old %s rule: %s %s lookup %d priority %d",
				ruleType, ruleType, tsm.getRuleDescription(srcIP, dstNet), table, priority)
		}
	}

	return nil
}

// 添加新规则
func (tsm *TailscaleService) addNewRule(srcIP netip.Addr, dstNet *net.IPNet, table, priority int, ruleType string) error {
	newRule := netlink.NewRule()
	newRule.Table = table
	newRule.Priority = priority

	if ruleType == "from" {
		ip := net.IP(srcIP.AsSlice()).To4()
		if ip == nil {
			return fmt.Errorf("invalid IPv4 address: %s", srcIP)
		}
		newRule.Src = &net.IPNet{
			IP:   ip,
			Mask: net.CIDRMask(32, 32),
		}
	} else { // to rule
		newRule.Dst = &net.IPNet{
			IP:   dstNet.IP,
			Mask: dstNet.Mask,
		}
	}

	var tableName string
	if table == 254 {
		tableName = "main"
	} else {
		tableName = fmt.Sprintf("%d", table)
	}
	logging.Infof("Attempting to add %s rule: %s %s lookup %s priority %d",
		ruleType, ruleType, tsm.getRuleDescription(srcIP, dstNet), tableName, priority)

	if err := netlink.RuleAdd(newRule); err != nil {
		logging.Warnf("Failed to add %s rule: %v", ruleType, err)
		return err
	}

	logging.Infof("Successfully added %s rule: %s %s lookup %s priority %d",
		ruleType, ruleType, tsm.getRuleDescription(srcIP, dstNet), tableName, priority)
	return nil
}

// cleanupIPRules 清理之前添加的 IP 规则
func (tsm *TailscaleService) cleanupIPRules() error {
	logging.Infof("Cleaning up IP rules...")

	// 获取当前规则列表
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		logging.Warnf("Failed to get rules for cleanup: %v", err)
		return err
	}

	// 清理我们添加的规则（优先级 3151 - 3155）
	prioritiesToClean := []int{3151, 3152, 3153, 3154, 3155}

	for _, priority := range prioritiesToClean {
		for _, rule := range rules {
			if rule.Priority == priority {
				if err := netlink.RuleDel(&rule); err != nil {
					logging.Warnf("Failed to delete rule with priority %d: %v", priority, err)
				} else {
					logging.Infof("Successfully deleted rule with priority %d", priority)
				}
			}
		}
	}

	// 清理远端 Pod 网段规则（3156-3199 区间专属于 reconcileRemotePodRules）。
	for _, rule := range rules {
		if rule.Priority < remotePodRulePrefBase || rule.Priority > remotePodRulePrefMax {
			continue
		}
		if rule.Table != remotePodRuleTable {
			continue
		}
		if err := netlink.RuleDel(&rule); err != nil {
			logging.Warnf("Failed to delete remote pod rule with priority %d: %v", rule.Priority, err)
		} else {
			logging.Infof("Successfully deleted remote pod rule with priority %d (%v)", rule.Priority, rule.Dst)
		}
	}

	logging.Infof("IP rules cleanup completed")
	return nil
}

// 获取规则描述
func (tsm *TailscaleService) getRuleDescription(srcIP netip.Addr, dstNet *net.IPNet) string {
	if srcIP.IsValid() {
		return srcIP.String()
	}
	if dstNet != nil {
		return dstNet.String()
	}
	return ""
}

// WaitBackground 等待后台周期协程退出（供停机流程调用，避免进程残留后被 SIGKILL）
func (tsm *TailscaleService) WaitBackground(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		tsm.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		logging.Warnf("Timed out waiting for tailscale background goroutines to exit")
	}
}

// monitorAndMaintainRules 持续监控和维护 IP 规则
func (tsm *TailscaleService) monitorAndMaintainRules() {
	if err := tsm.addIPRuleInHost(); err != nil {
		logging.Warnf("Failed first time to add ip rule in host: %v", err)
	}

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if err := tsm.addIPRuleInHost(); err != nil {
				logging.Warnf("Failed to add ip rule in host: %v", err)
			}
		case <-tsm.ctx.Done():
			return
		}
	}
}

// getTailscaleInfo 获取 Tailscale IP 和节点密钥
// [PUBLIC] getTailscaleInfo 获取 Tailscale 信息
func (tsm *TailscaleService) getTailscaleInfo() (net.IP, string, error) {
	// 获取 Tailscale 状态
	ipnState, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background())
	if err != nil {
		return nil, "", fmt.Errorf("failed to get tailscale status: %v", err)
	}

	// 获取 Tailscale IP
	tailscaleIP, err := tsm.preparer.GetTailscaleClient().GetIP(context.Background())
	if err != nil {
		return nil, "", fmt.Errorf("failed to get tailscale ip: %v", err)
	}
	ip := net.ParseIP(tailscaleIP.String())

	// 获取 Node Key
	var nodeKey string
	if ipnState.Self != nil {
		nodeKey = ipnState.Self.PublicKey.String()
	}

	return ip, nodeKey, nil
}

// [PUBLIC] attemptLogin 尝试自动登录
func (tsm *TailscaleService) attemptLogin() error {
	logging.Infof("Starting automatic login process for node: %s", tsm.hostname)

	// 策略1: 优先尝试使用现有的认证信息（"auto"模式）
	logging.Infof("策略1: 尝试使用现有认证信息（auto模式）")
	if err := tsm.tryLoginWithExistingCredentials(); err == nil {
		logging.Infof("✅ 使用现有认证信息登录成功")
		return nil
	}
	logging.Infof("现有认证信息登录失败，将尝试其他策略")

	// 策略2: 检查是否有有效的 authKey（从 Headscale 获取的）
	tsm.cleanupExpiredAuthKey() // 清理过期的密钥

	if tsm.validateAuthKey() {
		logging.Infof("策略2: 尝试使用存储的认证密钥")
		if err := tsm.tryLoginWithAuthKey(); err == nil {
			logging.Infof("✅ 使用认证密钥登录成功")
			return nil
		}
		logging.Warnf("认证密钥登录失败")
	} else {
		logging.Infof("没有有效的存储认证密钥")
	}

	// 策略3: 从 Headscale 获取新的认证密钥
	logging.Infof("策略3: 从 Headscale 获取新的认证密钥")
	return tsm.refreshAuthKeyFromHeadscale()
}

// tryLoginWithExistingCredentials 尝试使用现有认证信息登录
func (tsm *TailscaleService) tryLoginWithExistingCredentials() error {
	logging.Infof("尝试使用现有认证信息登录")

	// 首先检查当前状态
	status, err := tsm.preparer.GetTailscaleClient().GetStatus(context.Background())
	if err != nil {
		return fmt.Errorf("无法获取当前状态: %v", err)
	}

	logging.Infof("当前状态: %s, 是否有NodeKey: %v", status.BackendState, status.HaveNodeKey)

	// 如果已经有有效的连接，直接返回成功
	if status.BackendState == "Running" && status.Self != nil && len(status.Self.TailscaleIPs) > 0 {
		logging.Infof("✅ 已经处于运行状态且有有效IP: %v", status.Self.TailscaleIPs)
		return nil
	}

	// 如果有NodeKey但未运行，尝试启用运行状态
	if status.HaveNodeKey {
		logging.Infof("检测到现有NodeKey，尝试启用运行状态")

		// 使用 "auto" 模式尝试连接
		err := tsm.preparer.GetTailscaleClient().UpWithOptions(context.Background(), tailscale.ClientOptions{
			AcceptDNS:    tsm.preparer.GetConfig().Tailscale.AcceptDNS,
			AuthKey:      "auto", // 使用已保存的认证信息
			Hostname:     tsm.tailscaleEnv.hostName,
			ControlURL:   tsm.preparer.GetConfig().Tailscale.URL,
			AcceptRoutes: true,
			ShieldsUp:    false,
		})

		if err == nil {
			logging.Infof("✅ 使用auto模式成功启用现有认证")
			return nil
		}

		logging.Debugf("auto模式启用失败: %v", err)
		return err
	}

	// 如果没有现有认证信息，返回错误
	return fmt.Errorf("没有可用的现有认证信息")
}

// tryLoginWithAuthKey 尝试使用认证密钥登录
func (tsm *TailscaleService) tryLoginWithAuthKey() error {
	logging.Infof("尝试使用认证密钥登录")

	// 验证认证密钥是否仍然有效
	if !tsm.validateAuthKey() {
		return fmt.Errorf("认证密钥已过期或无效")
	}

	err := tsm.preparer.GetTailscaleClient().UpWithOptions(context.Background(), tailscale.ClientOptions{
		AcceptDNS:    tsm.preparer.GetConfig().Tailscale.AcceptDNS,
		AuthKey:      tsm.authKey,
		Hostname:     tsm.tailscaleEnv.hostName,
		ControlURL:   tsm.preparer.GetConfig().Tailscale.URL,
		AcceptRoutes: true,
		ShieldsUp:    false,
	})

	if err == nil {
		logging.Infof("✅ 使用认证密钥登录成功")
		return nil
	}

	logging.Debugf("认证密钥登录失败: %v", err)
	return err
}

// refreshAuthKeyFromHeadscale 从 Headscale 获取新的认证密钥
func (tsm *TailscaleService) refreshAuthKeyFromHeadscale() error {
	logging.Infof("从 Headscale 刷新认证密钥")

	// 获取当前节点信息以确定用户
	node, err := tsm.preparer.GetK8sClient().GetCurrentNode()
	if err != nil {
		return fmt.Errorf("无法获取当前节点: %v", err)
	}

	// 从节点标签或注解中获取用户信息，如果没有则使用默认用户
	user := tsm.preparer.GetConfig().Tailscale.User
	if user == "" {
		user = "default" // 默认用户
	}

	// Headscale 要求 tag 必须以 "tag:" 开头
	aclTags := make([]string, 0)
	for _, tag := range tsm.preparer.GetConfig().Tailscale.Tags {
		if !strings.HasPrefix(tag, "tag:") {
			tag = "tag:" + tag
		}
		aclTags = append(aclTags, tag)
	}

	// 添加节点标签，确保格式正确
	if node.Name != "" {
		nodeTag := fmt.Sprintf("tag:node:%s", node.Name)
		aclTags = append(aclTags, nodeTag)
	}

	// 查询用户以获取数值ID (新版 Headscale 预授权密钥需要用户的数值ID，不能使用用户名字符串)
	finalUser := user
	usersResp, err := tsm.preparer.GetHeadscaleClient().Users().List(context.Background(), husers.UserListFilter{Name: user})
	if err == nil {
		for _, u := range usersResp.Users {
			if u.Name == user {
				finalUser = u.ID
				logging.Infof("Found headscale user ID: %s for name: %s", finalUser, user)
				break
			}
		}
	} else {
		logging.Warnf("Failed to query headscale user ID for %s, will fallback to username: %v", user, err)
	}

	logging.Infof("为用户创建预授权密钥: %s (ID: %s), 标签: %v", user, finalUser, aclTags)

	// 创建预授权密钥请求
	preAuthKeyReq := &hpreauth.CreatePreAuthKeyRequest{
		User:       finalUser,
		Reusable:   false, // 一次性使用
		Ephemeral:  false, // 非临时节点
		ACLTags:    aclTags,
		Expiration: time.Now().Add(24 * time.Hour), // 24小时有效期
	}

	// 从 Headscale 创建新的预授权密钥，带重试机制
	var preAuthResp hpreauth.PreAuthKeyResponse
	maxRetries := 3
	for attempt := 1; attempt <= maxRetries; attempt++ {
		var err error
		preAuthResp, err = tsm.preparer.GetHeadscaleClient().PreAuthKeys().Create(context.Background(), *preAuthKeyReq)
		if err == nil {
			break
		}

		if attempt == maxRetries {
			return fmt.Errorf("从 Headscale 创建预授权密钥失败，尝试 %d 次后失败: %v", maxRetries, err)
		}

		logging.Warnf("尝试 %d 失败: %v, 5秒后重试...", attempt, err)
		time.Sleep(5 * time.Second)
	}

	if preAuthResp.PreAuthKey.Key == "" {
		return fmt.Errorf("从 Headscale 接收到空的预授权密钥")
	}

	// 更新本地的 authKey
	tsm.authKey = preAuthResp.PreAuthKey.Key
	tsm.authKeyExpiredTime = preAuthResp.PreAuthKey.Expiration
	logging.Infof("✅ 成功从 Headscale 刷新认证密钥，过期时间: %v", tsm.authKeyExpiredTime)

	// 使用新的认证密钥尝试登录
	return tsm.preparer.GetTailscaleClient().UpWithOptions(context.Background(), tailscale.ClientOptions{
		AuthKey:      tsm.authKey,
		Hostname:     tsm.tailscaleEnv.hostName,
		ControlURL:   tsm.preparer.GetConfig().Tailscale.URL,
		AcceptDNS:    tsm.preparer.GetConfig().Tailscale.AcceptDNS,
		AcceptRoutes: true,
		ShieldsUp:    false,
	})
}

// [PUBLIC] checkLocalPodCIDRApplied 检查本地 Pod CIDR 是否已应用
func (tsm *TailscaleService) checkLocalPodCIDRApplied() error {
	node, err := tsm.preparer.GetK8sClient().GetCurrentNode()
	if err != nil {
		return fmt.Errorf("failed to get current node: %v", err)
	}

	podLocalCIDR, err := tsm.preparer.GetK8sClient().Nodes().GetPodCIDR(node.Name)
	if err != nil {
		return fmt.Errorf("failed to get Pod CIDR for node %s: %w", node.Name, err)
	}
	if podLocalCIDR == "" {
		return fmt.Errorf("no Pod CIDR found for node %s", node.Name)
	}

	// 检查并应用路由
	if err := tsm.ensureTailscaleRoute(podLocalCIDR); err != nil {
		return fmt.Errorf("failed to ensure Tailscale route: %v", err)
	}

	return nil
}

// ensureTailscaleRoute 确保 Tailscale 路由存在（检查并应用）
// [PUBLIC] ensureTailscaleRoute 确保 Tailscale 路由存在
func (tsm *TailscaleService) ensureTailscaleRoute(podLocalCIDR string) error {
	// 获取 Tailscale 客户端
	tailscaleClient := tsm.preparer.GetTailscaleClient()
	if tailscaleClient == nil {
		return fmt.Errorf("tailscale client not available")
	}

	// 获取 Tailscale 偏好设置
	prefs, err := tailscaleClient.GetPrefs(context.Background())
	if err != nil {
		return fmt.Errorf("failed to get Tailscale preferences: %v", err)
	}

	// 检查是否已在通告路由中
	for _, advertiseRoute := range prefs.AdvertiseRoutes {
		if advertiseRoute.String() == podLocalCIDR {
			logging.Debugf("Pod CIDR %s already exists in Tailscale advertised routes", podLocalCIDR)
			return nil
		}
	}

	// 如果不存在，则应用路由
	logging.Infof("Pod CIDR %s not found in Tailscale routes, applying...", podLocalCIDR)
	return tsm.applyTailscaleRoute(podLocalCIDR)
}

// applyTailscaleRoute 在 Tailscale 中应用指定 CIDR 的路由（合并现有路由）
// [PUBLIC] applyTailscaleRoute 应用 Tailscale 路由
func (tsm *TailscaleService) applyTailscaleRoute(podLocalCIDR string) error {
	logging.Infof("Applying Tailscale route for CIDR: %s", podLocalCIDR)

	// 获取 Tailscale 客户端
	tailscaleClient := tsm.preparer.GetTailscaleClient()
	if tailscaleClient == nil {
		return fmt.Errorf("Tailscale client not available")
	}

	// 解析新的 CIDR
	newPrefix, err := netip.ParsePrefix(podLocalCIDR)
	if err != nil {
		return fmt.Errorf("invalid CIDR format %s: %v", podLocalCIDR, err)
	}

	// 获取当前已通告的路由
	prefs, err := tailscaleClient.GetPrefs(context.Background())
	if err != nil {
		return fmt.Errorf("failed to get current preferences: %v", err)
	}

	// 合并现有路由和新路由
	mergedRoutes := make([]netip.Prefix, len(prefs.AdvertiseRoutes)+1)
	copy(mergedRoutes, prefs.AdvertiseRoutes)
	mergedRoutes[len(prefs.AdvertiseRoutes)] = newPrefix

	logging.Infof("Merging routes: existing %d routes + new route %s = total %d routes",
		len(prefs.AdvertiseRoutes), podLocalCIDR, len(mergedRoutes))

	// 应用合并后的路由
	if err := tailscaleClient.AdvertiseRoutes(context.Background(), mergedRoutes...); err != nil {
		return fmt.Errorf("failed to advertise merged routes: %v", err)
	}

	logging.Infof("Successfully applied Tailscale route for CIDR: %s (merged with existing routes)", podLocalCIDR)
	return nil
}

// [PUBLIC] checkHeadscaleRoutes 检查 Headscale 路由状态
func (tsm *TailscaleService) checkHeadscaleRoutes() error {
	// 获取当前节点信息
	node, err := tsm.preparer.GetK8sClient().GetCurrentNode()
	if err != nil {
		return fmt.Errorf("failed to get current node: %w", err)
	}

	podLocalCIDR, err := tsm.preparer.GetK8sClient().Nodes().GetPodCIDR(node.Name)
	if err != nil {
		return fmt.Errorf("failed to get Pod CIDR for node %s: %w", node.Name, err)
	}

	// 检查 Headscale 路由
	routes, err := listHeadscaleRoutes(context.Background(), tsm.preparer.GetHeadscaleClient())
	if err != nil {
		return fmt.Errorf("failed to get headscale routes: %v", err)
	}

	// 查找本地 Pod CIDR 路由
	for _, route := range routes {
		if route.Prefix == podLocalCIDR {
			if !route.Enabled {
				// 启用路由
				if err := enableHeadscaleRoute(context.Background(), tsm.preparer.GetHeadscaleClient(), route.NodeID, route.Prefix); err != nil {
					return fmt.Errorf("failed to enable route %s: %v", route.Prefix, err)
				}
				logging.Infof("Enabled route for local Pod CIDR: %s", podLocalCIDR)
			}
			return nil
		}
	}

	return fmt.Errorf("route for local Pod CIDR not found: %s", podLocalCIDR)
}

// [PUBLIC] manageHeadscaleRoutes 管理 Headscale 路由（合并配置和管理的功能）
func (tsm *TailscaleService) manageHeadscaleRoutes(podLocalCIDR, tailscaleIP string) error {
	logging.Infof("Managing Headscale routes for CIDR: %s, IP: %s", podLocalCIDR, tailscaleIP)

	// 获取所有路由
	routes, err := listHeadscaleRoutes(context.Background(), tsm.preparer.GetHeadscaleClient())
	if err != nil {
		return fmt.Errorf("failed to get routes: %v", err)
	}

	// 只管理本机自己通告的 Pod CIDR 路由，且仅在未启用时才启用。
	// 切勿对其它节点的路由调用 EnableRoute —— Headscale 的路由批准是全局生效的，
	// 那会绕过路由审批、批准整个 tailnet 的所有子网路由，造成路由劫持/冲突，
	// 并在每个 setup 周期对已启用路由重复发起大量多余的云端 API 调用。
	for _, route := range routes {
		if route.Prefix != podLocalCIDR {
			continue
		}
		if route.Enabled {
			logging.Infof("Route %s is already enabled for our node", route.Prefix)
		} else {
			logging.Infof("Enabling route %s for our node", route.Prefix)
			if err := enableHeadscaleRoute(context.Background(), tsm.preparer.GetHeadscaleClient(), route.NodeID, route.Prefix); err != nil {
				logging.Warnf("Failed to enable route %s: %v", route.ID, err)
			}
		}
	}

	return nil
}

// uploadTailscaleInfo 上传 Tailscale 信息到节点注解
// [PUBLIC] uploadTailscaleInfo 上传 Tailscale 信息到 Headscale
func (tsm *TailscaleService) uploadTailscaleInfo(tailscaleIP net.IP, nodeKey string) error {
	node, err := tsm.preparer.GetK8sClient().GetCurrentNode()
	if err != nil {
		return fmt.Errorf("failed to get current node: %v", err)
	}
	podLocalCIDR, err := tsm.preparer.GetK8sClient().Nodes().GetPodCIDR(node.Name)
	if err != nil {
		return fmt.Errorf("failed to get Pod CIDR for node %s: %w", node.Name, err)
	}

	// 使用 k8s 包的注解功能
	annotations := map[string]string{
		constants.HeadcniTailscaleIPAnnotationKey: tailscaleIP.String(),
		constants.HeadcniNodeKeyAnnotationKey:     nodeKey,
		constants.HeadcniPodCIDRAnnotationKey:     podLocalCIDR,
	}

	return tsm.preparer.GetK8sClient().Nodes().UpdateAnnotations(node.Name, annotations)
}

// [PUBLIC] GetState 获取服务状态
func (tsm *TailscaleService) GetState() TailscaleServiceState {
	tsm.stateMu.RLock()
	defer tsm.stateMu.RUnlock()
	return tsm.state
}

// [PUBLIC] GetServiceInfo 获取服务信息
func (tsm *TailscaleService) GetServiceInfo() map[string]interface{} {
	tsm.stateMu.RLock()
	defer tsm.stateMu.RUnlock()

	return map[string]interface{}{
		"state":       string(tsm.state),
		"hostname":    tsm.hostname,
		"serviceName": tsm.serviceName,
		"startTime":   tsm.startTime,
		"lastError":   tsm.lastError,
		"retryCount":  tsm.retryCount,
	}
}

// [PUBLIC] getCurrentNodeID 获取当前节点 ID
func (tsm *TailscaleService) getCurrentNodeID() (string, error) {
	// 获取当前节点的 Tailscale IP
	tailscaleIP, err := tsm.preparer.GetTailscaleClient().GetIP(context.Background())
	if err != nil {
		return "", fmt.Errorf("failed to get tailscale IP: %v", err)
	}

	// 从 Headscale 获取所有节点，找到匹配的节点
	nodes, err := tsm.preparer.GetHeadscaleClient().Nodes().List(context.Background(), hnodes.NodeListFilter{})
	if err != nil {
		return "", fmt.Errorf("failed to list nodes: %v", err)
	}

	for _, node := range nodes.Nodes {
		for _, nodeIP := range node.IPAddresses {
			if nodeIP == tailscaleIP.String() {
				return node.ID, nil
			}
		}
	}

	return "", fmt.Errorf("node with IP %s not found in Headscale", tailscaleIP.String())
}

// [PUBLIC] setupClientRoutePreferences 设置客户端路由偏好
func (tsm *TailscaleService) setupClientRoutePreferences() error {
	logging.Infof("Setting up client route preferences")

	// 设置接受路由
	if err := tsm.preparer.GetTailscaleClient().AcceptRoutes(context.Background()); err != nil {
		return fmt.Errorf("failed to accept routes: %v", err)
	}

	logging.Infof("Client route preferences set successfully")
	return nil
}

// waitForRouteSync 等待路由同步到 Headscale
// [PUBLIC] waitForRouteSync 等待路由同步
func (tsm *TailscaleService) waitForRouteSync(podLocalCIDR string) error {
	// 获取当前节点 ID
	nodeID, err := tsm.getCurrentNodeID()
	if err != nil {
		return fmt.Errorf("failed to get current node ID: %v", err)
	}

	condition := func() (bool, error) {
		// 检查路由是否已同步
		allRoutes, err := listHeadscaleRoutes(context.Background(), tsm.preparer.GetHeadscaleClient())
		if err != nil {
			return false, err
		}

		// 查找我们的路由
		for _, route := range allRoutes {
			if route.Node.ID == nodeID && route.Prefix == podLocalCIDR {
				logging.Infof("Route %s synced to Headscale (Advertised: %v)", podLocalCIDR, route.Advertised)
				return true, nil
			}
		}

		return false, nil
	}

	return tsm.waitForCondition(condition, 75*time.Second, 5*time.Second, 15, fmt.Sprintf("route %s to sync to Headscale", podLocalCIDR))
}

// waitForCondition 通用等待条件函数，消除重复的等待逻辑
func (tsm *TailscaleService) waitForCondition(
	condition func() (bool, error),
	timeout time.Duration,
	interval time.Duration,
	maxRetries int,
	description string,
) error {
	logging.Infof("Waiting for %s...", description)

	timeoutCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for i := 0; i < maxRetries; i++ {
		select {
		case <-timeoutCtx.Done():
			return fmt.Errorf("%s timeout after %d attempts", description, i+1)
		case <-ticker.C:
			ready, err := condition()
			if err != nil {
				logging.Debugf("%s not ready (attempt %d/%d): %v", description, i+1, maxRetries, err)
				continue
			}

			if ready {
				logging.Infof("%s is ready after %d attempts", description, i+1)
				return nil
			}

			logging.Debugf("%s not ready yet (attempt %d/%d)", description, i+1, maxRetries)
		}
	}

	return fmt.Errorf("%s not ready after %d attempts", description, maxRetries)
}

// min 返回两个整数中较小的一个
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// =============================================================================
// Utility Functions
// =============================================================================

// validateAndEnsureDir 验证并确保目录路径有效，如果无效则使用默认路径
func validateAndEnsureDir(path string, defaultPath string) string {
	if path == "" || path == "." || path == "/" {
		logging.Warnf("Invalid directory path: %s, using default: %s", path, defaultPath)
		return defaultPath
	}

	// 检查路径是否包含无效字符
	if strings.Contains(path, "..") || strings.Contains(path, "//") {
		logging.Warnf("Suspicious directory path: %s, using default: %s", path, defaultPath)
		return defaultPath
	}

	return path
}

// =============================================================================
// Tailscale Service Implementation
// =============================================================================

// monitorAuthKeyExpiration 监控认证密钥过期时间，在即将过期时自动刷新
func (tsm *TailscaleService) monitorAuthKeyExpiration(ctx context.Context) {
	ticker := time.NewTicker(1 * time.Hour) // 每小时检查一次
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			tsm.checkAndRefreshAuthKeyIfNeeded()
		}
	}
}

// checkAndRefreshAuthKeyIfNeeded 检查并在需要时刷新认证密钥
func (tsm *TailscaleService) checkAndRefreshAuthKeyIfNeeded() {
	if !tsm.validateAuthKey() {
		return
	}

	// 如果密钥在 2 小时内过期，提前刷新
	expiresIn := time.Until(tsm.authKeyExpiredTime)
	if expiresIn > 0 && expiresIn < 2*time.Hour {
		logging.Infof("Auth key expires in %v, refreshing early", expiresIn)

		// 在后台刷新密钥，避免阻塞主流程
		go func() {
			if err := tsm.refreshAuthKeyFromHeadscale(); err != nil {
				logging.Errorf("Failed to refresh auth key in background: %v", err)
			}
		}()
	}
}
