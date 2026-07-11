# Tailscale IP 不通问题诊断与修复

## 问题现象

从节点 cn-guizhou-worker-001b 访问远程节点的服务：

```bash
# 访问 headcni01 IP：✅ 通
curl -k https://10.2.138.247:10250/healthz
→ Unauthorized (连接成功，认证失败)

# 访问 tailscale0 IP：❌ 不通
curl -k https://10.2.139.178:10250/healthz
→ 超时/卡住
```

**关键发现**：这两个 IP 应该在同一台远程机器上（一个是 headcni01 IP，一个是 tailscale0 IP），但连通性完全不同！

---

## 问题根因分析

### 1. 发送端路由（正常）

从 cn-guizhou-worker-001b (001c) 发送：

```bash
# 两个 IP 的路由查找结果完全相同
ip route get 10.2.138.247
→ 10.2.138.247 dev headcni01 table 53 src 10.2.178.122

ip route get 10.2.139.178
→ 10.2.139.178 dev headcni01 table 53 src 10.2.178.122
```

✅ **发送端没有问题**：
- 两个目标 IP 都在 table 53 中有路由
- 都通过 headcni01 发送
- 源 IP 都是 10.2.178.122

---

### 2. 接收端路由（问题所在）⚠️

**关键发现**：cnode (001c) 只有这两条入向规则：

```bash
ip rule list | grep "to 10.2"
3154: from all to 10.2.0.17 lookup main       # tailscale0 IP
3155: from all to 10.2.178.122 lookup main    # headcni01 IP
```

**问题**：
- 这两条规则只覆盖了**本节点 (cnode)** 的接口 IP
- **没有覆盖远程节点的接口 IP**

### 远程节点接收流量的路由逻辑

假设远程节点是 node-X：
- node-X 的 headcni01 IP: 10.2.138.247
- node-X 的 tailscale0 IP: 10.2.139.178

#### 场景 A: 发往 10.2.138.247 (headcni01 IP) ✅

```
1. 流量从 Tailnet 到达 node-X 的物理网卡
2. 解封装后，目标 IP = 10.2.138.247
3. 匹配 node-X 的路由规则：
   Rule 3155: from all to 10.2.138.247 lookup main
4. 查找 main 表，找到 local 路由：
   local 10.2.138.247 dev lo
5. 流量被本地接收
6. kubelet 监听在 :::10250 (所有接口)
7. ✅ 连接成功
```

#### 场景 B: 发往 10.2.139.178 (tailscale0 IP) ❌

```
1. 流量从 Tailnet 到达 node-X 的物理网卡
2. 解封装后，目标 IP = 10.2.139.178
3. 尝试匹配 node-X 的路由规则：
   Rule 3154: from all to 10.2.0.17 lookup main  ❌ 不匹配 (这是 cnode 的 IP)
   Rule 3155: from all to 10.2.178.122 lookup main  ❌ 不匹配 (这是 cnode 的 IP)
4. 继续向下匹配：
   Rule 3270: from all lookup 53
5. 查找 table 53，找到：
   10.2.139.178 dev headcni01  ⚠️ 这条路由指向 headcni01 接口
6. 系统尝试将流量发往 headcni01 接口（而不是本地接收）
7. ❌ 流量被错误路由，连接失败
```

**核心问题**：
- 远程节点缺少 `to 10.2.139.178 lookup main` 的规则
- 导致流量无法被正确识别为本地流量
- 被 Rule 3270 匹配后，查找 table 53，找到的是"通过 headcni01 发送"的路由，而不是"本地接收"

---

## 验证问题

### 检查每个节点的入向规则

```bash
# 在任意节点上
ip rule list | grep "to 10.2"

# 应该看到两条规则：
# - to <本节点 tailscale0 IP> lookup main
# - to <本节点 headcni01 IP> lookup main
```

**预期**：
```
# 例如在 node-X 上 (10.2.138.247 / 10.2.139.178)
3154: from all to 10.2.139.178 lookup main   # 本节点 tailscale0 IP
3155: from all to 10.2.138.247 lookup main   # 本节点 headcni01 IP
```

**实际（问题）**：
```
# 如果远程节点只有其他节点的 IP 规则，或者规则缺失
3154: from all to 10.2.0.17 lookup main      # 这是 cnode 的 IP！
3155: from all to 10.2.178.122 lookup main   # 这是 cnode 的 IP！
```

---

## 修复方案

### 方案 1: 为每个节点添加正确的入向规则

**在每个节点上执行**：

```bash
# 获取本节点的接口 IP
TAILSCALE_IP=$(ip addr show tailscale0 | grep "inet " | awk '{print $2}' | cut -d'/' -f1)
HEADCNI_IP=$(ip addr show headcni01 | grep "inet " | awk '{print $2}' | cut -d'/' -f1)

# 删除可能存在的旧规则（如果不是本节点的 IP）
ip rule del to $TAILSCALE_IP lookup main 2>/dev/null
ip rule del to $HEADCNI_IP lookup main 2>/dev/null

# 添加本节点的入向规则
ip rule add to $TAILSCALE_IP lookup main priority 3154
ip rule add to $HEADCNI_IP lookup main priority 3155

# 验证
ip rule list | grep "to 10.2"
```

**持久化**（防止重启后失效）：

```bash
# 添加到启动脚本或网络配置文件
# 具体方式取决于你的系统配置管理方式（systemd, k3s manifests, 等）
```

---

### 方案 2: 修改 headcni CNI 插件逻辑

如果 headcni 是自定义 CNI 插件，可以在插件初始化时自动添加入向规则：

```go
// 伪代码示例
func setupRoutingRules(tailscaleIP, headcniIP string) error {
    // 添加入向规则
    rules := []string{
        fmt.Sprintf("ip rule add to %s lookup main priority 3154", tailscaleIP),
        fmt.Sprintf("ip rule add to %s lookup main priority 3155", headcniIP),
    }
    
    for _, rule := range rules {
        if err := exec.Command("sh", "-c", rule).Run(); err != nil {
            return err
        }
    }
    return nil
}
```

---

### 方案 3: 使用更高优先级的通用规则（不推荐）

为所有 Tailscale 分配的 IP 范围添加入向规则：

```bash
# 如果 Tailscale IP 都在 10.2.0.0/16 范围内
ip rule add to 10.2.0.0/16 lookup main priority 3100

# 问题：这会让所有 10.2.x.x 的流量都先查 main 表
# 可能影响其他路由逻辑
```

---

## 验证修复效果

### 1. 在远程节点上检查规则

```bash
# SSH 到 10.2.138.247/10.2.139.178 所在的节点
ssh node-X

# 检查规则
ip rule list | grep "to 10.2"

# 应该看到本节点的 IP
# 3154: from all to 10.2.139.178 lookup main
# 3155: from all to 10.2.138.247 lookup main
```

### 2. 测试连通性

```bash
# 从 001b 节点测试
curl -k https://10.2.138.247:10250/healthz -m 5
curl -k https://10.2.139.178:10250/healthz -m 5

# 两者都应该返回 Unauthorized 或正常响应
```

### 3. 检查 main 表的 local 路由

```bash
# 在远程节点上
ip route show table main | grep local | grep -E "10.2.138.247|10.2.139.178"

# 应该看到：
# local 10.2.138.247 dev lo proto kernel scope host src 10.2.138.247
# local 10.2.139.178 dev lo proto kernel scope host src 10.2.139.178
```

---

## 为什么会出现这个问题？

### 可能的原因

1. **配置不一致**：
   - 不同节点的规则是手动配置的
   - 配置时使用了错误的 IP（复制粘贴了其他节点的配置）

2. **自动化脚本问题**：
   - 如果使用脚本批量配置，脚本可能使用了硬编码的 IP
   - 没有正确获取每个节点的实际接口 IP

3. **节点迁移或 IP 变更**：
   - 节点的 Tailscale IP 变更后，规则没有更新

4. **CNI 插件初始化问题**：
   - headcni 插件没有自动添加入向规则
   - 或者添加时使用了错误的 IP

---

## 设计建议：自动化规则管理

### 方案：headcni 插件自动管理规则

在 headcni CNI 插件中添加以下逻辑：

```bash
#!/bin/bash
# headcni-setup-rules.sh

# 1. 获取本节点的接口 IP
get_interface_ip() {
    local iface=$1
    ip addr show "$iface" 2>/dev/null | grep "inet " | awk '{print $2}' | cut -d'/' -f1
}

TAILSCALE_IP=$(get_interface_ip tailscale0)
HEADCNI_IP=$(get_interface_ip headcni01)

if [ -z "$TAILSCALE_IP" ] || [ -z "$HEADCNI_IP" ]; then
    echo "Error: Failed to get interface IPs"
    exit 1
fi

# 2. 清理可能存在的冲突规则
# 删除所有 priority 3154/3155 的规则
ip rule list | grep "^3154:" | while read -r line; do
    ip rule del $(echo "$line" | sed 's/^[0-9]*:\s*//')
done

ip rule list | grep "^3155:" | while read -r line; do
    ip rule del $(echo "$line" | sed 's/^[0-9]*:\s*//')
done

# 3. 添加本节点的入向规则
ip rule add to "$TAILSCALE_IP" lookup main priority 3154
ip rule add to "$HEADCNI_IP" lookup main priority 3155

# 4. 验证
echo "Added routing rules:"
ip rule list | grep -E "3154|3155"

# 5. 记录到日志
logger -t headcni "Set up routing rules: tailscale0=$TAILSCALE_IP, headcni01=$HEADCNI_IP"
```

**集成到 systemd**：

```ini
# /etc/systemd/system/headcni-routing.service
[Unit]
Description=Headcni Routing Rules Setup
After=network-online.target tailscaled.service
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=/usr/local/bin/headcni-setup-rules.sh
RemainAfterExit=yes

[Install]
WantedBy=multi-user.target
```

---

## 相关问题排查

### 问题 1: kubelet 健康检查超时

**症状**：
- kubelet 日志中出现 `node not ready` 或健康检查超时
- 控制平面无法通过 Tailscale IP 访问节点的 kubelet

**原因**：
- 就是本文档描述的问题
- 控制平面尝试通过 tailscale0 IP 访问 kubelet，但路由失败

**修复**：
- 应用上述修复方案

---

### 问题 2: 某些节点的 Pod 无法跨节点通信

**症状**：
- 从节点 A 访问节点 B 的 Pod：成功
- 从节点 A 访问节点 C 的 Pod：失败

**排查**：
```bash
# 在节点 C 上检查
ip rule list | grep "to 10.2"

# 检查是否有本节点接口 IP 的入向规则
# 如果没有，或者使用了错误的 IP，就会出现问题
```

---

## 检查清单

在每个节点上执行：

- [ ] 1. 检查接口 IP
  ```bash
  ip addr show tailscale0 | grep "inet "
  ip addr show headcni01 | grep "inet "
  ```

- [ ] 2. 检查入向路由规则
  ```bash
  ip rule list | grep "to 10.2"
  ```
  - 确保规则中的 IP 是**本节点的接口 IP**

- [ ] 3. 检查 local 路由
  ```bash
  ip route show table main | grep local | grep 10.2
  ```
  - 确保本节点的接口 IP 有 local 路由

- [ ] 4. 测试连通性
  ```bash
  # 从其他节点测试
  curl -k https://<本节点 tailscale0 IP>:10250/healthz -m 5
  curl -k https://<本节点 headcni01 IP>:10250/healthz -m 5
  ```

- [ ] 5. 检查 kubelet 监听
  ```bash
  netstat -tlnp | grep :10250
  # 应该监听在 ::: 或 0.0.0.0
  ```

---

## 总结

### 问题本质

**每个节点必须有自己接口 IP 的入向路由规则**，否则发往该节点接口 IP 的流量无法被正确识别为本地流量，会被错误路由导致连接失败。

### 正确的配置模式

每个节点应该有且仅有两条入向规则：

```bash
# 优先级 3154: 本节点 tailscale0 IP → main 表（本地接收）
# 优先级 3155: 本节点 headcni01 IP → main 表（本地接收）
```

### 修复优先级

🔴 **高优先级**：立即修复，因为会导致：
- kubelet 健康检查失败
- 跨节点服务访问失败
- 控制平面无法管理节点

### 持久化方案

建议将规则管理集成到 headcni CNI 插件或节点初始化脚本中，确保：
- 每次节点启动时自动配置
- IP 变更时自动更新
- 避免手动配置错误
