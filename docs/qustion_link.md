# Tailscale 双栈链路流转图谱 (工业级精确版)

本文档描述在本机双栈环境（Host Tailscale + Pod CNI Tailscale）下，12 条核心链路及典型场景的精确流转路径。

## 核心隔离原则
1. **身份决定出口**：流量由谁发起，就从谁的虚拟网卡（TUN）进入隧道。
2. **目标决定入向**：流量发往哪个 IP，就由对应的 Tailscale 实例在物理网卡处截获并解密到对应的虚拟网卡。

---

## 一、 入向链路 (外部 -> 本机)

| 序号 | 链路场景 | 请求路径 (Request) | 应答路径 (Response) |
| :-- | :--- | :--- | :--- |
| **1** | 远程 Pod -> **本机 Pod** | 远程 Pod -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 Pod |
| **2** | 远程 Pod -> **本机 Host** | 远程 Pod -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `tailscale0` -> **本机 Host** | **本机 Host** -> `tailscale0` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 Pod |
| **3** | 远程 Pod -> **本机 headcni 接口** | 远程 Pod -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 headcni IP** | **本机 headcni IP** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 Pod |
| **4** | 远程 headcni -> **本机 Pod** | 远程 headcni IP -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 headcni IP |
| **5** | 远程 headcni -> **本机 Host** | 远程 headcni IP -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `tailscale0` -> **本机 Host** | **本机 Host** -> `tailscale0` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 headcni IP |
| **6** | 远程 headcni -> **本机 headcni 接口** | 远程 headcni IP -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 headcni IP** | **本机 headcni IP** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 headcni IP |
| **7** | 远程 Host -> **本机 Pod** | 远程 Host -> `远程 tailscale0` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 tailscale0` -> 远程 Host |
| **8** | 远程 Host -> **本机 Host** | 远程 Host -> `远程 tailscale0` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `tailscale0` -> **本机 Host** | **本机 Host** -> `tailscale0` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 tailscale0` -> 远程 Host |
| **9** | 远程 Host -> **本机 headcni 接口** | 远程 Host -> `远程 tailscale0` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 headcni IP** | **本机 headcni IP** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 tailscale0` -> 远程 Host |

---

## 二、 出向链路 (本机 -> 外部)

| 序号 | 链路场景 | 请求路径 (Request) | 应答路径 (Response) |
| :-- | :--- | :--- | :--- |
| **10** | **本机 Pod** -> 远程 Pod | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 Pod | 远程 Pod -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** |
| **11** | **本机 Pod** -> 远程 Host | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 tailscale0` -> 远程 Host | 远程 Host -> `远程 tailscale0` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** |
| **12** | **本机 Pod** -> 远程 headcni | **本机 Pod** -> `headcni01` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 headcni IP | 远程 headcni IP -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `headcni01` -> **本机 Pod** |

---

## 三、 主机自由流量典型场景

| 场景描述 | 请求路径 (Request) | 应答路径 (Response) |
| :--- | :--- | :--- |
| **访问远程 Host (3000端口)** | **本机 Host** -> `tailscale0` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 tailscale0` -> 远程 Host | 远程 Host -> `远程 tailscale0` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `tailscale0` -> **本机 Host** |
| **访问远程 headcni (10.2.2.x)** | **本机 Host** -> `tailscale0` -> `本机网卡` -> **[Tailnet]** -> `远程网卡` -> `远程 headcni01` -> 远程 headcni IP | 远程 headcni IP -> `远程 headcni01` -> `远程网卡` -> **[Tailnet]** -> `本机网卡` -> `tailscale0` -> **本机 Host** |

---

## 关联文档
- [Tailscale 双栈冲突问题与解决方案 (Heavyweight CNI 版)](file:///coreon/tails/headcni/docs/qustion.md)

---

## 链路关键术语说明
- **headcni01**：Host 模式下的 CNI Pod 接口（虚拟 TUN 网卡）。Pod 业务流量（Pod CIDR）通过策略路由（`ip rule`）强制从该接口进出隧道。
- **tailscale0**：主机原生的 Tailscale 接口。主机非 Pod 业务的自由流量默认通过该接口进出。
- **[Tailnet]**：基于加密隧道的虚拟网络平面。
- **本机网卡 / 远程网卡**：承载加密 UDP 隧道流量的物理网络接口。
- **对称性保证**：通过 `ip rule` 强制约束。例如发往 `本机 Pod` 的请求必须由 `headcni01` 解封，而 Pod 的应答也会因为源 IP 匹配 `Pod_CIDR` 规则而强制走 `headcni01` 封装返回。
