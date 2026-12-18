# WireGuard 对端 OpenWrt 接入配置教程

- 状态：示例整理，来源于实际站点接入验证
- 关联组件：wg-node（服务端）、对端 OpenWrt 原生 WireGuard 客户端
- 目标设备端：wg-node 服务端、任意 OpenWrt 23.05+ / ImmortalWrt（客户端 / 站点 / 旁路由）

## 1. 适用场景

本文覆盖三种接入形态，配置差异只在 `AllowedIPs`、防火墙区域和回程路由：

| 形态 | 典型设备端 | 要解决的问题 |
|---|---|---|
| A. 终端出口 | 手机、笔记本、单台 OpenWrt | 该设备端/其下终端的所有流量从服务端出网 |
| B. 站点路由（site-to-site） | 对端 OpenWrt 作为独立网段的主路由 | 两个内网双向互访（192.168.10.0/24 ↔ 对端 LAN） |
| C. 旁路由（与主路由同网段） | 对端 OpenWrt 作为旁路由 | 服务端访问主路由网段（含主路由本身） |

> 典型场景是形态 C：对端 OpenWrt 是旁路由（LAN `192.168.20.8/24`），主路由是 `192.168.20.1`，两者在同一二层网段。

## 2. 地址规划（示例环境）

| 项目 | 值 |
|---|---|
| 服务端 LAN | `192.168.10.0/24`（br-lan 上另有 `192.168.10.5/24`） |
| WireGuard 实例 | `wg1`，服务端 `10.8.0.1/24`，监听 `51820` |
| 公网入口 | `vpn.example.com:51820`（frp 映射到服务端本地 51820） |
| 对端隧道地址 | `10.8.0.4/32` |
| 对端 LAN（旁路由） | `192.168.20.8/24`，主路由 `192.168.20.1` |
| IPv6 隧道 | 未启用（服务端未填 IPv6 隧道地址，客户端不会分配 /128） |

## 3. 服务端（wg-node）准备

1. 打开 wg-node Web 界面，选中实例（`wg1`），确认：隧道网段、监听端口、公网地址/端口（无公网 IP 时填 frp 暴露的域名与映射端口）。
2. 「添加设备端」，命名（如 `branch_office`），保存。
3. 点该设备端的二维码/导出，拿到 `.conf`。其中包含：

```
[Interface]
PrivateKey = <设备端私钥>
Address = 10.8.0.4/32
MTU = 1420            # 可选
[Peer]
PublicKey = <服务端公钥>
PresharedKey = <PSK>
Endpoint = vpn.example.com:51820
AllowedIPs = 0.0.0.0/0
PersistentKeepalive = 25
```

4. 站点/旁路由场景，编辑该设备端填写「远端子网」：

| 场景 | 填写值 | 说明 |
|---|---|---|
| B. 站点路由 | 对端真实 LAN，如 `192.168.30.0/24` | 服务端为该网段建 `dev wg1` 路由 |
| C. 旁路由 | 主路由网段，如 `192.168.20.0/24` | 对端 LAN 只是该网段中的一个地址 |

> 必须写**网络地址**（`192.168.20.0/24`），不要写 `192.168.20.1/24`。带主机位的写法内核会归一化，路由能用，但自检/备份校验里不干净。
> 保存后 wg-node 会自动写入 peer 的 `allowed_ips` 与路由，并补 LAN→wg 转发。

5. 确认服务端 NAT 开启（默认开启）：`10.8.0.0/24` 出非 wg 接口时做 SNAT，保证形态 A 的设备端能上网。

## 4. 对端 OpenWrt 接口配置

装包：`kmod-wireguard` + `wireguard-tools`（24.10 用 apk，23.05 用 opkg）。

LuCI：网络 → 接口 → 添加新接口 → 协议选 WireGuard VPN。等价 uci 配置：

```uci
config interface 'wg1'
	option proto 'wireguard'
	option private_key 'CLIENT_PRIVATE_KEY'
	list addresses '10.8.0.4/32'
	option mtu '1420'

config wireguard_wg1
	option description 'wg-node'
	option public_key 'SERVER_PUBKEY'
	option preshared_key 'CLIENT_PSK'
	option endpoint_host 'vpn.example.com'
	option endpoint_port '51820'
	option persistent_keepalive '25'
	option route_allowed_ips '1'
	list allowed_ips '10.8.0.0/24'
	list allowed_ips '192.168.10.0/24'
```

`AllowedIPs` 三种预设：

| 形态 | AllowedIPs |
|---|---|
| A. 全量出口 | `0.0.0.0/0` |
| B. 站点互访 | `10.8.0.0/24` + `192.168.10.0/24` |
| C. 旁路由 | 同上（`10.8.0.0/24` + `192.168.10.0/24`） |

要点：

- **`10.8.0.0/24` 必须写**。WireGuard 用它过滤入站源地址，服务端发包源地址是 `10.8.0.1`，缺了这条会被内核静默丢弃，表现为「握手正常但一个回包都没有」。
- 密钥必须用服务端导出的那份，不要在对端自己生成。
- `route_allowed_ips '1'` 必须为 1，否则接口有地址但没有路由。
- `.conf` 里的 `DNS =` 在 OpenWrt 不生效（那是客户端软件字段），全量出口场景需要自行处理 DNS。

## 5. 防火墙配置（对端）

### 5.1 区域（三种形态通用）

```uci
config zone
	option name 'wg_zone'
	option input 'ACCEPT'
	option output 'ACCEPT'
	option forward 'ACCEPT'
	option masq '0'
	option mtu_fix '1'
	list network 'wg1'
```

- `input` 必须 ACCEPT，否则服务端 ping 不通对端路由器本身（`10.8.0.4` / 对端 LAN 地址），也打不开对端 LuCI。
- `forward` 必须 ACCEPT，否则只能到对端路由器，到不了对端 LAN 下的主机。
- `masq` 按场景决定，见 5.2。
- `mtu_fix '1'` 让 MSS 自适应 1420，避免大包卡死。

只放行 ICMP 而不想开管理面的写法：`input 'REJECT'` + 一条 `proto icmp` 放行规则，代价是服务端只能 ping 通、访问不了 LuCI/SSH。

### 5.2 转发与 NAT

```uci
# LAN ↔ 隧道 双向转发（形态 B / C 必需）
config forwarding
	option src 'lan'
	option dest 'wg_zone'

config forwarding
	option src 'wg_zone'
	option dest 'lan'
```

形态 A（整机/整网出口）还需补 `lan → wg_zone` 转发并开启 `masq '1'`（让对端 LAN 设备端以对端隧道地址出网）。

形态 B（站点路由）：`masq '0'`，两边都不做 NAT，保留真实源地址。

形态 C（旁路由）：见下一节，必须额外解决回程路由。

## 6. 旁路由形态的关键补充（高频故障点）

拓扑：

```
服务端 192.168.10.0/24 ──wg1── 旁路由 192.168.20.8 ──br-lan── 主路由 192.168.20.1
```

服务端访问 `192.168.20.1` 的路径：

1. 包从服务端发出，源 `10.8.0.1`，目的 `192.168.20.1`，经 wg1 到旁路由；
2. 旁路由发现目的地址不是自己（自己只有 `192.168.20.8`），按路由表从 `br-lan` 转发出去；
3. 主路由收到后回 ICMP，目的地址是 `10.8.0.1` —— **主路由路由表里没有 `10.8.0.0/24`**，回包走默认网关丢弃。

所以「服务端能 ping 通旁路由、ping 不通主路由」是必然现象，不是隧道问题。两种修法：

**方案 A：主路由加静态路由（推荐，保留真实源地址）**

```
目的网络 10.8.0.0/24    网关 192.168.20.8    接口 lan
```

**方案 B：旁路由对 LAN 方向做 SNAT（主路由无权限时用）**

不要直接开 `lan` 区域的 `masq`（会影响所有出 LAN 的转发流量），用一条定向 SNAT：

```sh
uci add firewall redirect
uci set firewall.@redirect[-1].name='wg-to-lan-snat'
uci set firewall.@redirect[-1].src='wg_zone'
uci set firewall.@redirect[-1].dest='lan'
uci set firewall.@redirect[-1].proto='all'
uci set firewall.@redirect[-1].target='SNAT'
uci set firewall.@redirect[-1].snat_ip='192.168.20.8'
uci commit firewall && /etc/init.d/firewall reload
```

代价：主路由看到的所有服务端访问源地址都是 `192.168.20.8`。

**反向访问（可选）**：`192.168.20.x` 下的设备端要主动访问 `192.168.10.0/24`，其网关是主路由 `192.168.20.1`，需要主路由再加一条 `192.168.10.0/24 → 192.168.20.8` 的静态路由。

## 7. 验证清单

在对端（旁路由）上：

```sh
wg show                     # 有 latest handshake，说明密钥与连通性 OK
ip -4 addr show wg1         # 地址 10.8.0.4/32
ip route | grep wg1         # 有 10.8.0.0/24、192.168.10.0/24
```

在服务端上：

```sh
wg show wg1                                  # peer allowed ips 含对端网段
ip route | grep 192.168.20                   # 192.168.20.0/24 dev wg1
ping -c 3 10.8.0.4                           # 对端隧道地址
ping -c 5 192.168.20.8                       # 对端 LAN 地址
ping -c 5 192.168.20.1                       # 上游主路由
```

验证结果应满足：

| 测试 | 期望 |
|---|---|
| 服务端 → `10.8.0.4` | 0% 丢包 |
| 服务端 → `192.168.20.8` | 0% 丢包 |
| 服务端 → `192.168.20.1` | 0% 丢包（已加回程路由或 SNAT） |
| 服务端 LAN 主机 → `192.168.20.1` | 0% 丢包 |

## 8. 注意事项

- 改设备端配置（含「远端子网」）会触发 `ifup wg1`，**该实例下所有设备端会短暂断连**，改完出现几秒到几十秒不通属正常，等重新握手后再判断。
- 首次 ping 可能丢 1～2 个包（握手 + 邻居学习），用 `ping -c 10` 看稳定后的丢包率。
- 服务端上 `wg show` 里对端 endpoint 显示 `127.0.0.1:端口` 是正常的：对端经 frp 接入，服务端看到的是本地转发源。
- 对端 LAN 网段不得与 `192.168.10.0/24`、`10.8.0.0/24` 或其他设备端声明的网段重叠，否则 wg-node 保存时直接拒绝。
- MTU 保持 1420；出现「ping 通但网页打不开」时先降到 1380 验证。
