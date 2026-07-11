# Traefik LoadBalancer 跨节点访问流量分析

## 环境信息

### 集群拓扑
- **当前节点**: cn-guizhou-worker-prod-001c (10.42.5.0/24)
- **其他节点**:
  - cn-guizhou-worker-gpu-001 (10.42.9.0/24)
  - cn-chengdu-master-prod-001 (10.42.3.0/24)
  - cn-guizhou-worker-001a (10.42.7.0/24)
  - cn-guizhou-worker-001d (10.42.6.0/24)
  - cn-quanzhou-worker-prod-001 (10.42.1.0/24)

### Traefik 部署
```
svclb-traefik Pod (每节点一个)：
- 10.42.5.213 @ cn-guizhou-worker-prod-001c
- 10.42.9.175 @ cn-guizhou-worker-gpu-001
- 10.42.3.230 @ cn-chengdu-master-prod-001
- 10.42.7.56 @ cn-guizhou-worker-001a
- 10.42.6.139 @ cn-guizhou-worker-001d
- 10.42.1.109 @ cn-quanzhou-worker-prod-001

traefik Pod (分布在各节点)：
- 10.42.5.225 @ cn-guizhou-worker-prod-001c
- 10.42.9.246 @ cn-guizhou-worker-gpu-001
- 10.42.7.5 @ cn-guizhou-worker-001a
- 10.42.1.145 @ cn-quanzhou-worker-prod-001
- 10.42.3.228 @ cn-chengdu-master-prod-001
```

---

## 场景 1: 同节点访问（正常）

### 流量路径
```
外部客户端
  ↓ (访问节点 IP:80)
cn-guizhou-worker-prod-001c:80 (svclb 监听)
  ↓ (转发到本地 traefik Pod)
10.42.5.225 (traefik Pod - 本地)
  ↓ (响应)
svclb → 客户端
```

**路由行为**:
- 源: 10.42.5.213 (svclb Pod)
- 目标: 10.42.5.225 (本地 traefik Pod)
- 匹配 Rule 3151: `to 10.42.5.0/24 lookup main`
- ✅ 本地转发，无需经过 Tailnet

---

## 场景 2: 跨节点访问（关键场景）

### 用户提到的方式："lb 互相访问时使用 tailscale_ip:port"

#### 方式 A: svclb → 远程节点的 traefik Pod IP

```
cn-guizhou-worker-prod-001c 上的 svclb (10.42.5.213)
  ↓ (转发到远程 traefik Pod IP)
10.42.9.246 @ cn-guizhou-worker-gpu-001
```

**请求路径**:
```
源: 10.42.5.213 (本地)
目标: 10.42.9.246 (远程)
→ 匹配 Rule 3270: from all lookup 53
→ 查找 table 53: 10.42.9.0/24 dev headcni01
→ 出接口: headcni01
→ 源 IP 变为: 10.2.178.122 (SNAT)
→ 通过 Tailnet 到达远程节点
→ 远程节点 headcni01 接收
→ 解封装到 10.42.9.246
```

**响应路径**:
```
源: 10.42.9.246 (远程 Pod)
目标: 10.2.178.122 (请求的源 IP，经过 SNAT)
→ 远程节点匹配 Rule 3270: from all lookup 53
→ 查找 table 53: 10.2.178.122 在远程节点的 table 53 中
→ 走 headcni01 通过 Tailnet 返回
→ 到达本节点 headcni01 (10.2.178.122)
→ SNAT 反向转换
→ 最终到达 10.42.5.213 (svclb Pod)
```

**验证结果**:
```bash
# 从 cn-guizhou-worker-prod-001c 访问远程 Pod
ip route get 10.42.9.175
# 结果: 10.42.9.175 dev headcni01 table 53 src 10.2.178.122
```

✅ **这种方式应该正常工作**

---

#### 方式 B: svclb → 远程节点的 Tailscale IP:port

如果 svclb 配置为直接访问远程节点的 Tailscale 接口 IP（如 10.2.0.17 或 10.2.178.122），而不是 Pod IP：

```
cn-guizhou-worker-prod-001c 上的 svclb
  ↓ (访问远程节点 headcni IP:port)
10.2.178.122:80 @ cn-guizhou-worker-gpu-001
```

**请求路径**:
```
源: 本地 (可能是 10.2.178.122 或 Host IP)
目标: 10.2.178.122 @ 远程节点
→ 匹配 Rule 3270: from all lookup 53
→ 查找 table 53: 找到目标节点的 headcni IP 路由
→ 走 headcni01 通过 Tailnet
→ 到达远程节点物理网卡
→ 匹配远程节点 Rule 3155: to 10.2.178.122 lookup main
→ 本地接收（lo 接口）
→ 监听在 10.2.178.122:80 的服务处理
```

**问题分析**:
- 如果 traefik Pod 监听在 Pod IP 上，而不是 headcni IP 上，连接会失败
- 从测试结果看，svclb 监听在 `0.0.0.0:80`，这意味着监听所有接口
- 但 traefik Pod 通常监听在 Pod IP 上，不会监听在 headcni01 IP 上

⚠️ **这种方式可能有问题**

---

## 潜在问题分析

### 问题 1: SNAT 导致源 IP 丢失

**现象**:
```
跨节点访问时，源 IP 从 Pod IP (10.42.5.213) 变为 headcni01 IP (10.2.178.122)
```

**影响**:
- 后端 traefik Pod 看到的客户端 IP 是 10.2.178.122，而不是真实的 svclb Pod IP
- 如果需要基于源 IP 的策略（如限流、ACL），会失效
- 连接跟踪可能受影响

**原因**:
- 流量经过 headcni01 时，Tailscale 进行了 SNAT
- 这是 Tailscale 的默认行为，确保返回流量能正确路由

**解决方案**:
- 如果需要保留源 IP，可能需要在 Tailscale 配置中启用源地址保留
- 或者使用 Kubernetes Service 的 `externalTrafficPolicy: Local`

---

### 问题 2: 监听地址配置

**检查结果**:
```
svclb (envoy) 监听: 0.0.0.0:80 (所有接口)
```

**分析**:
- ✅ 监听在 0.0.0.0 意味着可以接受任何接口的连接
- ✅ 包括 headcni01 IP、tailscale0 IP、Pod IP、物理网卡 IP

**但需要确认**:
- traefik Pod 是否也监听在 0.0.0.0 或 Pod IP？
- 如果只监听在 Pod IP，则跨节点访问必须使用 Pod IP，不能用 Tailscale 接口 IP

---

### 问题 3: 返回流量路由对称性

**请求路径**: Pod IP → headcni01 (SNAT to 10.2.178.122) → Tailnet → 远程 Pod

**响应路径**: 远程 Pod → headcni01 → Tailnet → 本地 headcni01 → SNAT 反向 → Pod IP

**验证对称性**:
- ✅ 去向和回向都走 headcni01
- ✅ SNAT 使用连接跟踪（conntrack），应该能正确反向转换
- ✅ Rule 3153 确保来自 10.2.178.122 的响应走 table 53

**潜在风险**:
- 如果 conntrack 表满或超时，SNAT 反向转换可能失败
- 长连接可能受到 Tailscale 连接超时的影响

---

### 问题 4: 多路径冲突

**当前配置**:
- Table 52 (tailscale0) 和 Table 53 (headcni01) 都有相同的路由条目
- Rule 3270 让所有流量默认走 table 53
- Rule 5270 的 table 52 实际上不会被使用（除非明确匹配 Rule 5210/5230）

**问题**:
- 如果 Pod 流量因某些原因匹配了 fwmark 0x80000，会走 tailscale0 而不是 headcni01
- 这会破坏对称性（去向走 tailscale0，回向走 headcni01）

**检查 fwmark**:
```bash
# 需要检查是否有进程或 iptables 规则设置了 fwmark
iptables -t mangle -L -n -v | grep 0x80000
```

---

## 实际测试建议

### 测试 1: 跨节点 Pod 连通性

```bash
# 在 cn-guizhou-worker-prod-001c 上
# 进入 svclb Pod
kubectl exec -it svclb-traefik-8aa90ef7-9lm89 -n kube-system -- sh

# 测试访问远程 Pod
curl http://10.42.9.246:80  # 远程 traefik Pod
```

### 测试 2: 检查实际监听地址

```bash
# 在 traefik Pod 内
netstat -tlnp | grep :80
# 或
ss -tlnp | grep :80
```

### 测试 3: 抓包验证流量路径

```bash
# 在 cn-guizhou-worker-prod-001c 上
# 抓取 headcni01 接口的流量
tcpdump -i headcni01 -nn port 80

# 然后执行跨节点访问
# 观察是否有流量通过 headcni01
```

### 测试 4: 检查 conntrack 状态

```bash
# 查看连接跟踪表
conntrack -L | grep 10.42.9.246

# 或者查看统计信息
cat /proc/sys/net/netfilter/nf_conntrack_count
cat /proc/sys/net/netfilter/nf_conntrack_max
```

---

## 结论

### ✅ 应该正常工作的情况

1. **svclb 使用 Pod IP 访问远程 traefik Pod**:
   - 流量走 headcni01 → Tailnet → 远程 headcni01
   - SNAT 和连接跟踪确保双向通信
   - 对称性由路由规则保证

2. **本地 Pod 访问本地 Pod**:
   - 直接本地转发，无需经过 Tailnet

### ⚠️ 可能有问题的情况

1. **如果直接使用 Tailscale 接口 IP (10.2.178.122) 而不是 Pod IP**:
   - 需要确认 traefik 是否监听在该 IP 上
   - 可能导致连接失败

2. **源 IP 保留问题**:
   - 跨节点访问时源 IP 会变为 headcni01 IP
   - 如果业务依赖真实源 IP，需要额外配置

3. **fwmark 冲突**:
   - 需要确认没有意外的 fwmark 规则导致流量走错路径

### 建议

1. **明确 svclb 的后端配置**:
   - 确认是使用 Pod IP 还是节点 Tailscale IP
   - 推荐使用 Pod IP，更符合 Kubernetes 原生行为

2. **监控连接跟踪表**:
   - 确保 nf_conntrack_max 足够大
   - 监控 conntrack 表的使用率

3. **启用详细日志**:
   - 在 traefik 中启用访问日志，查看实际源 IP
   - 在 svclb 中启用调试日志

4. **考虑 externalTrafficPolicy**:
   - 如果需要保留源 IP，设置 `externalTrafficPolicy: Local`
   - 但这会改变流量分发行为

---

## 快速验证命令

```bash
# 1. 检查当前节点的 Pod IP 访问远程节点的路由
ssh cnode "ip route get 10.42.9.246"

# 2. 检查 svclb 的监听配置
ssh cnode "netstat -tlnp | grep envoy"

# 3. 检查 traefik Pod 的监听配置
ssh cnode "kubectl exec -n kube-system traefik-fb848b6dd-5sx8r -- netstat -tln | grep :80"

# 4. 实际测试跨节点连通性
ssh cnode "kubectl exec -n kube-system svclb-traefik-8aa90ef7-9lm89 -- curl -I http://10.42.9.246:80 -m 5"
```
