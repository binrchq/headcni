package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Config 表示 HeadCNI 的完整配置
type Config struct {
	Daemon      DaemonConfig       `yaml:"daemon"`
	Headscale   HeadscaleConfig    `yaml:"headscale"`
	Tailscale   TailscaleConfig    `yaml:"tailscale"`
	Network     NetworkConfig      `yaml:"network"`
	IPAM        IPAMConfig         `yaml:"ipam"`
	DNS         DNSConfig          `yaml:"dns"`
	Monitoring  MonitoringConfig   `yaml:"monitoring"`
	Logging     LoggingConfig      `yaml:"logging"`
	Security    SecurityConfig     `yaml:"security"`
	Performance PerformanceConfig  `yaml:"performance"`
	CNIPlugins  []CNIPluginsConfig `yaml:"cniPlugins"`
	ConfigPath  string             `yaml:"configPath"`
}

// DaemonConfig 基础配置
type DaemonConfig struct {
	LogLevel    string `yaml:"logLevel"`
	HostNetwork bool   `yaml:"hostNetwork"`
}

// HeadscaleConfig HeadScale 配置
type HeadscaleConfig struct {
	URL     string `yaml:"url"`
	AuthKey string `yaml:"authKey"`
	Timeout string `yaml:"timeout"`
	Retries int    `yaml:"retries"`
}

// TailscaleConfig Tailscale 配置
type TailscaleConfig struct {
	Mode          string         `yaml:"mode"`
	URL           string         `yaml:"url"`
	Socket        SocketConfig   `yaml:"socket"`
	MTU           int            `yaml:"mtu"`
	AcceptDNS     bool           `yaml:"acceptDNS"`
	Hostname      HostnameConfig `yaml:"hostname"`
	User          string         `yaml:"user"`
	Tags          []string       `yaml:"tags"`
	InterfaceName string         `yaml:"interfaceName"`
}

// SocketConfig Socket 配置
type SocketConfig struct {
	Path string `yaml:"path"`
	Name string `yaml:"name"`
}

// HostnameConfig 主机名配置
type HostnameConfig struct {
	Prefix string `yaml:"prefix"`
	Type   string `yaml:"type"`
}

// NetworkConfig 网络配置
type NetworkConfig struct {
	PodCIDR             PodCIDRConfig `yaml:"podCIDR"`
	ServiceCIDR         string        `yaml:"serviceCIDR"`
	MTU                 int           `yaml:"mtu"`
	EnableIPv6          bool          `yaml:"enableIPv6"`
	EnableNetworkPolicy bool          `yaml:"enableNetworkPolicy"`
	FirewallBackend     string        `yaml:"firewallBackend"` // 防火墙后端: "iptables" 或 "nftables"
	LeaseConfig         LeaseConfig   `yaml:"lease"`           // 租期配置
}

// PodCIDRConfig Pod CIDR 配置
type PodCIDRConfig struct {
	Base    string `yaml:"base"`
	PerNode string `yaml:"perNode"`
}

// LeaseConfig 租期配置
type LeaseConfig struct {
	TTL             string `yaml:"ttl"`             // 租期过期时间，如 "24h", "12h", "48h"
	RenewalMargin   string `yaml:"renewalMargin"`   // 续期边距，如 "60m", "30m", "120m"
	RenewalInterval string `yaml:"renewalInterval"` // 续期间隔，如 "1m", "30s"
	MaxRetries      int    `yaml:"maxRetries"`      // 最大重试次数
	RetryInterval   string `yaml:"retryInterval"`   // 重试间隔，如 "1m", "30s"
}

// IPAMConfig IPAM 配置
type IPAMConfig struct {
	Type       string         `yaml:"type"`
	Strategy   string         `yaml:"strategy"`
	GCInterval string         `yaml:"gcInterval"`
	Subnets    []SubnetConfig `yaml:"subnets"`
}

// SubnetConfig 子网配置
type SubnetConfig struct {
	Subnet  string `yaml:"subnet"`
	Gateway string `yaml:"gateway"`
}

// DNSConfig DNS 配置
type DNSConfig struct {
	MagicDNS MagicDNSConfig  `yaml:"magicDNS"`
	Custom   CustomDNSConfig `yaml:"custom"`
}

// MagicDNSConfig Magic DNS 配置
type MagicDNSConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Nameservers   []string `yaml:"nameservers"`
	SearchDomains []string `yaml:"searchDomains"`
	Options       []string `yaml:"options"`
}

// CustomDNSConfig 自定义 DNS 配置
type CustomDNSConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Nameservers   []string `yaml:"nameservers"`
	SearchDomains []string `yaml:"searchDomains"`
	Options       []string `yaml:"options"`
}

// MonitoringConfig 监控配置
type MonitoringConfig struct {
	Enabled bool   `yaml:"enabled"`
	Port    int    `yaml:"port"`
	Path    string `yaml:"path"`
}

// CustomMetricsConfig 自定义指标配置
type CustomMetricsConfig struct {
	Enabled bool   `yaml:"enabled"`
	Path    string `yaml:"path"`
}

// LoggingConfig 日志配置
type LoggingConfig struct {
	Level  string        `yaml:"level"`
	Format string        `yaml:"format"`
	Output string        `yaml:"output"`
	File   FileLogConfig `yaml:"file"`
}

// FileLogConfig 文件日志配置
type FileLogConfig struct {
	Enabled    bool   `yaml:"enabled"`
	Path       string `yaml:"path"`
	MaxSize    string `yaml:"maxSize"`
	MaxBackups int    `yaml:"maxBackups"`
	MaxAge     string `yaml:"maxAge"`
}

// SecurityConfig 安全配置
type SecurityConfig struct {
	TLS           TLSConfig           `yaml:"tls"`
	Auth          AuthConfig          `yaml:"auth"`
	NetworkPolicy NetworkPolicyConfig `yaml:"networkPolicy"`
}

// TLSConfig TLS 配置
type TLSConfig struct {
	Enabled  bool   `yaml:"enabled"`
	CertFile string `yaml:"certFile"`
	KeyFile  string `yaml:"keyFile"`
	CAFile   string `yaml:"caFile"`
}

// AuthConfig 认证配置
type AuthConfig struct {
	Enabled bool   `yaml:"enabled"`
	Type    string `yaml:"type"`
	Token   string `yaml:"token"`
}

// NetworkPolicyConfig 网络策略配置
type NetworkPolicyConfig struct {
	Enabled bool     `yaml:"enabled"`
	Ingress []string `yaml:"ingress"`
	Egress  []string `yaml:"egress"`
}

// PerformanceConfig 性能配置
type PerformanceConfig struct {
	ConnectionPool ConnectionPoolConfig `yaml:"connectionPool"`
	Cache          CacheConfig          `yaml:"cache"`
	Concurrency    ConcurrencyConfig    `yaml:"concurrency"`
}

// ConnectionPoolConfig 连接池配置
type ConnectionPoolConfig struct {
	MaxConnections     int    `yaml:"maxConnections"`
	MaxIdleConnections int    `yaml:"maxIdleConnections"`
	ConnectionTimeout  string `yaml:"connectionTimeout"`
	IdleTimeout        string `yaml:"idleTimeout"`
}

// CacheConfig 缓存配置
type CacheConfig struct {
	Enabled bool   `yaml:"enabled"`
	Size    string `yaml:"size"`
	TTL     string `yaml:"ttl"`
}

// ConcurrencyConfig 并发配置
type ConcurrencyConfig struct {
	MaxWorkers int `yaml:"maxWorkers"`
	QueueSize  int `yaml:"queueSize"`
}

// CNIPluginsConfig CNI 插件配置
type CNIPluginsConfig struct {
	Name     string `yaml:"name"`
	Enabled  bool   `yaml:"enabled"`
	Priority int    `yaml:"priority"`
	Config   string `yaml:"config"`
}

// LoadDefaultConfig 加载默认配置
func DefaultConfig() (*Config, error) {
	// 获取当前可执行文件所在目录
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("failed to get executable path: %v", err)
	}

	// 构建默认配置文件路径
	defaultConfigPath := filepath.Join(filepath.Dir(exe), "config", "default.yaml")

	// 尝试加载默认配置文件
	if _, err := os.Stat(defaultConfigPath); err == nil {
		return LoadConfig(defaultConfigPath)
	}

	// 如果默认配置文件不存在，返回内置的默认配置
	return &Config{
		Daemon: DaemonConfig{
			LogLevel:    "info",
			HostNetwork: true,
		},
		Headscale: HeadscaleConfig{
			URL:     "https://hs.binrc.com",
			AuthKey: "",
			Timeout: "30s",
			Retries: 3,
		},
		Tailscale: TailscaleConfig{
			Mode: "daemon",
			URL:  "https://hs.binrc.com",
			Socket: SocketConfig{
				Path: "/var/run/headcni/headcni_tailscale.sock",
				Name: "headcni_tailscale.sock",
			},
			MTU:       1280,
			AcceptDNS: false,
			Hostname: HostnameConfig{
				Prefix: "headcni-pod",
				Type:   "hostname",
			},
			User:          "server",
			Tags:          []string{"tag:control-server", "tag:headcni"},
			InterfaceName: "headcni01",
		},
		Network: NetworkConfig{
			PodCIDR: PodCIDRConfig{
				Base:    "", // 将通过命令行参数或环境变量设置
				PerNode: "/24",
			},
			ServiceCIDR:         "", // 将通过命令行参数或环境变量设置
			MTU:                 1280,
			EnableIPv6:          false,
			EnableNetworkPolicy: true,
			LeaseConfig: LeaseConfig{
				TTL:             "24h", // 默认24小时租期
				RenewalMargin:   "60m", // 默认60分钟续期边距
				RenewalInterval: "1m",  // 默认1分钟续期间隔
				MaxRetries:      3,     // 默认最大重试3次
				RetryInterval:   "1m",  // 默认1分钟重试间隔
			},
		},
		IPAM: IPAMConfig{
			Type:       "host-local",
			Strategy:   "sequential",
			GCInterval: "1h",
			Subnets:    []SubnetConfig{}, // 将根据 podCIDR 动态生成
		},
		DNS: DNSConfig{
			MagicDNS: MagicDNSConfig{
				Enabled: true,
				Nameservers: []string{
					"8.8.8.8",
					"8.8.4.4",
				},
				SearchDomains: []string{
					"cluster.local",
				},
				Options: []string{
					"ndots:5",
					"timeout:2",
				},
			},
			Custom: CustomDNSConfig{
				Enabled:       false,
				Nameservers:   []string{},
				SearchDomains: []string{},
				Options:       []string{},
			},
		},
		Monitoring: MonitoringConfig{
			Enabled: true,
			Port:    8080,
			Path:    "/metrics",
		},
		Logging: LoggingConfig{
			Level:  "info",
			Format: "json",
			Output: "stdout",
			File: FileLogConfig{
				Enabled:    false,
				Path:       "/var/log/headcni/headcni.log",
				MaxSize:    "100MB",
				MaxBackups: 3,
				MaxAge:     "7d",
			},
		},
		Security: SecurityConfig{
			TLS: TLSConfig{
				Enabled:  false,
				CertFile: "",
				KeyFile:  "",
				CAFile:   "",
			},
			Auth: AuthConfig{
				Enabled: false,
				Type:    "token",
				Token:   "",
			},
			NetworkPolicy: NetworkPolicyConfig{
				Enabled: true,
				Ingress: []string{},
				Egress:  []string{},
			},
		},
		Performance: PerformanceConfig{
			ConnectionPool: ConnectionPoolConfig{
				MaxConnections:     100,
				MaxIdleConnections: 10,
				ConnectionTimeout:  "30s",
				IdleTimeout:        "90s",
			},
			Cache: CacheConfig{
				Enabled: true,
				Size:    "100MB",
				TTL:     "1h",
			},
			Concurrency: ConcurrencyConfig{
				MaxWorkers: 10,
				QueueSize:  100,
			},
		},
		CNIPlugins: []CNIPluginsConfig{
			{
				Name:     "portmap",
				Enabled:  true,
				Priority: 1,
				Config:   "{\"type\":\"portmap\",\"capabilities\":{\"portMappings\":true},\"snat\":true}",
			},
		},
	}, nil
}

// Validate 验证配置的有效性
func (c *Config) Validate() error {
	if err := c.Network.LeaseConfig.Validate(); err != nil {
		return fmt.Errorf("lease config validation failed: %w", err)
	}
	return nil
}

// Validate 验证租期配置的有效性
func (lc *LeaseConfig) Validate() error {
	// 验证TTL
	if lc.TTL != "" {
		if _, err := time.ParseDuration(lc.TTL); err != nil {
			return fmt.Errorf("invalid TTL format '%s': %w", lc.TTL, err)
		}
	}

	// 验证续期边距
	if lc.RenewalMargin != "" {
		if _, err := time.ParseDuration(lc.RenewalMargin); err != nil {
			return fmt.Errorf("invalid renewal margin format '%s': %w", lc.RenewalMargin, err)
		}
	}

	// 验证续期间隔
	if lc.RenewalInterval != "" {
		if _, err := time.ParseDuration(lc.RenewalInterval); err != nil {
			return fmt.Errorf("invalid renewal interval format '%s': %w", lc.RenewalInterval, err)
		}
	}

	// 验证重试间隔
	if lc.RetryInterval != "" {
		if _, err := time.ParseDuration(lc.RetryInterval); err != nil {
			return fmt.Errorf("invalid retry interval format '%s': %w", lc.RetryInterval, err)
		}
	}

	// 验证最大重试次数
	if lc.MaxRetries < 0 {
		return fmt.Errorf("max retries must be non-negative, got %d", lc.MaxRetries)
	}

	return nil
}

// GetTTLDuration 获取TTL的持续时间
func (lc *LeaseConfig) GetTTLDuration() time.Duration {
	if lc.TTL == "" {
		return 24 * time.Hour // 默认24小时
	}
	duration, err := time.ParseDuration(lc.TTL)
	if err != nil {
		return 24 * time.Hour // 解析失败时返回默认值
	}
	return duration
}

// GetRenewalMarginDuration 获取续期边距的持续时间
func (lc *LeaseConfig) GetRenewalMarginDuration() time.Duration {
	if lc.RenewalMargin == "" {
		return 60 * time.Minute // 默认60分钟
	}
	duration, err := time.ParseDuration(lc.RenewalMargin)
	if err != nil {
		return 60 * time.Minute // 解析失败时返回默认值
	}
	return duration
}

// GetRenewalIntervalDuration 获取续期间隔的持续时间
func (lc *LeaseConfig) GetRenewalIntervalDuration() time.Duration {
	if lc.RenewalInterval == "" {
		return 1 * time.Minute // 默认1分钟
	}
	duration, err := time.ParseDuration(lc.RenewalInterval)
	if err != nil {
		return 1 * time.Minute // 解析失败时返回默认值
	}
	return duration
}

// GetRetryIntervalDuration 获取重试间隔的持续时间
func (lc *LeaseConfig) GetRetryIntervalDuration() time.Duration {
	if lc.RetryInterval == "" {
		return 1 * time.Minute // 默认1分钟
	}
	duration, err := time.ParseDuration(lc.RetryInterval)
	if err != nil {
		return 1 * time.Minute // 解析失败时返回默认值
	}
	return duration
}

// GetMaxRetries 获取最大重试次数
func (lc *LeaseConfig) GetMaxRetries() int {
	if lc.MaxRetries <= 0 {
		return 3 // 默认3次
	}
	return lc.MaxRetries
}
