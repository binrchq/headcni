# Tailscale 双栈冲突问题与解决方案 (Heavyweight CNI 版)

## 场景描述
在 Host 模式 Pod 里运行轻量版 CNI tailscaled (接口 `headcni01`, IP `10.2.2.230`)，与主机的 `tailscale0` (IP `10.2.0.17`) 连接同一个 tailnet (Headscale)。

### 核心矛盾
两个 Tailscale 实例的路由表内容几乎完全相同（都有全量的节点列表），系统无法仅通过**目标地址**区分流量应该走哪个接口。如果规则配置不当，后启动的实例会通过 `from all` 规则劫持前一个实例的流量，导致服务不可达。

---

## 解决方案：策略路由隔离 (重构后)

我们通过 `ip rule` 引入了 **“源地址身份锁定”** 和 **“本地目标保护”** 机制，确保两个协议栈完全隔离且能对称互访。

### 最终 ip rule 结构 (优先级从高到低)
| 优先级 | 匹配条件 | 动作 | 说明 |
| :--- | :--- | :--- | :--- |
| **3151** | `to 10.42.5.0/24` | `lookup main` | **Pod 入向**：发往 Pod 的流量强制走 main 表找本地路由 |
| **3152** | `from 10.2.0.17` | `lookup 52` | **Host 出向**：从主机 TS 接口发出的流量锁定走 table 52 |
| **3153** | `from 10.2.2.230` | `lookup 53` | **Pod TS 出向**：从 Pod 虚拟网卡发出的流量锁定走 table 53 |
| **3154** | `to 10.2.0.17` | `lookup main` | **互访保护**：发往主机 TS IP 的包在 main 表结算，防劫持 |
| **3155** | `to 10.2.2.230` | `lookup main` | **互访保护**：发往本机 headcni IP 的包在 main 表结算，防劫持 |
| **3270** | `from 10.42.5.0/24` | `lookup 53` | **Pod 业务劫持**：Pod 访问外部 tailnet 强制走 table 53 |
| **5270** | `from all` | `lookup 52` | **主机兜底**：主机自由流量默认走主机 tailscale0 |

---

## 链路校验分析 (Request-Response 对称性)

### A. 外部/别的机器 -> 本机
1. **访问 Pod IP:**
   - 请求: 命中 `3151` -> `main` 表 -> 送达 Pod。
   - 应答: 命中 `3270 (from pod_cidr)` -> `table 53` -> 从 `headcni01` 原路回。
2. **访问主机 TS IP:**
   - 请求: 命中 `3154` -> `main` 表 -> 主机接收。
   - 应答: 命中 `3152 (from 10.2.0.17)` -> `table 52` -> 从 `tailscale0` 原路回。
3. **访问本机 headcni IP:**
   - 请求: 命中 `3155` -> `main` 表 -> Pod 进程接收。
   - 应答: 命中 `3153 (from 10.2.2.230)` -> `table 53` -> 从 `headcni01` 原路回。

### B. 本机 -> 外部/别的机器
10. **Pod -> 其他机器 Pod/Host:**
    - 请求: 命中 `3270` -> `table 53` -> 出口 `headcni01`。
    - 应答: 回包到 `headcni01` -> 命中 `3151` -> `main` 表 -> 送达 Pod。
11. **主机 -> 其他机器 (自由流量):**
    - 请求: 跳过 3270 -> 命中 `5270` -> `table 52` -> 出口 `tailscale0`。
    - 应答: 回包到 `tailscale0` -> 命中 `3154` 或 `main` 表 -> 主机接收。

---

## 关联文档
- [Tailscale 双栈链路流转图谱 (工业级精确版)](file:///coreon/tails/headcni/docs/qustion_link.md)
