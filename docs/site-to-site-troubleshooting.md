# WireGuard 站点互通排障手册

- 状态：示例整理，来源于实际站点故障复盘
- 关联组件：wg-node、`wireguard-tools`、fw4
- 适用场景：对端 OpenWrt 已接入服务端，但服务端访问不到对端地址（对端路由器本身 / 对端 LAN 主机 / 上游主路由）

## 1. 排查总原则

「握手成功」不等于「数据面可用」。WireGuard 的握手包不受 `AllowedIPs` 过滤，防火墙也不拦本机发出的包，所以能同时出现：

- `wg show` 显示 latest handshake 正常、keepalive 正常；
- 服务端发包有去无回。

判定必须落在**抓包 + 路由 + 防火墙**三件事上，按下面 6 层从下往上查，每层都有明确的「停在这里还是继续往上」的信号。

## 2. 六层排查模型

### L0 隧道是否活着（不需要对端权限）

```sh
wg show wg1
wg show wg1 transfer          # 隔 25~30s 再看：receive 字节在增长说明对端 keepalive 正常
```

判读：
- 无 latest handshake 或长时间不更新 → 密钥 / Endpoint / UDP 通路问题，先解决连通性；
- 有握手、receive 持续增长 → 对端在线且隧道数据面活着，继续 L1。

### L1 服务端是否有去程路由

```sh
ip route | grep wg1
ip route get 192.168.20.1
```

期望：`192.168.20.0/24 dev wg1 scope link`，`ip route get` 输出 `dev wg1 src 10.8.0.1`。

异常与处理：
- 没有该网段路由 → wg-node 里该设备端的「远端子网」没填或填错；
- 走的是 WAN 或 default → 网段重叠或被更精确路由抢占。

### L2 服务端是否真的把包发出去了

```sh
tcpdump -Uni wg1 -c 30 icmp
```

> 必须加 `-U`（无缓冲），否则后台抓包被 kill 时缓冲区丢失，会误判成「抓不到包」。

期望：能看到 `10.8.0.1 > 目标: ICMP echo request`。

- 看不到 → 包没进 wg1，回到 L1 查路由 / 确认是否被策略路由或 fwmark 影响；
- 看得到、但一个 reply 都没有 → 问题在对端，继续 L3。

典型现场：

```
IP 10.8.0.1 > 192.168.20.1: ICMP echo request, id 22695, seq 0
...（5 个 request，0 个 reply）
```

### L3 对端是否收到 / 在哪一层被丢（需要在对端执行）

```sh
tcpdump -ni wg1 icmp      # 对端隧道接口名按实际
tcpdump -ni br-lan icmp and host 10.8.0.1
```

判读表：

| 现象 | 位置 | 结论 |
|---|---|---|
| 对端 wg1 上**看不到** request | WireGuard 层 | 对端 `[Peer] AllowedIPs` 未包含 `10.8.0.0/24`，源 `10.8.0.1` 被 cryptokey 静默丢弃 |
| wg1 看得到、br-lan 看不到 | 对端 netfilter | 入站被 zone `input` 丢弃（目标是路由器本机），或转发被 `forward` 丢弃（目标是 LAN 主机） |
| br-lan 看得到 request、无 reply | 上游设备端 | 上游不认识 `10.8.0.0/24`，回程路由缺失（旁路由场景），见 L5 |

### L4 对端防火墙区域策略（最高频根因）

```sh
uci show firewall | grep -E "name=|network|input=|forward=|masq"
nft list chain inet fw4 input
```

判读：
- 输出里完全没有 `wg1` → 接口未加入任何区域，命中 `defaults input REJECT` 的兜底丢弃；
- 有 `wg1` 但所属区域 `input='REJECT'` / `forward='REJECT'` → 这就是根因。

典型现场即可直接定位：

```
firewall.@zone[3].name='wg_zone'
firewall.@zone[3].input='REJECT'
firewall.@zone[3].forward='REJECT'
firewall.@zone[3].network='wg1'
```

修复（用名字定位，避免 `@zone[3]` 索引变动）：

```sh
SID=$(uci show firewall | sed -n "s/^\(firewall\.@zone\[[0-9]*\]\)\.name='wg_zone'$/\1/p")
uci set $SID.input='ACCEPT'
uci set $SID.forward='ACCEPT'
uci commit firewall && /etc/init.d/firewall reload
```

### L5 转发规则与 NAT / 回程路由

```sh
uci show firewall | grep forwarding -A2
```

必须有 `lan → wg_zone` 与 `wg_zone → lan` 两条。缺 `wg_zone → lan` 的表现是：能 ping 通对端路由器本身，ping 不通对端 LAN 下的主机。

旁路由形态（对端 LAN 与主路由同网段）还有第二段问题：

- 现象：服务端能 ping 通对端 LAN 地址（如 `192.168.20.8`），但 ping 不通同网段的主路由（`192.168.20.1`）；
- 根因：主路由收到源 `10.8.0.1` 的包，回包时路由表没有 `10.8.0.0/24`；
- 解决：主路由加静态路由 `10.8.0.0/24 → 192.168.20.8`，或在旁路由做定向 SNAT（见接入教程第 6 节）。

### L6 应用层（ping 通但业务不通）

- MTU：`ping` 小包通、大包/网页不通 → 对端 `mtu 1420`，必要时降到 1380 复测；
- DNS：全量出口形态下 `.conf` 的 `DNS =` 在 OpenWrt 无效，需要单独配置 dnsmasq 上游；
- 服务监听：对端目标主机只监听在特定接口 / 防火墙拦了 TCP 端口。

## 3. 症状 → 根因速查表

| 症状 | 根因 | 处理 |
|---|---|---|
| 握手正常，服务端 ping 对端**隧道地址**就不通 | 对端 zone `input REJECT`；或对端 `AllowedIPs` 缺 `10.8.0.0/24` | L4 / L3 判定后修 |
| 对端能访问服务端，服务端不能访问对端 | 对端 `AllowedIPs` 缺隧道网段（入站被过滤） | 补 `10.8.0.0/24` |
| 服务端能 ping 通对端路由器，不能访问对端 LAN 主机 | 缺 `wg_zone → lan` 转发 | 补 forwarding |
| `uci` 里有 `wg_node_*` 段，但 `nft` 里没有对应链，LAN 不通 | 运行态 fw4 落后于 uci（快照恢复、手工刷新 nft） | `/etc/init.d/firewall reload`，wg-node 对账也会自动重载 |
| 能 ping 通对端旁路由，ping 不通同网段主路由 | 上游缺少 `10.8.0.0/24` 回程路由 | 静态路由或对端 SNAT |
| 改完配置瞬间全断，几十秒后恢复 | 修改设备端触发 `ifup wg1` 重建实例 | 等重握手，勿在瞬态下判断 |
| 首次 ping 丢包，之后 0% | 握手 / 邻居学习瞬态 | 用 `ping -c 10` 复测 |
| ping 通但 TCP/网页不通 | MTU 分片、DNS 未配、端口被拦 | 降 MTU、查 DNS 与监听 |

## 4. 服务端自查命令清单（可直接粘贴）

```sh
# 1. peer 配置
uci show network | grep -A8 'wireguard_wg1'

# 2. 隧道与 peer 状态
wg show wg1

# 3. 路由
ip route | grep wg1
ip route get 192.168.20.1

# 4. 防火墙区域与转发
nft list ruleset | grep -n wg1

# 5. 抓包定位
tcpdump -Uni wg1 -c 30 icmp
```

正常状态参考：

```
# ip route
192.168.20.0/24 dev wg1 scope link

# ip route get 192.168.20.1
192.168.20.1 dev wg1 src 10.8.0.1 uid 0

# nft（以 fw4 实际链名为准，wg-node 通过 zone + forwarding 放行）
chain forward {
	iifname "wg1" accept
	oifname "wg1" accept
}
```

## 5. 排查纪律

1. 先确认「包有没有出去」，再怀疑对端，避免在两端来回猜。
2. 抓包一定用 `-U`，`-c N` 配合固定包数，避免缓冲丢数据造成误判。
3. 改完配置等 30～60 秒再测，`ifup` 瞬态会造成 100% 丢包的假象。
4. 一次只改一个变量（先让 ping 通，再谈转发与互访），否则无法归因。
5. 结论要落到具体层（wg 层 / netfilter / 路由），而不是「不通」。
