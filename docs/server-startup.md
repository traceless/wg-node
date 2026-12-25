# 服务端实例启动流程与自检机制

- 状态：与 0.6.4 代码一致
- 适用：`role = server` 实例的创建、启用、对账与自检
- 关联：[DESIGN.md](../DESIGN.md)、[incident-2026-12-18-network-outage.md](incident-2026-12-18-network-outage.md)

## 1. 概览

服务端实例的完整生命周期分三段：

1. **创建**：分配网段/端口、生成密钥、落盘、下发内核、写防火墙。
2. **运行**：60 秒对账一次，状态不一致才重新下发；30 秒检查一次设备端到期。
3. **自检/修复**：手动触发 `check` 比对配置与内核，`repair` 幂等重放。

服务端全程不写默认路由、不写策略路由，因此不存在客户端全局接管那类整机失联风险。

## 2. 创建流程

### 2.1 资源分配

未显式指定时：

- 扫描本机现有 IPv4 网段（含内核接口地址），从 `10.8.0.0/24` 起找第一个不冲突的 `/24`，接口地址取 `10.8.x.1/24`；
- 扫描内核中已有的 WireGuard 监听端口，从 `51820` 起找第一个空闲端口。

显式指定 `address4` / `listen_port` 时直接采用。

### 2.2 落盘

生成服务端密钥对，实例写入 `/etc/wg-node/config.json`。先落盘再下内核，避免内核已生效但配置丢失。

### 2.3 下发内核（applyInstance）

| 步骤 | 动作 | 说明 |
|---|---|---|
| 1 | `EnsureDevice` | 创建 `wgnN`，设置 MTU（默认 1420） |
| 2 | `Configure` | 声明式下发私钥、监听端口、全部 peer（等价 `wg syncconf`），不会断流 |
| 3 | `SyncAddrs` | 添加 `10.8.x.1/24`（及可选 IPv6），并补直连路由 |
| 4 | `SetUp` | 必须先启用接口，否则写路由报 `network is down` |
| 5 | `SyncRoutes` | 同步期望路由集合 |

peer 的 `AllowedIPs` 组成：

```text
设备端隧道地址/32
设备端 IPv6 地址/128（如有）
设备端配置的远端子网（RemoteSubnets）
```

keepalive 固定 25 秒，便于服务端及时发现设备端离线。

### 2.4 写防火墙（syncFirewall）

OpenWrt 写 fw4 的 UCI 段，非 OpenWrt 生成 `inet wg_node` 的 nft 表。见第 4 节。

### 2.5 启用与停用

- 启用：走完整 apply + syncFirewall。
- 停用：只做 `SetDown`，接口保留但不下发流量；对账时若发现接口仍在运行会继续置 DOWN。

## 3. 路由

服务端只写两类路由，且只动 `main` 表：

| 路由 | 来源 |
|---|---|
| `10.8.x.0/24 dev wgnN scope link` | 实例自身的隧道网段 |
| `<远端子网> dev wgnN` | 每个设备端配置的 RemoteSubnets |

`SyncRoutes` 的三条约束：

1. 只处理 `RT_TABLE_MAIN`，其他表一律不碰；
2. 跳过 `proto kernel` 的路由，避免误删刚由 `SyncAddrs` 建立的直连路由；
3. 只删除“不在期望集合内、且由本工具创建”的路由。

服务端**不写**：

- 默认路由（`0.0.0.0/0` 始终由系统原有配置决定）；
- 策略路由（`ip rule` 中的 `fwmark` / `suppress_prefixlength`）；
- 独立路由表。

## 4. 防火墙

### 4.1 OpenWrt（fw4）

以 `wgn1`、端口 51820 为例，`syncFirewall` 生成的 UCI 段：

```text
config zone 'wg_node_wgn1'
    option name    'wg_node_wgn1'
    option device  'wgn1'
    option input   'ACCEPT'   # 开启「允许访问内网」时；默认 REJECT
    option output  'ACCEPT'
    option forward 'ACCEPT'

config rule 'wg_node_wgn1_port'
    option name      'wg_node_wgn1_port'
    option proto     'udp'
    option dest_port '51820'
    option target    'ACCEPT'
    option src       '*'      # 缺这一项规则会生成到 output 链，入站握手被丢

config forwarding 'wg_node_wgn1_to_wan'
    option src  'wg_node_wgn1'
    option dest 'wan'

config forwarding 'wg_node_wgn1_to_lan'
    option src  'wg_node_wgn1'
    option dest 'lan'

config forwarding 'lan_to_wg_node_wgn1'
    option src  'lan'
    option dest 'wg_node_wgn1'
```

所有角色都生成 `wg_node_wgn1_to_wan` 与 `lan_to_wg_node_wgn1`：出方向（LAN → 隧道）永久放行，LAN 是否走隧道完全由路由决定，避免“路由进隧道、防火墙丢弃”造成的断网。`wg_node_wgn1_to_lan`（入方向，隧道 → LAN）仍由「允许访问内网 / 允许上级访问本机与内网」控制。

### 4.2 非 OpenWrt（nft）

`inet wg_node` 表，每次整体重建（先 declare 再 delete）：

```nft
chain input {
    type filter hook input priority -10; policy accept;
    udp dport 51820 accept
    iifname "wgn1" accept              # 允许访问内网
    # 未开启时：ct state established,related accept 后 reject
}

chain forward {
    type filter hook forward priority -10; policy accept;
    iifname "wgn1" accept              # 出网
    oifname "wgn1" accept              # 入向
    # 可选：设备端互访隔离时同接口 drop
}

chain postrouting {
    type nat hook postrouting priority srcnat; policy accept;
    ip saddr 10.8.0.0/24 oifname != "wgn1" masquerade   # 开启 NAT 时
}
```

`ip_forward` 只在“服务端开启 NAT”或“客户端开启 LAN 经隧道”时置 1。

### 4.3 客户端角色的两个方向

客户端实例的入向开关是 `allow_upstream`（「允许上级访问本机与内网」），它同时决定两件事：

- **input**：开启后上级可访问本机自身地址，包括 LuCI/SSH 等管理端口；关闭时只放行 `established,related`，其余 `reject`（非 OpenWrt 下表现为上级 ping 本机隧道地址收到 ICMP port unreachable）。
- **forward**：开启后才生成 `wg_node_<实例> → lan` 转发，上级才能访问本机内网主机。

放行不等于能回包，所以配套还有 `upstream_snat`（「上级访问本机内网时自动 SNAT」，默认开启）：在 `allow_upstream` 开启时追加

```
iifname "<隧道口>" ip daddr <本机 LAN 网段> masquerade
```

把源地址改写为本机 LAN 地址。**按入接口匹配**而不是按源地址：从隧道进来的既有上级（如 `10.8.0.1`），也有同网段其他设备端，只匹配本机隧道地址会漏掉这些转发流量（表现为内网主机侧抓包仍看到原始 `10.x` 源地址）。规则只作用于「隧道 → 本机 LAN 网段」，不影响 LAN 出隧道那条 `lan_snat` 规则，也不给 zone 开 `masq`（zone masq 会把“隧道进来又转发出去”的流量一起改写）。

为什么需要：内网主机收到源为隧道地址的包，回包时若没有 `10.x` 回程路由就走默认网关丢弃。**主路由模式**下内网主机的网关就是本机，回程天然经过隧道，SNAT 属于冗余但无害（代价是内网看到的源地址是本机 LAN 地址）；**旁路由模式**（本机 LAN 与主路由同网段、网关指向主路由）必须靠它，或改由主路由加静态路由 `10.8.0.0/24 → 本机 LAN 地址` 并关闭本开关。手工等效配置见 [peer-openwrt-setup.md](peer-openwrt-setup.md) 第 6 节。

### 4.4 本机 LAN 网段探测

客户端实例的 `lan_subnets` 留空表示自动探测：每次应用防火墙时按当前接口重算，**不落盘**。判定是**排除法**——遍历本机网卡，命中任一条即跳过，其余全部收录：

| 排除条件 | 说明 |
|---|---|
| `lo`、`wg*` | 回环与隧道接口（含本工具的 `wgn*`） |
| WAN 接口 | 默认路由口（且未登记为 UCI `network.lan`）+ UCI `network.wan/wan6` 的 `device`/`ifname` |
| `wan/ppp/pppoe/usb/wwan/rmnet/lte/modem` 前缀 | 典型上行接口命名 |
| `docker/veth/virbr/tun/tap/zt/tailscale/lxcbr/lxdbr/cni/kube/dummy` 前缀 | 容器/隧道类虚拟接口 |
| `OperState=DOWN` | 未启用的接口 |
| 无 IPv4 地址 | 只有回环或 link-local 的接口 |

收录后按**地址所在 /24** 归并去重。由于是排除法，命名即为判别依据：

- 旁路由「默认路由从 LAN 口出」不会把 LAN 误判为 WAN——该口只要登记在 UCI `network.lan` 就保留为 LAN（否则 `LANSubnets()` 返回空，SNAT 规则不会生成）。
- `br-lan1`、`br-lan2`、`lan_2` 这类多 LAN 命名都会被收录，每个网段生成一条 masquerade 规则。
- 若把内网口命名成 `wan2`、`usb0`，会被当成 WAN 排除；反向，Docker 自建桥（如 `br-1a2b3c`）不在 `docker` 前缀里，会被当成 LAN 多收一条（多出的规则无害）。
- 只处理 IPv4；IPv6 内网访问不做 SNAT。

已知限制：网段统一按 /24 归并，LAN 配成 `/16`、`/23` 时只覆盖**地址所在的那个 /24**，其余网段不会被 SNAT，需要把完整网段手工填进 `lan_subnets`。自动探测结果是全机 LAN 的并集，不可按实例挑选；手工填写即关闭自动探测。

## 5. 自检与自动修复

### 5.1 三个层次

| 机制 | 触发 | 行为 |
|---|---|---|
| 后台对账 | 每 60 秒 | `ReconcileAll`：比较配置与内核，不一致才 apply；末尾固定执行一次 `syncFirewall` |
| 默认路由监控 | 每 10 秒 | `StartRouteMonitor`：只针对全局接管（`route_mode=default`）的客户端实例，按最近握手时间接管/撤销默认路由 |
| 端点守护 | 每 60 秒 | `StartEndpointGuard`：客户端端点填域名时重新解析；仅当握手已超时且解析结果与内核端点不一致才更新该 peer 的端点 |
| 到期检查 | 每 30 秒 | 到期且启用的设备端自动停用 |
| 手动自检 | 页面「自检」/`GET /api/v1/system/check` | 只读，列出问题与是否可修复 |
| 手动修复 | 页面「修复」/`POST /api/v1/system/repair` | `EnforceExpiry` + `ReconcileAll`，幂等重放 |

`ReconcileAll` 只在实例**不健康**时才重新下发。健康判定包括：接口存在、监听端口一致、peer 数量一致、接口地址一致、接口处于 UP、直连路由存在。健康时不下发，避免每轮重建 WireGuard socket 导致隧道抖动。

默认路由接管以「最近 150 秒内是否有握手」为准：握手正常才接管，超时立即撤销并回落到本机 WAN，恢复握手后再次接管。是否已接管以内核里的策略规则为准（`wg.PolicyRoutingActive`），因此监控可以每 10 秒幂等执行，不会重复下发规则。

### 5.2 自检项

| Code | 含义 | 可修复 |
|---|---|---|
| `iface_missing` | 接口不存在 | 是 |
| `iface_down` | 接口存在但 DOWN | 是 |
| `addr_mismatch` | 接口地址与配置不一致 | 是 |
| `port_mismatch` | 监听端口与配置不一致 | 是 |
| `peer_count_mismatch` | 内核 peer 数与期望不一致（客户端按上游 1 个 peer，服务端按启用的设备端数） | 是 |
| `disabled_but_up` | 实例已停用但接口仍在运行 | 是 |
| `expired_enabled` | 设备端已到期但仍启用 | 是 |
| `orphan_iface` | 内核存在 `wgnN` 但配置中已无该实例 | 是 |
| `bad_pubkey` | 设备端公钥非法 | 否 |
| `addr_out_of_subnet` | 设备端地址不在隧道网段内 | 否 |
| `addr_duplicate` | 两个设备端地址重复 | 否 |
| `firewall_unavailable` | 未检测到 nft 命令 | 否 |
| `default_route_missing` | 未找到 IPv4 默认路由 | 否 |
| `default_via_tunnel` | main 表默认路由指向 `wgn*` 接口 | 否 |
| `lan_masq_on` | `lan` 区域开启了 `masq` | 否 |
| `lan_forward_disabled` | `lan` 区域 `forward` 不是 `ACCEPT` | 否 |
| `lan_zone_missing` | 未找到名为 `lan` 的防火墙区域 | 否 |

### 5.3 能自动纠正什么

- **`wgn_node_*` 前缀的防火墙段**：每 60 秒 `syncFirewall` 会用期望值覆盖。手工改错这些段（如把 input 改回 REJECT、删掉 forwarding），最多 60 秒被改回。
- **运行态 fw4 落后于 uci**：常出现在快照恢复、手工刷新 nft 之后——`uci` 里段是对的，但运行中的 nft 没有 `forward_<zone>` 链。对账会检测到缺失并重新 reload，最多 60 秒恢复，不需要手工执行 `/etc/init.d/firewall reload`。
- **隧道接口本身**：接口被删、被 DOWN、地址被改、peer 被删，下一轮对账会重建。
- **隧道路由**：`main` 表中本工具创建、但不在期望集合内的隧道路由会被清理。
- **孤儿接口**：配置删除但内核残留的 `wgnN` 会被移除。

### 5.4 不会自动纠正什么

- **与本工具无关的防火墙配置**：`lan` 区域的 `masq`、`forward`、`wan` 区域策略、dropbear/SSH 端口、其他 `config rule`，都不在管理范围，也不会自动修改。其中 `lan` 区域偏离常规值（`masq=1`、`forward≠ACCEPT`、区域缺失）会由自检给出 `warning`，但不做修复。
- **系统路由表**：默认路由、静态路由、其他表的规则，不检查也不修改。只有“IPv4 默认路由缺失”和“默认路由指向隧道接口”两种情况会以 `warning` 提示。
- **`ip rule` 策略规则**：只管理自己写入的客户端接管规则，手工加的规则不动。
- **内核参数**：除 `ip_forward` 的按需置位外，不改其他 sysctl。
- **服务自身状态**：进程退出由 procd 拉起，不写入自检项。

结论：如果有人改的是 **wg-node 自己管理的段和接口**，60 秒内自动修复，无需人工；如果改的是**系统其他部分**，wg-node 不会修复，但以下五类会出现在自检里并标为 `warning`：默认路由缺失、默认路由指向隧道、`lan` 开启 `masq`、`lan` 的 `forward` 被关闭、`lan` 区域缺失。

### 5.5 备份与恢复的约束

- 备份文件包含服务器私钥与全部设备端私钥，需按密钥级别保管。
- 恢复要求备份角色与目标实例角色一致：把客户端备份恢复到服务端实例（或反之）会被直接拒绝，不会静默改写。
- 恢复会完整保留客户端实例的上游 `Peer`、`allow_upstream`、`lan_via_tunnel`、`lan_snat`、`lan_subnets`，不会把上游配置清空。
- 备份版本目前只接受 `version=1`。

## 6. 为什么服务端不会造成整机断网

对照历史事故，服务端有三条硬保证：

1. **不碰默认路由**：设备端全部离线时，`main` 表的默认路由保持原样。
2. **不写策略规则**：`ip rule` 不会出现 `fwmark` 或 `suppress_prefixlength`；这两条只在客户端全局接管且握手成功后才写。
3. **只增删自己的路由**：按表、按 proto、按期望集合三重过滤。

历史断网均发生在客户端全局接管路径：apply 时无条件接管、残留 `suppress_prefixlength`、策略表缺少直连路由。

## 7. 排障命令

```sh
# 实例与自检
curl -s -H "Authorization: Bearer $TOKEN" http://127.0.0.1:7099/api/v1/system/check

# 隧道状态
wg show wgnN

# 路由是否只含期望项
ip route | grep wgnN

# fw4 是否生成预期段
uci show firewall | grep -A6 wg_node_wgnN
nft list chain inet fw4 input | grep <监听端口>

# 是否存在意外接管
ip rule show
```

正常情况下 `ip rule` 只有三条系统规则（`0: local`、`32766: main`、`32767: default`）。

## 8. 加固记录（评审后修复）

| 问题 | 现在的行为 |
|---|---|
| 客户端实例自检恒报 peer 数不一致 | 客户端按上游 1 个 peer 校验，不再出现该告警 |
| 恢复备份丢失客户端字段、清空上游 peer | 完整保留 `Peer` 与两个内网开关；跨角色恢复直接拒绝 |
| 清空「公网地址」后设备端配置缺 Endpoint | 更新时空值回退到本机网卡地址，与创建一致 |
| 设备端 AllowedIPs / 所在子网填了非法 CIDR | 保存前校验，非法值直接拒绝，不再先落盘后下发失败 |
| 孤儿策略表清理可能误删第三方路由 | 只清理规则优先级可确认属于本工具的表 |
| 启动日志明文打印访问令牌 | 日志只输出版本与监听地址 |
| fw4 reload 期间阻塞其它写操作 | 防火墙应用移出业务锁，改用独立互斥量串行化 |
| uci 与运行态 fw4 不一致导致 LAN 不通 | 对账检测缺失的 zone 转发链并自动 reload |
