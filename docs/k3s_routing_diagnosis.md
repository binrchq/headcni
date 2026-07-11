# K3s + Headcni 双栈路由诊断报告

## 环境配置
- **节点**: cn.guizhou-worker-prod-001c (cnode)
- **CNI**: headcni (host 模式)
- **双栈**: tailscale0 (10.2.0.17) + headcni01 (10.2.178.122)
- **K3s Pod CIDR**: 10.42.x.x, 10.89.0.0/24, 10.90.0.0/24

---

## ✅ 正常工作的场景

### 1. Host 网络流量
| 场景 | 源 | 目标 | 实际路由 | 状态 |
|------|-----|------|----------|------|
| 访问外部互联网 | Host | 8.8.8.8 | 物理网卡 ens5f0 | ✅ |
| 访问 Tailnet 节点 | Host | 10.2.0.1 | headcni01 (table 53) | ✅ |
| 接口 IP 对称性 | 10.2.0.17 | 远程 | tailscale0 (table 52) | ✅ |
| 接口 IP 对称性 | 10.2.178.122 | 远程 | headcni01 (table 53) | ✅ |

### 2. CNI 配置
```json
{
  "cniVersion": "1.0.0",
  "name": "cbr0",
  "plugins": [{"type": "headcni"}]
}
```
✅ headcni 已正确配置为 k3s 的 CNI 插件

---

## ⚠️ 发现的问题

### 问题 1: Pod CIDR 路由测试失败

**测试场景**: 模拟 Pod (10.42.1.10) 访问远程 Pod (10.2.99.109)

```bash
# ip route get 10.2.99.109 from 10.42.1.10
RTNETLINK answers: Network is unreachable
```

**原因分析**:
- Pod CIDR (10.42.x.x) 不是本机实际存在的 IP
- `ip route get from X` 要求 X 必须是本机已配置的源地址
- 这是测试方法的限制，不代表实际 Pod 流量会失败

**实际情况**:
- Pod 在 host 模式下使用宿主机网络命名空间
- Pod 流量会遵循宿主机的路由规则
- 根据 Rule 3270 (`from all lookup 53`)，Pod 流量默认走 table 53 (headcni01)

---

### 问题 2: 特殊 Pod CIDR 路由规则

```
Rule 3151: from all to 10.42.5.0/24 lookup main
```

**分析**:
- `10.42.5.0/24` 在 **table 52** 中存在，但在 **table 53** 中不存在
- 这条规则让发往 `10.42.5.0/24` 的流量查找 main 表
- 如果 main 表中没有对应路由，流量可能无法到达

**潜在风险**:
- 如果 `10.42.5.0/24` 是特定节点的 Pod CIDR，需要确认 main 表中是否有正确的路由
- 可能导致跨节点 Pod 通信失败

---

### 问题 3: 路由表冗余配置

**Table 53 (headcni01):**
```
10.42.1.0/24, 10.42.3.0/24, 10.42.6.0/24, 10.42.7.0/24, 10.42.9.0/24
10.89.0.0/24, 10.90.0.0/24
```

**Table 52 (tailscale0):**
```
10.42.1.0/24, 10.42.3.0/24, 10.42.5.0/24, 10.42.6.0/24, 10.42.7.0/24, 10.42.9.0/24
10.89.0.0/24, 10.90.0.0/24
```

**差异**:
- Table 52 多了 `10.42.5.0/24`
- Table 53 缺少 `10.42.5.0/24`

**问题**:
- 两个表都配置了相同的 Pod CIDR，但指向不同接口
- Rule 3270 让大部分流量走 table 53，但 table 53 缺少某些 CIDR
- 这可能导致部分 Pod 网段不可达

---

## 🔴 严重问题：默认路由策略与文档不符

### 文档设计预期
> **主机自由流量**：主机非 Pod 业务的自由流量默认通过 **tailscale0** 进出。

### 实际配置
```
Rule 3270: from all lookup 53  (优先级高，兜底规则)
Rule 5270: from all lookup 52  (优先级低，永远不会到达)
```

**结果**:
- 所有未匹配前序规则的流量都会查找 table 53 (headcni01)
- table 52 (tailscale0) 的兜底规则永远不会生效
- Host 自由流量实际走的是 **headcni01**，不是 tailscale0

**验证**:
```bash
# Host 访问 Tailnet 节点
10.2.0.1 dev headcni01 table 53 src 10.2.178.122
```
✅ 符合当前规则，但 ❌ 不符合文档设计

---

## 🎯 K3s 场景下的实际影响

### 场景 1: Pod 访问同集群其他节点的 Pod
- **路径**: Pod → headcni01 (table 53) → Tailnet → 远程 headcni01 → 远程 Pod
- **状态**: ✅ 应该正常工作

### 场景 2: Pod 访问 Tailnet 内的 Host
- **路径**: Pod → headcni01 (table 53) → Tailnet → 远程 tailscale0 → 远程 Host
- **状态**: ⚠️ 需要实际测试

### 场景 3: Pod 访问 Service (ClusterIP)
- **依赖**: kube-proxy 或 eBPF 的 iptables/DNAT 规则
- **状态**: ⚠️ 需要验证 iptables 规则是否与路由策略冲突

### 场景 4: 外部访问 Pod (NodePort/LoadBalancer)
- **入向路径**: 外部 → 物理网卡 → iptables DNAT → Pod
- **出向路径**: Pod → headcni01 (table 53) → 外部
- **状态**: ⚠️ 可能存在路径不对称问题

### 场景 5: Pod 访问外部互联网
- **预期**: 应该走物理网卡（非 Tailnet）
- **实际**: 根据 Rule 3270，会先查 table 53
- **问题**: 如果 table 53 中没有默认路由，会导致外网不可达
- **状态**: 🔴 **高风险**

---

## 📝 建议修复方案

### 修复 1: 补全 Table 53 中缺失的 Pod CIDR
```bash
ip route add 10.42.5.0/24 dev headcni01 table 53
```

### 修复 2: 明确 Pod 流量路由策略
如果 Pod 流量应该全部走 headcni01，添加明确规则：
```bash
# 为每个 Pod CIDR 添加源地址匹配规则（优先级高于 3270）
ip rule add from 10.42.1.0/24 lookup 53 priority 3160
ip rule add from 10.42.3.0/24 lookup 53 priority 3161
# ... 其他 Pod CIDR
```

### 修复 3: 确保外网访问
在 table 53 中添加默认路由：
```bash
ip route add default via 192.168.6.1 dev ens5f0 table 53
```
**或者**，为外网流量添加例外规则（优先级高于 3270）：
```bash
ip rule add to 0.0.0.0/0 lookup main priority 3200
```

### 修复 4: 实现文档设计（可选）
如果需要 Host 自由流量走 tailscale0：
```bash
# 删除或降低 Rule 3270 的优先级
ip rule del priority 3270
ip rule add from all lookup 53 priority 6270  # 放到 Rule 5270 之后
```

---

## 🧪 需要进一步测试的场景

1. **实际 Pod 网络测试**:
   ```bash
   # 在 Pod 内执行
   curl http://10.2.99.109:8080  # 访问远程 Pod
   curl http://baidu.com         # 访问外网
   ```

2. **Service 访问测试**:
   ```bash
   # Pod 访问 ClusterIP Service
   curl http://kubernetes.default.svc.cluster.local
   ```

3. **跨节点 Pod 通信测试**:
   ```bash
   # 从本节点 Pod ping 其他节点的 Pod
   ```

4. **检查 iptables 规则**:
   ```bash
   iptables-save | grep -E "(KUBE|CNI|TAILSCALE)"
   ```

---

## 结论

| 方面 | 状态 | 说明 |
|------|------|------|
| 接口 IP 对称性 | ✅ 正常 | 10.2.0.17 和 10.2.178.122 路由规则生效 |
| Host Tailnet 访问 | ✅ 正常 | 走 headcni01，符合当前规则 |
| Pod CIDR 路由表 | ⚠️ 不完整 | Table 53 缺少 10.42.5.0/24 |
| 默认路由策略 | ❌ 与文档不符 | 所有流量默认走 headcni01，不是 tailscale0 |
| Pod 外网访问 | 🔴 高风险 | 可能因 table 53 无默认路由而失败 |
| 实际 Pod 流量 | ⚠️ 待测试 | 需要在真实 Pod 中验证 |

**总体评估**: 配置在 Tailnet 内部通信场景下基本可用，但在 Pod 外网访问和文档一致性方面存在问题，需要进一步测试和修复。
