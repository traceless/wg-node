# wg-node 设计文档

> 状态：草案 v0.2（待评审）
> 目标：一套代码同时运行在 Ubuntu 与 OpenWrt 上，自带 Web 端口管理 WireGuard，不依赖 LuCI / netifd / networkd。
> 仓库：`wg-node`（暂定） 二进制：`wg-node` 默认端口：`7099`

## 1. 背景与目标

### 1.1 目标

1. **单二进制、单代码库**：一个静态链接的可执行文件，在 Ubuntu（glibc）与 OpenWrt（musl）上直接运行。
2. **独立 Web UI**：自带 HTTP 服务与端口（`7099`），前端为原生 JS、无构建步骤、资源内嵌，不需要 LuCI、不需要额外 Web 服务器。
3. **直接管内核 WireGuard**：通过 netlink 创建/配置接口，不写 `/etc/config/network`，不写 netplan，不经过平台网络管理器。
4. **两种角色**：同一实例模型既支持「服务端」（对外提供接入），也支持「客户端」（连接其他服务节点）。
5. **行为一致**：同一份配置、同一套防火墙逻辑在两个平台上产生同样的结果。
6. **可运维**：备份/恢复、到期自动禁用、配置自检与修复、进程重启后状态自愈。

### 1.2 非目标

- 不做多租户 / SSO / LDAP / 邮件邀请（wg-portal 的领域）。
- 不实现用户态 WireGuard（wireguard-go）；只使用内核实现。
- 不替代 LuCI 的常规网络配置页；不接管非本工具创建的接口。
- 不做桌面/移动客户端。

### 1.3 明确的取舍

- **与 LuCI 脱钩**：本工具管理的接口不会出现在「网络 → 接口」，已获确认并接受，需在 README 明确告知。
- **与现有 `luci-app-wgmanager` 完全独立**：不读取、不迁移其 UCI 配置，两者可并存（接口名不同）。旧插件继续在 OpenWrt 上保留。

## 2. 架构

```
                         ┌──────────────────────────────────────────┐
   浏览器 ──:7099──────▶ │ wg-node（单进程，静态二进制）              │
                         │                                          │
                         │  http/         REST + 内嵌前端(embed)      │
                         │  api/          鉴权、请求校验、统一错误     │
                         │  core/         业务：实例、对端、地址池、    │
                         │                到期、备份、自检            │
                         │  wg/           netlink 封装（接口/peer/路由）│
                         │  fw/           nft 表生成与应用            │
                         │  store/        JSON 配置读写（原子替换）    │
                         │  sched/        内置定时器（到期/对账/重连）  │
                         │  platform/     OpenWrt / Debian 差异隔离   │
                         └──────────────────────────────────────────┘
                                  │                  │
                         OpenWrt: procd +      Ubuntu: systemd +
                         /etc/hotplug.d/iface  networkd-dispatcher
```

### 2.1 模块划分

| 目录 | 职责 | 平台相关 |
|---|---|---|
| `cmd/wg-node` | 入口：解析参数、加载配置、启动 HTTP 与调度器 | 否 |
| `internal/http` | 路由、鉴权中间件、静态资源服务 | 否 |
| `internal/api` | 请求/响应 DTO、参数校验、错误码 | 否 |
| `internal/core` | 实例与对端业务规则（地址分配、网段校验、导出配置文本、备份校验） | 否 |
| `internal/wg` | netlink/rtnl 封装：建接口、设私钥与端口、增删 peer、地址、路由、MTU | 否 |
| `internal/fw` | 由期望态生成完整 nft 脚本并原子应用 | 否 |
| `internal/store` | `config.json` 读写、schema 版本、原子写入（tmp + rename）、0600 | 否 |
| `internal/sched` | 定时任务：到期检查（30s）、状态对账（60s）、endpoint/DNS 刷新 | 否 |
| `internal/platform` | 启动参数、路径、能力探测、外部命令定位 | **是** |
| `web/` | 前端源码与静态资源（`go:embed`，无构建） | 否 |

### 2.2 关键设计决策

| 编号 | 决策 | 理由 |
|---|---|---|
| D1 | Go，`CGO_ENABLED=0` 静态编译 | 交叉编译一条命令；无 libc 依赖，musl/glibc 通吃；`wgctrl` 成熟 |
| D2 | 接口由 netlink 自管 | 两平台内核 API 完全一致，唯一能真正「一套代码」的路径 |
| D3 | 防火墙写独立的 `inet wg_node` 表 | 不碰 fw4 zone / ufw / iptables；nft 语法两平台一致；避免 zone 依赖 netifd 映射 |
| D4 | 配置存 `/etc/wg-node/config.json` | 不引入数据库（SQLite 增加体积与并发复杂度）；配置量小，全量原子替换足够 |
| D5 | 单进程 + 内置调度器 | 无 cron / systemd timer 依赖；OpenWrt 上零额外进程 |
| D6 | 前端原生 JS、无构建、内嵌 | 页面功能有限，避免 Node 构建链；静态文件直接 `embed` |
| D7 | 接口名统一前缀 `wgn`（如 `wgn0`） | 与用户手工创建或旧插件的 `wg0/wg1` 明确区分，避免误接管；实例名即接口名，受 15 字符上限约束，业务含义用 `description`（备注，≤40 字，仅展示、不参与下发）表达 |
| D8 | 实例带 `role` 字段（`server` / `client`） | 两类角色共用同一套接口/防火墙/对账逻辑，schema 从 v1 起预留，避免后期迁移 |

## 3. 配置与数据模型

### 3.1 文件布局

```
/etc/wg-node/config.json      # 主配置（0600，含 schema 版本）
/var/lib/wg-node/backup/      # 备份文件（可选自动备份）
                              # 运行日志写 stdout，由平台收集：OpenWrt 进 procd/logd
                              # 内存环形缓冲（log_size，默认 512KB），不落盘
```

### 3.2 JSON 结构

```json
{
  "version": 1,
  "server": {
    "listen": "0.0.0.0:7099",
    "auth": { "user": "admin", "pass_hash": "$argon2id$..." },
    "tls": { "enabled": false, "cert": "", "key": "" }
  },
  "instances": [
    {
      "name": "wgn0",
      "role": "server",
      "enabled": true,
      "private_key": "…",
      "listen_port": 51820,
      "address4": "10.8.0.1/24",
      "address6": "fd00:8::1/64",
      "mtu": 1420,
      "dns": "1.1.1.1",
      "endpoint": "vpn.example.com",
      "nat": true,
      "allow_router": true,
      "isolate_clients": false,
      "clients": [
        {
          "id": "c_7f3a…",
          "name": "phone",
          "public_key": "…",
          "private_key": "…",
          "preshared_key": "…",
          "address4": "10.8.0.2",
          "address6": "fd00:8::2",
          "client_allowed_ips": "0.0.0.0/0",
          "client_dns": "",
          "client_mtu": "",
          "remote_subnets": ["192.168.10.0/24"],
          "expires": 1798732799,
          "disabled": false
        }
      ]
    },
    {
      "name": "wgn1",
      "role": "client",
      "enabled": true,
      "private_key": "…",
      "address4": "10.9.0.5/24",
      "address6": "fd00:9::5/64",
      "mtu": 1380,
      "dns": "192.168.5.1",
      "failover_check": "",
      "peer": {
        "name": "office",
        "public_key": "…",
        "preshared_key": "…",
        "endpoint": "vpn.example.com:51820",
        "allowed_ips": ["0.0.0.0/0", "::/0"],
        "keepalive": 25,
        "route_mode": "policy"
      }
    }
  ]
}
```

约束：

- `role=server` 时 `address4` 仅支持 `/24`（设备端地址池按 /24 计算），`address6` 仅支持 `/64`。
- `role=client` 时 `address4/6` 为任意合法 CIDR（由服务端分配），`allowed_ips` 支持任意列表。
- 私钥只存本机，导出设备端配置时使用；文件权限 `0600`。
- `version` 用于将来做 schema 迁移。

## 4. 数据面实现

### 4.1 接口生命周期（两种角色共用）

| 操作 | 实现 |
|---|---|
| 创建 | `rtnl` 新建 `wgn0`，类型 `wireguard`；已存在则复用（幂等） |
| 配置下发 | `wgctrl.ConfigureDevice()`：**整设备端期望态替换**，内核按差异增量更新（等价 `wg syncconf`，不重建接口、不断流） |
| 地址 | `rtnl.AddrAdd/AddrReplace/AddrDel`；期望态对比后增删 |
| 路由 | 服务端：`remote_subnets` → `scope link` 路由；客户端：`allowed_ips` → 按 `route_mode` 处理（见 4.3） |
| MTU | `rtnl.LinkSetMTU` |
| 启停 | `LinkSetUp/Down`；`enabled=false` 时下线但保留配置 |
| 删除 | 删链路即自动清理地址与 peer |

**关键收益**：`ConfigureDevice` 是原子替换语义，改端口、改 MTU、改 peer 都不需要拆接口，彻底消除现有 wgmanager 里 `ifup` 导致的全体重连。

### 4.2 启动自愈（reconcile）

进程启动与每 60 秒各执行一次：

1. 读配置 → 生成期望态（接口、地址、peer、路由、nft 表）。
2. 读实际态（netlink dump + `nft list`）。
3. 差异应用；失败记录 `last_error` 并在 API 暴露。
4. 设备端缺失则重建（覆盖「重启后未创建」「被外部删除」）。

客户端节点额外：每 30 秒检查最近握手时间，超过阈值（如 180s）则重新解析 endpoint 并 `ConfigureDevice` 刷新，避免 DDNS 变更后长期失联。

### 4.3 客户端模式的路由处理

这是客户端模式唯一的实质性难点。三种 `route_mode`：

| 模式 | 行为 | 适用 |
|---|---|---|
| `split` | 只把 `allowed_ips` 里的网段加为 `dev wgnN` 路由，不动默认路由 | 分流（只走内网/特定网段） |
| `policy`（默认） | 用 `fwmark` + 独立路由表：`ip rule fwmark 0xca6c lookup 51820`，隧道默认路由放独立表 | 全量接管且保留原有默认路由，避免环路 |
| `default` | 直接替换默认路由（简单但需手动保证 endpoint 的 host 路由走原网关） | 单出口场景 |

`policy` 模式要点（与 `wg-quick` 的做法一致）：

1. 设备端设 `fwmark = 0xca6c`，WireGuard 自身发出的加密包带该标记；
2. `ip rule add not fwmark 0xca6c table 51820` + `ip rule add table main suppress_prefixlength 0`；
3. 表 `51820` 内放 `allowed_ips` 对应的默认路由；
4. 这样「业务流量走隧道、隧道自身的 UDP 包走真实网关」，不需要手工给 endpoint 加 host 路由。

相关内核依赖：`CONFIG_IP_MULTIPLE_TABLES`、`CONFIG_IP_ADVANCED_ROUTER`（OpenWrt 与 Ubuntu 默认都有）。

### 4.4 客户端模式的 DNS

平台差异最大的一处，采用「可关、默认不动」策略：

| 平台 | 处理 |
|---|---|
| OpenWrt | 可选：往 `dhcp.@dnsmasq[0].server` 追加，或写 `/tmp/resolv.conf.d/` 并由 netifd 消费；默认**不改**，仅在页面提示 |
| Ubuntu | 可选：`resolvectl dns <iface> <addr>` 或写 `/etc/resolv.conf`；默认**不改** |

第一阶段只做「展示与提示」，DNS 接管作为后续可选项，避免在路由器上打乱 dnsmasq 上游。

## 5. 防火墙

### 5.1 表结构（示意）

```
table inet wg_node {
    chain input      { iifname "wgn0" udp dport 51820 accept }        # 服务端放行
    chain forward    { iifname "wgn0" accept / drop }                  # 转发与隔离
    chain postrouting{
        ip saddr 10.8.0.0/24 oifname != "wgn0" masquerade              # 服务端 NAT
        ip saddr <LAN 网段> oifname "wgn1" masquerade                  # 客户端模式：LAN 走隧道
        iifname "wgn1" ip daddr <LAN 网段> masquerade                   # 客户端模式：上级访问内网
    }
}
```

- 服务端角色：input 放行监听端口，forward 处理设备端互访与出网，postrouting 做 tunnel→WAN 的 SNAT。
- 客户端角色：开启「LAN 经隧道出网（自动 SNAT）」后，按 `lan_subnets` 精确匹配追加
  `<LAN 网段> oifname <隧道口> masquerade`。网段留空表示自动探测：每次应用防火墙时按
  当前接口重算，排除默认路由接口（WAN）与容器/虚拟接口（docker/veth/tun/tap…），且结果
  **不落盘**，避免网段变化后规则滞后。是否走隧道由 peer 的 `AllowedIPs` 决定，该开关只
  影响源地址是否改写；`allow_router` 语义此时表示「是否接受来自隧道对端访问本机」。
  探测是**排除法**（命名即判别依据），收录后按地址所在 **/24** 归并：多 LAN（`br-lan1`、
  `lan_2`…）都会覆盖，但 `/16`、`/23` 的大网段只覆盖地址所在的那个 /24，需要手工填完整网段。
  默认路由口若登记为 UCI `network.lan` 则保留为 LAN（旁路由场景），否则视为 WAN。
- 客户端角色反方向：`allow_upstream`（「允许上级访问本机与内网(SNAT)」）开启时，放行与 SNAT
  一并生效，追加 `iifname <隧道口> + <LAN 网段> → masquerade`，把上级访问本机内网的源地址改写为
  本机 LAN 地址。按**入接口**匹配而非源地址：从隧道进来的既有上级 `10.x`，也有同网段其他设备端，
  只匹配本机隧道地址会漏掉这些转发流量。旁路由形态下内网主机的网关不是本机，没有隧道网段回程路由，缺少这条规则
  就表现为「能 ping 通旁路由、ping 不通同网段主路由」。主路由模式下回程天然经过隧道，该规则
  冗余但无害；该开关不提供「只放行不改写」的组合，需要保留真实源地址时改为上游加静态路由。
- 不使用 zone 级 `masq`：zone masq 按出接口无条件改写源地址，会把「隧道进来又转发出去」
  的流量一起改写，无法按源网段精确控制；独立表里的显式规则还可带 comment 便于排障。

### 5.2 应用方式

- 每次配置变化：由期望态生成**完整** nft 脚本 → `nft -f -`（原子替换整表，无中间态）。
- 仅依赖 `nft` 与内核 `nf_tables`；OpenWrt（fw4 自带 nft）与 Ubuntu（`nftables` 包）都满足。
- 不使用 `iptables`、不写 `/etc/nftables.d`、不改 `/etc/config/firewall`、不动 ufw 规则。

## 6. HTTP API

### 6.1 约定

- 前缀 `/api/v1`；JSON；错误统一 `{"error":{"code":"…","message":"…"}}`。
- 鉴权：`Authorization: Bearer <token>`；Web UI 用登录换取会话 cookie。
- 静态资源：`/` 返回内嵌前端；`/assets/*` 为 JS/CSS。

### 6.2 端点

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/v1/instances` | 实例列表（角色、运行状态、对端数） |
| POST | `/api/v1/instances` | 新建实例（`role` + `name`，自动分配网段/端口） |
| DELETE | `/api/v1/instances/{name}` | 删除实例及其对端与防火墙规则 |
| GET | `/api/v1/instances/{name}` | 设置 + 对端列表 |
| PUT | `/api/v1/instances/{name}` | 更新设置（增量生效，不断流） |
| POST | `/api/v1/instances/{name}/clients` | 服务端：新增设备端，返回 `.conf` |
| PUT | `/api/v1/instances/{name}/clients/{id}` | 服务端：编辑设备端 |
| DELETE | `/api/v1/instances/{name}/clients/{id}` | 服务端：删除设备端 |
| POST | `/api/v1/instances/{name}/clients/{id}/toggle` | 服务端：启用/禁用 |
| GET | `/api/v1/instances/{name}/clients/{id}/config` | 服务端：导出 `.conf` |
| POST | `/api/v1/instances/{name}/clients/import` | 服务端：从 `.conf` 导入 |
| PUT | `/api/v1/instances/{name}/peer` | 客户端：设置上游节点（公钥/endpoint/psk/allowed_ips/keepalive） |
| GET | `/api/v1/instances/{name}/status` | 握手、流量、在线状态、最近 endpoint |
| POST | `/api/v1/instances/{name}/reconnect` | 客户端：立即重连（重解析 DNS + 刷新 peer） |
| GET/POST | `/api/v1/instances/{name}/backup` | 导出/恢复 JSON 备份 |
| GET | `/api/v1/system` | 版本、平台、内核信息 |
| POST | `/api/v1/system/check` \| `/repair` | 自检 / 一键修复 |

## 7. 前端

- 形态：单页应用，原生 ES module，**无构建步骤**；静态文件与 JS 通过 `go:embed` 打进二进制。
- 页面结构：顶部实例切换（含角色标识），左侧导航（概览/服务器设置/设备端/上游节点/系统），表格 + 弹窗表单，复用现有 wgmanager 的交互形态。
- 二维码：前端纯 JS 生成（Canvas/SVG），不依赖 LuCI 的 `uqr`。
- 语言：简中 / English，跟随 `Accept-Language`，可手动切换（文案集中在 `web/i18n.js`）。
- 轮询：状态接口 5 秒一次；`document.hidden` 时暂停。

## 8. 平台适配层

| 能力 | OpenWrt | Ubuntu |
|---|---|---|
| 启动 | `/etc/init.d/wg-node`（procd，`respawn`） | `wg-node.service`（`Restart=always`） |
| 网卡事件 | `/etc/hotplug.d/iface/90-wg-node` | `networkd-dispatcher/routable.d` 或 udev |
| 配置路径 | `/etc/wg-node/` | 同 |
| 依赖 | `kmod-wireguard`、`nftables`、`kmod-nf-nat` | `wireguard`（内核内置）、`nftables` |
| 打包 | apk（静态二进制，~13MB） | deb（`/usr/bin/wg-node` + unit） |
| 能力探测 | `nft` 可执行、`nf_tables` 可用、策略路由支持 | 同 |

平台差异集中在：**init 脚本、hotplug 钩子、包描述**三处，业务代码零分叉。

### 8.1 OpenWrt 打包与安装

仓库根目录同时提供两个 feed 包目录，二者都从 `feeds/wgnode` 取源码/资源：

- `wg-node/`：守护进程包（`Makefile` + `files/`），由 OpenWrt 的 golang 工具链在固件树内直接编译，不再预置二进制。
- `luci-app-wg-node/`：LuCI 管理页面包（JS 视图，`LUCI_PKGARCH:=all`），依赖 `+wg-node`。

```sh
# 1) 固件树的 feeds.conf.default 增加
src-git wgnode https://github.com/traceless/wg-node.git;master

# 2) 拉取并安装到 package/feeds
cd <buildroot>
./scripts/feeds update wgnode
./scripts/feeds install wg-node luci-app-wg-node

# 3) 编译成 apk/ipk（Go 源码取自 feeds/wgnode）
make package/wg-node/compile V=s
make package/luci-app-wg-node/compile V=s

# 4) 安装后启用
/etc/init.d/wg-node enable
/etc/init.d/wg-node start
```

`wg-node/Makefile` 通过 `WG_SRC=$(TOPDIR)/feeds/wgnode` 读取源码，因此包**不能**
单独拷贝到 `package/` 下编译；本地迭代时改完代码执行 `./scripts/feeds update -i wgnode`
或重新 `feeds install` 即可。

- 安装内容（`wg-node`）：`/usr/bin/wg-node`、`/etc/init.d/wg-node`（procd，`respawn 3600 5 5`）、`/etc/config/wg-node`、`/etc/hotplug.d/iface/90-wg-node`、空目录 `/etc/wg-node/`
- 依赖：`kmod-wireguard`、`nftables`、`kmod-nf-nat`、`kmod-nf-conntrack`
- 首次启动生成随机管理口令（16 字符 Base32，80 位熵），明文只打印一次到日志
  （`logread | grep 已生成管理口令`）；仍在使用历史固定口令 `123456` 时自动轮换。Web 端口 `7099`
- 配置与备份在 `/etc/wg-node/`，随 sysupgrade 保留

#### 8.1.1 LuCI 管理页面（luci-app-wg-node）

页面位于「网络 → wg-node」，只做工程化集成，实例/客户端等业务操作仍在自带面板完成：

| 区域 | 能力 |
|---|---|
| 服务状态 | 顶部显示运行状态（`init running`，禁用时显示「已禁用」），标题旁以小字灰体显示 `wg-node -version`，10 秒轮询 |
| 服务配置 | 「启动服务」勾选框、端口（固定监听 `0.0.0.0`，默认 `7099`）；「保存并应用」同时保存启用状态与端口并 `restart`，「重启」只重启服务；下方「免密跳转」按 10 分钟窗口生成临时令牌链接，支持一键打开与复制 |
| 实例概览 | 解析 `/etc/wg-node/config.json`，展示名称/角色/启用/端口/对端设备数，并用 `luci-rpc getNetworkDevices` 判断接口是否已创建 |
| 依赖自检 | 顶部状态行下方显示 `nftables`、`WireGuard`、`fw4` 是否正常，随 10 秒轮询刷新 |
| 服务日志 | ubus `log.read`（`lines=1000, stream=false, oneshot=true`）取 logd 环形缓冲，过滤 `wg-node` 后显示最后 200 行；源码是 logd 内存环形缓冲（`log_size`，默认 512KB），不落盘，越早的日志会被滚掉 |

监听地址在 init 脚本中通过 `config_load wg-node` 读取，以 `-listen` 参数覆盖
`config.json` 里的 `server.listen`，因此 UCI 是 OpenWrt 上的唯一权威来源；直接改
`config.json` 的 `server.listen` 仅在不使用 UCI 配置时生效。

实例级「停用」（面板按钮或 `POST /api/v1/instances/{name}/toggle`）只把接口置 DOWN、
清除该实例的策略路由，并撤掉它对应的 fw4 zone/forwarding 与 nft 规则；接口本身、私钥、
peer、端口与 ifindex 全部保留，重新启用时直接复用，不做删除重建。删除接口只发生在
「删除实例」动作上。

禁用语义（OpenWrt）：`/etc/rc.d/S95wg-node` 由包 postinst 常驻（镜像构建时也写入
rootfs），是否启动只由 `/etc/config/wg-node` 的 `enabled` 决定，init 脚本与
`/etc/hotplug.d/iface/90-wg-node` 都检查它。LuCI 用「启用服务」勾选框 +
「保存并应用」：写 `enabled` 并 commit 后执行 `restart`——启用时拉起进程；禁用时
`restart` 的停止阶段会把 wgn 接口置为 DOWN、撤销 fw4 段与独立 nft 表，因此隧道立即
关闭；接口本身保留，重新启用时直接复用（不重建、不重新分配端口）。重启后也不会被
iface 热插拔的 `-once` 重新拉起。

#### 8.1.2 携带临时令牌免密跳转

登录 LuCI 后，页面可生成带临时令牌的跳转链接，直接进入面板：

1. 令牌由服务端按 10 分钟时间窗口派生：
   `<窗口号>.<hex(HMAC-SHA256(server.token, "login:<窗口号>"))[:16]>`；
   `wg-node -login-token` 打印当前令牌，LuCI 通过 `fs.exec` 获取，浏览器不接触 `server.token`；
2. 面板启动时解析 `location.hash`，调用 `POST /api/v1/login/token` 校验（接受当前与上一窗口，
   恒定时间比较），成功后种下与口令登录相同的 `wgn_session` Cookie；
3. 立即用 `history.replaceState` 抹掉地址栏中的令牌，再进入正常渲染。

令牌每 10 分钟轮换，链接最长约 20 分钟可用（窗口末尾生成时）。`login/token` 只接受这种
临时令牌，静态 `server.token` 仅用于 Bearer API 调用。令牌只经 URL fragment 传递，不会
进入服务端访问日志；日志与前端代码中均不打印令牌。


## 9. 安全

- 默认监听 `0.0.0.0:7099`；首次启动生成随机口令并打印到日志，登录后可在「系统」页修改。
- 口令存储 `argon2id`；新口令长度 8–128 位且不能与原口令相同；会话 cookie `HttpOnly`、
  `SameSite=Strict`、可选 `Secure`。
- 登录失败按来源 IP 计数：连续 5 次错误冻结 10 分钟（`429` + `Retry-After`），成功即清零；
  计数在内存中，进程重启清零。每次失败与冻结都会写日志。
- 可选 TLS：自签证书由工具生成（`/etc/wg-node/tls/`）。
- 单管理员角色；写操作记审计日志。
- 备份文件含私钥，导出时前端明确提示。
- 访问令牌分两类：静态 `server.token` 等价于管理员凭据，仅用于 Bearer API；LuCI 免密跳转
  使用按 10 分钟窗口派生的临时令牌。两者都只经请求头或 URL fragment 传递，不打印到日志。

## 10. 资源预算

| 指标 | 目标 |
|---|---|
| 二进制（strip + `-trimpath`） | ≤ 15 MB |
| 常驻内存（空载） | ≤ 30 MB |
| 进程数 | 1 |
| OpenWrt overlay 占用 | ≤ 15 MB（可选包，不进默认镜像） |

## 11. 里程碑

### 实现进度

| 阶段 | 状态 | 说明 |
|---|---|---|
| M1 后端骨架 | 完成 | Debian（私有 netns）实测：建实例、加设备端、禁用/启用、到期禁用、重启对账 |
| M2 防火墙 | 完成 | 已在私有 netns 内核对 UDP 放行 / NAT / 隔离 / 停用清理规则；真实连通性待设备端验证 |
| M3 前端 | 完成 | 原生 ES module + Tabler 卡片式 + 暗/亮主题；会话登录；二维码前端生成；真机浏览器验证待做 |
| M4 OpenWrt 适配 | 完成 | XR30 实测：apk 安装/升级、procd 守护、重启对账、自动避让已有 wg 实例、nft 规则生效 |
| M5 运维能力 | 未开始 | |
| M6 客户端模式 | 未开始 | schema 已预留 `role` / `peer` |
| M7 LuCI 集成 | 完成 | `luci-app-wg-node`：服务开关/自启、监听设置、令牌免密跳转、实例概览、依赖自检、服务日志 |


| 阶段 | 内容 | 验收 |
|---|---|---|
| M1 | 后端骨架：配置存储、netlink 实例/peer 增删改、状态、reconcile | Ubuntu 上建实例、加 peer、手机可连；重启进程连接不断 |
| M2 | 防火墙：UDP 放行、NAT、隔离 | 客户端可上网；隔离生效；`fw4 reload` 后规则仍在 |
| M3 | API + 前端 parity（服务端角色） | 页面完成全部日常操作，对齐现有 wgmanager |
| M4 | OpenWrt 适配：静态编译、procd、hotplug、apk | XR30 上功能与 Ubuntu 一致 |
| M5 | 运维：备份恢复、到期调度、自检修复、日志 | 断网/重启/误删接口后自愈 |
| M6 | 客户端模式：上游节点、`route_mode`（split/policy/default）、握手监控与重连 | 能作为客户端接入外部节点；全量接管不产生环路 |

## 12. 客户端模式难度评估

| 部分 | 难度 | 说明 |
|---|---|---|
| 接口与 peer 配置 | 低 | 与服务端共用 `ConfigureDevice`，只是 peer 由本工具自己填写 |
| split 路由（只走指定网段） | 低 | `allowed_ips` → `route add dev wgnN`，逻辑与服务端对端网段相同 |
| 全量接管（`policy` + fwmark） | **中** | 需要独立路由表与 `ip rule`，且要处理策略路由的清理与幂等；这是唯一需要新写的路由逻辑 |
| DNS 接管 | **中** | OpenWrt（dnsmasq 上游）与 Ubuntu（resolved）差异大，建议一期只提示不改 |
| 断线重连 / endpoint 漂移 | 低 | 握手超时 → 重解析 DNS → 刷新 peer，调度器里加一条任务 |
| 与服务端实例并存 | 低 | 接口名不同（`wgn0`/`wgn1`），防火墙按接口区分，互不影响 |

结论：**基础客户端模式（split 路由 + 单上游 + 握手监控）工作量明显小于服务端；全量接管多出的成本集中在策略路由与 DNS 两处，且都可以延后。** 建议 schema 从 v1 就带 `role` 与 `peer`，M6 再实现，避免后期改数据结构。

## 13. 风险与待确认

| 项 | 说明 |
|---|---|
| 接口不可见于 LuCI | 自管接口的固有代价，README 需写清 |
| 与旧插件并存 | 旧插件用 `wg0/wg1`，本工具用 `wgn*`；不可管理同一接口 |
| 二进制体积 | Go 静态约 13–15MB；若不可接受再评估 Rust |
| 仓库名 | `wg-node` 暂定（备选 `wg-deck`、`wg-console`） |
| IPv6 | 隧道内支持；NAT66 出网不在本期范围 |
| 客户端模式 DNS | 一期不做接管，仅提示 |

## 14. 与现有 wgmanager 的关系

- 现有 `luci-app-wgmanager` 继续维护，OpenWrt 上可继续使用。
- 本工具**不读取**其 UCI 配置；迁移方式为「导出客户端 `.conf` → 在新工具中导入」，服务端设置手工重建。
- 两者可同时安装，但不得使用同一接口名。
