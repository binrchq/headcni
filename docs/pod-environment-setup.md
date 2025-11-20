# HeadCNI Pod 环境部署指南

## 概述

HeadCNI 在 Pod 环境中运行时，由于权限限制，可能无法直接修改 iptables 规则。本文档说明如何在 Pod 环境中正确部署和配置 HeadCNI。

## Pod 环境限制

### 权限限制
- Pod 默认运行在受限的安全上下文中
- 无法直接修改宿主机的 iptables 规则
- 网络命名空间隔离

### 检测机制
HeadCNI 会自动检测是否在 Pod 环境中运行：
- 检查 `KUBERNETES_SERVICE_HOST` 环境变量
- 检查 `/.dockerenv` 文件
- 检查 `/proc/1/cgroup` 中的容器标识

## 部署方案

### 方案 1：DaemonSet 部署（推荐）

使用 DaemonSet 在每个节点上运行 HeadCNI，并给予必要的权限：

```yaml
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: headcni
  namespace: kube-system
spec:
  selector:
    matchLabels:
      name: headcni
  template:
    metadata:
      labels:
        name: headcni
    spec:
      hostNetwork: true
      hostPID: true
      containers:
      - name: headcni
        image: binrc/headcni:latest
        securityContext:
          privileged: true
        volumeMounts:
        - name: cni-bin
          mountPath: /opt/cni/bin
        - name: cni-conf
          mountPath: /etc/cni/net.d
        - name: host-var-lib
          mountPath: /var/lib/headcni
        - name: host-var-run
          mountPath: /var/run/headcni
      volumes:
      - name: cni-bin
        hostPath:
          path: /opt/cni/bin
      - name: cni-conf
        hostPath:
          path: /etc/cni/net.d
      - name: host-var-lib
        hostPath:
          path: /var/lib/headcni
      - name: host-var-run
        hostPath:
          path: /var/run/headcni
```

### 方案 2：手动 iptables 规则

如果无法使用特权模式，可以手动在宿主机上设置 iptables 规则：

```bash
# 在宿主机上执行
sudo iptables -t nat -A POSTROUTING -s 10.244.1.0/24 ! -d 10.244.0.0/16 -j MASQUERADE
```

### 方案 3：Init Container

使用 Init Container 在 Pod 启动前设置 iptables 规则：

```yaml
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: headcni
spec:
  template:
    spec:
      initContainers:
      - name: setup-iptables
        image: alpine:latest
        securityContext:
          privileged: true
        command:
        - sh
        - -c
        - |
          apk add --no-cache iptables
          iptables -t nat -A POSTROUTING -s 10.244.1.0/24 ! -d 10.244.0.0/16 -j MASQUERADE
      containers:
      - name: headcni
        image: binrc/headcni:latest
        # ... 其他配置
```

## 配置选项

### 环境变量

```yaml
env:
- name: HEADCNI_SKIP_IPTABLES
  value: "true"  # 跳过 iptables 设置
- name: HEADCNI_POD_CIDR
  value: "10.244.1.0/24"  # Pod CIDR
- name: HEADCNI_CLUSTER_CIDR
  value: "10.244.0.0/16"  # 集群 CIDR
```

### 配置文件

```yaml
network:
  serviceCIDR: "10.244.0.0/16"
  podCIDR: "10.244.1.0/24"
  skipIPTables: true  # 跳过 iptables 设置
```

## 故障排除

### 检查日志

```bash
# 查看 HeadCNI 日志
kubectl logs -n kube-system daemonset/headcni

# 查看 iptables 规则
sudo iptables -t nat -L POSTROUTING -n -v
```

### 常见问题

1. **权限不足**
   ```
   Error: failed to initialize IPv4 iptables: permission denied
   ```
   **解决**: 使用特权模式或手动设置 iptables 规则

2. **网络命名空间问题**
   ```
   Error: failed to setup iptables rules
   ```
   **解决**: 使用 `hostNetwork: true` 或 Init Container

3. **规则已存在**
   ```
   MASQUERADE rule already exists
   ```
   **解决**: 这是正常情况，不会重复添加

## 最佳实践

1. **使用 DaemonSet**: 确保每个节点都有 HeadCNI 实例
2. **特权模式**: 给予必要的权限进行网络配置
3. **主机网络**: 使用 `hostNetwork: true` 避免网络隔离
4. **监控日志**: 定期检查 HeadCNI 的运行状态
5. **备份规则**: 在修改前备份现有的 iptables 规则

## 安全考虑

- 特权模式会降低安全性
- 考虑使用 NetworkPolicy 限制网络访问
- 定期审计 iptables 规则
- 使用 RBAC 控制访问权限