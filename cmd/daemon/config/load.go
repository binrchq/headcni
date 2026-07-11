package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// LoadConfigWithPriority loads configuration with priority order
// Priority: command line args > environment variables > config file > default constants
func LoadConfigWithPriority(cmd *cobra.Command) (*Config, error) {
	// 1. 从内置默认配置起（最低优先级）。之前这里用空 &Config{}，导致 DefaultConfig()
	//    里的默认值（Headscale.Retries=3、Tailscale.InterfaceName=headcni01、CNIPlugins 等）
	//    完全不生效。
	cfg, err := DefaultConfig()
	if err != nil {
		return nil, errors.Wrap(err, "failed to build default config")
	}

	// 2. 用配置文件覆盖默认值（中优先级）。直接把文件 YAML 叠加到已含默认值的结构上：
	//    yaml.Unmarshal 只覆盖文件中出现的字段，缺省字段保留默认值。这取代了之前只拷贝
	//    部分字段、会静默丢弃 Retries/Timeout/InterfaceName/CNIPlugins 等的 mergeConfig。
	configFile, _ := cmd.Flags().GetString("config")
	cfg.ConfigPath = configFile
	if configFile != "" {
		data, rerr := os.ReadFile(configFile)
		if rerr != nil {
			return nil, errors.Wrapf(rerr, "failed to read config file %s", configFile)
		}
		if uerr := yaml.Unmarshal(data, cfg); uerr != nil {
			return nil, errors.Wrapf(uerr, "failed to parse config file %s", configFile)
		}
	}

	// 3. Apply environment variable overrides (high priority - container deployment)
	applyEnvironmentOverrides(cfg)

	// 4. Apply command line argument overrides (highest priority - debug/temporary)
	applyCommandLineOverrides(cfg, cmd)

	// 5. 校验配置（之前 Validate 从未被调用）
	if verr := cfg.Validate(); verr != nil {
		return nil, errors.Wrap(verr, "config validation failed")
	}

	return cfg, nil
}

// LoadConfig 从文件加载配置
func LoadConfig(configPath string) (*Config, error) {
	// 如果配置文件路径为空，使用默认配置
	if configPath == "" {
		return DefaultConfig()
	}

	// 读取配置文件
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %s: %v", configPath, err)
	}

	// 解析 YAML
	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file %s: %v", configPath, err)
	}

	return &config, nil
}

// applyEnvironmentOverrides applies environment variable overrides to configuration
func applyEnvironmentOverrides(cfg *Config) {
	// HeadScale configuration
	if url := os.Getenv("HEADSCALE_URL"); url != "" {
		cfg.Headscale.URL = url
	}
	if authKey := os.Getenv("HEADSCALE_AUTH_KEY"); authKey != "" {
		cfg.Headscale.AuthKey = authKey
	}

	// Tailscale core configuration
	if mode := os.Getenv("TAILSCALE_MODE"); mode != "" {
		cfg.Tailscale.Mode = mode
	}
	if url := os.Getenv("TAILSCALE_URL"); url != "" {
		cfg.Tailscale.URL = url
	}
	if socket := os.Getenv("TAILSCALE_SOCKET_PATH"); socket != "" {
		cfg.Tailscale.Socket.Path = socket
	}
	if mtuStr := os.Getenv("TAILSCALE_MTU"); mtuStr != "" {
		if mtu, err := strconv.Atoi(mtuStr); err == nil {
			cfg.Tailscale.MTU = mtu
		}
	}
	if user := os.Getenv("TAILSCALE_USER"); user != "" {
		cfg.Tailscale.User = user
	}
	if tags := os.Getenv("TAILSCALE_TAGS"); tags != "" {
		cfg.Tailscale.Tags = strings.Split(tags, ",")
	}
	if mtuStr := os.Getenv("TS_DEBUG_MTU"); mtuStr != "" {
		if mtu, err := strconv.Atoi(mtuStr); err == nil {
			cfg.Tailscale.MTU = mtu
		}
	}

	// Network core configuration
	if podCIDR := os.Getenv("POD_CIDR"); podCIDR != "" {
		cfg.Network.PodCIDR.Base = podCIDR
	}
	if serviceCIDR := os.Getenv("SERVICE_CIDR"); serviceCIDR != "" {
		cfg.Network.ServiceCIDR = serviceCIDR
	}

	// Monitoring configuration
	if monitoringEnabled := os.Getenv("MONITORING_ENABLED"); monitoringEnabled != "" {
		if enabled, err := strconv.ParseBool(monitoringEnabled); err == nil {
			cfg.Monitoring.Enabled = enabled
		}
	}
	if metricsPortStr := os.Getenv("METRICS_PORT"); metricsPortStr != "" {
		if port, err := strconv.Atoi(metricsPortStr); err == nil {
			cfg.Monitoring.Port = port
		}
	}

	// Logging configuration
	if logLevel := os.Getenv("LOG_LEVEL"); logLevel != "" {
		cfg.Daemon.LogLevel = logLevel
	}
}

// applyCommandLineOverrides applies command line argument overrides to configuration
func applyCommandLineOverrides(cfg *Config, cmd *cobra.Command) {
	// Core configuration parameters
	if tailscaleURL, _ := cmd.Flags().GetString("tailscale-url"); tailscaleURL != "" {
		cfg.Tailscale.URL = tailscaleURL
	}
	if podCIDR, _ := cmd.Flags().GetString("pod-cidr"); podCIDR != "" {
		cfg.Network.PodCIDR.Base = podCIDR
	}
	if serviceCIDR, _ := cmd.Flags().GetString("service-cidr"); serviceCIDR != "" {
		cfg.Network.ServiceCIDR = serviceCIDR
	}
	if logLevel, _ := cmd.Flags().GetString("log-level"); logLevel != "" {
		cfg.Daemon.LogLevel = logLevel
	}

	// Monitoring parameters
	if monitoringEnabled, _ := cmd.Flags().GetBool("monitoring-enabled"); monitoringEnabled {
		cfg.Monitoring.Enabled = monitoringEnabled
	}
	if metricsPort, _ := cmd.Flags().GetInt("metrics-port"); metricsPort > 0 {
		cfg.Monitoring.Port = metricsPort
	}
	if metricsPath, _ := cmd.Flags().GetString("metrics-path"); metricsPath != "" {
		cfg.Monitoring.Path = metricsPath
	}

	// Advanced parameters
	if headscaleURL, _ := cmd.Flags().GetString("headscale-url"); headscaleURL != "" {
		cfg.Headscale.URL = headscaleURL
	}
	if headscaleAuthKey, _ := cmd.Flags().GetString("headscale-auth-key"); headscaleAuthKey != "" {
		cfg.Headscale.AuthKey = headscaleAuthKey
	}
	if tailscaleMode, _ := cmd.Flags().GetString("tailscale-mode"); tailscaleMode != "" {
		cfg.Tailscale.Mode = tailscaleMode
	}
	if tailscaleUser, _ := cmd.Flags().GetString("tailscale-user"); tailscaleUser != "" {
		cfg.Tailscale.User = tailscaleUser
	}
	if tailscaleTags, _ := cmd.Flags().GetString("tailscale-tags"); tailscaleTags != "" {
		cfg.Tailscale.Tags = strings.Split(tailscaleTags, ",")
	}
	if enableIPv6, _ := cmd.Flags().GetBool("enable-ipv6"); enableIPv6 {
		cfg.Network.EnableIPv6 = enableIPv6
	}
	if enableNetworkPolicy, _ := cmd.Flags().GetBool("enable-network-policy"); enableNetworkPolicy {
		cfg.Network.EnableNetworkPolicy = enableNetworkPolicy
	}
	if magicDNSEnabled, _ := cmd.Flags().GetBool("magic-dns-enabled"); magicDNSEnabled {
		cfg.DNS.MagicDNS.Enabled = magicDNSEnabled
	}
}
