# Tailscale 子仓库修改记录

本文档记录 `/coreon/tails/headcni/tailscale` 相对于上游 Tailscale 的所有定制修改，用于双栈隔离场景（Host `tailscale0` + Pod `headcni01` 共存）。

---

## 一、修改文件总览

| 文件 | 修改类型 | 说明 |
| :--- | :--- | :--- |
| `wgengine/router/router_linux.go` | 路由表 / 优先级 | 路由表号、ip rule 优先级基数、fwmark |
| `util/linuxfw/linuxfw.go` | fwmark | BypassMark 从 `0x80000` 改为 `0x90000`，路由表号改为 53 |
| `util/linuxfw/iptables_runner.go` | iptables 链名 | 所有链名加 `-tune-` 前缀，避免与主机 tailscale 冲突 |
| `util/linuxfw/nftables_runner.go` | nftables 链名 | 同上，常量统一改名 |
| `net/netmon/netmon_linux.go` | 路由表号 | `tsTable` 从 52 改为 53 |
| `net/routetable/routetable_linux_test.go` | 测试 | 路由表号同步改为 53 |
| `wgengine/router/router_linux_test.go` | 测试 | 路由表号同步改为 53 |

---

## 二、详细修改说明

### 1. 路由表号：52 → 53

**背景**：主机 tailscale 使用路由表 52（`tailscale`），Pod CNI tailscale 必须使用独立路由表，避免两个实例互相覆盖路由。

| 位置 | 原值 | 新值 |
| :--- | :--- | :--- |
| `router_linux.go:1226` | `newRouteTable("tailscale", 52)` | `newRouteTable("tailscale_headcni", 53)` |
| `linuxfw.go:170` | `rule.Table = 52` | `rule.Table = 53` |
| `netmon_linux.go:294` | `const tsTable = 52` | `const tsTable = 53` |
| 测试文件 | 多处 `table 52` | `table 53` |

### 2. ip rule 优先级基数：5200 → 3200

**背景**：Pod CNI tailscale 的 ip rule 需要插入在主机 tailscale 规则（5270）之前，才能优先匹配 Pod 流量。

| 位置 | 原值 | 新值 |
| :--- | :--- | :--- |
| `router_linux.go:113` | `ipPolicyPrefBase: 5200` | `ipPolicyPrefBase: 3200` |
| OpenWRT mwan3 fallback | `1300` | `800` |

实际生成的 ip rule 优先级（基数 + 偏移）：

| 规则 | 原优先级 | 新优先级 |
| :--- | :--- | :--- |
| fwmark main | 5210 | 3210 |
| fwmark default | 5230 | 3230 |
| fwmark unreachable | 5250 | 3250 |
| lookup table（兜底） | 5270 | 3270 |

### 3. BypassMark：0x80000 → 0x90000

**背景**：主机 tailscale 使用 fwmark `0x80000` 标记自身发出的包（bypass 规则），Pod CNI tailscale 必须使用不同的 mark，否则两个实例的 bypass 规则会互相干扰。

| 位置 | 原值 | 新值 |
| :--- | :--- | :--- |
| `linuxfw.go:84` | `TailscaleBypassMark = "0x80000"` | `TailscaleBypassMark = "0x90000"` |
| `linuxfw.go:85` | `TailscaleBypassMarkNum = 0x80000` | `TailscaleBypassMarkNum = 0x90000` |

对应生成的 ip rule（mask `0xff0000`）：

```
3210: from all fwmark 0x90000/0xff0000 lookup main
3230: from all fwmark 0x90000/0xff0000 lookup default
3250: from all fwmark 0x90000/0xff0000 unreachable
3270: from all lookup 53
```

主机 tailscale 生成的规则（不受影响）：

```
5210: from all fwmark 0x80000/0xff0000 lookup main
5230: from all fwmark 0x80000/0xff0000 lookup default
5250: from all fwmark 0x80000/0xff0000 unreachable
5270: from all lookup 52
```

### 4. iptables / nftables 链名加 `-tune-` 前缀

**背景**：主机 tailscale 已创建 `ts-input`、`ts-forward`、`ts-postrouting` 链。Pod CNI tailscale 启动时若尝试创建同名链会冲突或复用主机链，导致规则混乱。

| 原链名 | 新链名 |
| :--- | :--- |
| `ts-input` | `ts-tune-input` |
| `ts-forward` | `ts-tune-forward` |
| `ts-postrouting` | `ts-tune-postrouting` |

涉及文件：
- `util/linuxfw/iptables_runner.go`：所有 `AddChains`、`DelChains`、`AddBase`、`DelBase`、`AddSNATRule`、`DelSNATRule`、`AddStatefulRule`、`DelStatefulRule`、`AddMagicsockPortRule`、`DelMagicsockPortRule`、`clearRules` 函数
- `util/linuxfw/nftables_runner.go`：`chainNameForward`、`chainNameInput`、`chainNamePostrouting` 常量

---

## 三、最终 ip rule 全景（双栈共存状态）

```
0:      from all lookup local
3151:   from all to <pod_cidr> lookup main          # headcni 管理，Pod 入向
3152:   from <host_ts_ip> lookup 52                 # headcni 管理，Host TS 出向锁定
3153:   from <headcni_ip> lookup 53                 # headcni 管理，Pod TS 出向锁定
3210:   from all fwmark 0x90000/0xff0000 lookup main    # Pod CNI TS bypass
3230:   from all fwmark 0x90000/0xff0000 lookup default
3250:   from all fwmark 0x90000/0xff0000 unreachable
3270:   from all lookup 53                          # Pod CNI TS 兜底 → table 53
5210:   from all fwmark 0x80000/0xff0000 lookup main    # Host TS bypass
5230:   from all fwmark 0x80000/0xff0000 lookup default
5250:   from all fwmark 0x80000/0xff0000 unreachable
5270:   from all lookup 52                          # Host TS 兜底 → table 52
32766:  from all lookup main
32767:  from all lookup default
```

---

## 四、修改原则总结

| 维度 | 主机 tailscale | Pod CNI tailscale（本仓库） |
| :--- | :--- | :--- |
| 路由表 | 52 (`tailscale`) | 53 (`tailscale_headcni`) |
| ip rule 基数 | 5200 | 3200 |
| BypassMark | `0x80000` | `0x90000` |
| iptables 链 | `ts-*` | `ts-tune-*` |
