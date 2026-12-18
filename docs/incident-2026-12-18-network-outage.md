# 事故记录：客户端全局接管导致设备端断网

- 日期：2026-12-18
- 影响版本：0.6.2-m6、0.6.3-m6
- 修复版本：0.6.3-m6（部分修复）、0.6.4-m6（完整修复）
- 影响范围：以 `client` 角色、`AllowedIPs` 含 `0.0.0.0/0`（全局接管）的实例
- 现象：设备端整机失联（SSH、Web、外网全部不可达），内网直连仍可 ping 通

## 1. 事故经过

### 1.1 生产环境（两次）

| 时间 | 操作 | 结果 |
|---|---|---|
| 12-17 | 删除一个全局接管实例 | 只删掉 `not from all fwmark` 规则，`suppress_prefixlength 0` 残留，主表默认路由失效，整机断网 |
| 12-18 | 导入 `0.0.0.0/0` 客户端配置，上游不可达 | 全部流量灌入死隧道，整机断网 |
| 12-18 | 重刷固件恢复 | wg-node 未再安装 |

### 1.2 测试环境（192.168.5.31）

| 时间 | 事件 |
|---|---|
| 17:25:47 | 安装并启动 0.6.3-m6 |
| 17:25:57 | 通过 `POST /api/v1/instances/import` 导入死上游配置（endpoint `10.255.255.1:51820`，AllowedIPs `0.0.0.0/0`） |
| 17:26:12 | 日志：`[wgn0] 上游 15 秒内未握手，暂不接管默认路由` |
| 17:27:02 / 17:28:02 / 17:29:02 | 每 60 秒复现一次同样的日志，说明对账反复重新下发并接管 |
| 17:28 起 | VM 的 22 / 7099 端口不可达，ARP 仍 `REACHABLE`，只有 VM 自身断网 |

### 1.3 测试环境第二次（0.6.4 部署后）

0.6.4 部署到 192.168.5.31 后，导入 `AllowedIPs = 0.0.0.0/0` 的客户端配置，上游是真实可达的 `192.168.5.5:51820`。握手成功，fail-open 正常放行并写入策略路由，随后设备端再次完全失联：ping、SSH、7099 全部不通。

这一次不是 fail-open 失效，而是接管得过于彻底——策略表里只有 default，本机内网流量也被送进了隧道。

## 2. 根因

### 2.1 主因：apply 阶段无条件接管默认路由

`applyInstance` 只判断 `RouteMode == "default"` 就直接调用 `EnsurePolicyRouting`，写入：

```text
11540: not from all fwmark 0x942 lookup 2370
11541: from all lookup main suppress_prefixlength 0
```

上游不可达时，所有未打标的 IPv4 流量——既包括本机进程自己发出的，也包括经本机转发的 LAN 流量——都会被送进死隧道，回包同样进隧道，设备端失联。

创建实例时还有一层 15 秒的 fail-open 保护，但**对账、修复、更新三条路径都不会经过它**。60 秒对账一旦判定实例“不健康”，就会重新 apply 并再次接管，保护窗口失效，断网从 15 秒变成永久。

### 2.2 诱因：直连路由被 SyncRoutes 删除，健康检查永远失败

- `SyncAddrs` 用 `RouteReplace` 补接口地址的直连路由，该路由 `proto` 是 `boot`。
- `SyncRoutes` 只按 `proto kernel` 跳过保留，于是把这条 `boot` 路由删掉。
- `instanceHealthy` 用 `RouteExists` 检查直连路由，结果永远为 false → 每 60 秒判定不健康 → 重新 `Configure(ReplacePeers)` + 重新接管。

日志中 17:27、17:28、17:29 三次重复的“15 秒内未握手”就是这条循环的直接证据。

### 2.3 历史主因：策略规则没成对删除

删除实例或切换为 `split` 时只删 `not fwmark` 规则，`suppress_prefixlength 0` 残留会让主表默认路由不再生效，表现为“隧道删了但整机还是上不了网”。

### 2.4 误判：测试环境的默认路由缺失

该 VM 的快照本身没有默认路由（`uci show network` 只有 lan，没有 wan，`ip route` 无 default）。导入前 `ip route show default` 即为空，因此“外网 Network unreachable”与 wg-node 无关，但干扰了对故障范围的判断。测试前必须先确认基线连通性。

### 2.5 主因：策略表缺少本机直连路由

`EnsurePolicyRouting` 只往策略表写了一条 `default dev wgN`。而 `not from all fwmark … lookup <table>` 这条规则对**所有**未打标记的流量生效，内网回包同样先查这张表，命中 default 后进入隧道。

包进了隧道能否回来完全取决于对端：如果对端不允许从隧道转发到 LAN（本案中 wg1 区域没有 `accept_to_lan`），包被丢弃。因为管理面（同网段 SSH/Web）的回包也走了隧道，表现就是设备端内网、SSH、Web 一并失联。

这与上游是否可达无关——**握手成功不代表数据面可用**，fail-open 只解决“没握手就不接管”，解决不了“握手成功但接管过头”。

结论：全局接管的策略表必须同时包含本机直连/内网路由，否则管理面没有逃生路径。

## 3. 修复

### 3.1 0.6.3（`4163f71`、`f24fa12`）

- 全局接管改为握手成功后才启用；15 秒内未握手则撤销。
- `ClearPolicyRouting` 按优先级 `base` / `base+1` 成对删除。
- `SyncRoutes` 只处理主表，跳过 `proto kernel`。

### 3.2 0.6.4

| 位置 | 改动 |
|---|---|
| `internal/core/service.go` | `applyInstance` 不再写入策略路由，只做清理；接管只发生在 `maybeApplyDefaultRoute` / `syncDefaultRoute` |
| `internal/core/service.go` | 对账、`Repair` 重新下发后统一走 `maybeApplyDefaultRoute`，不再有绕过 fail-open 的路径 |
| `internal/core/service.go` | `UpdateInstance` 重新下发后同样等待握手再接管 |
| `internal/wg/dev.go` | `SyncRoutes` 保留与接口地址匹配的直连路由（含 `proto boot`），修掉健康检查抖动 |
| `internal/core/service.go` | 客户端节点创建后补 `syncFirewall()`，此前导入时不会写 fw4 |

接管的前置条件统一为：`wg.Status` 中最近握手在 150 秒内。否则清除策略规则，主表默认路由保持有效。

### 3.3 0.6.5（本次）

| 位置 | 改动 |
|---|---|
| `internal/wg/dev.go` | `EnsurePolicyRouting` 写 default 前先清空策略表，再复制 `main` 表的非默认路由（内网直连、静态路由），跳过默认路由与隧道自身 |
| `internal/core/service.go` | `Status` 为客户端角色返回上级 peer 的运行态，修复卡片永远显示“未连接” |

复制后策略表形如：

```text
table 2370:
  192.168.5.0/24 dev br-lan scope link src 192.168.5.31
  172.17.0.0/16  dev docker0 scope link
  default dev wgn0
```

内网命中直连副本走本地接口，其余目标才走隧道，管理面始终保留逃生路径。

## 4. 验证

### 4.1 死上游（fail-open）

导入指向 `10.255.255.1:51820` 的 `0.0.0.0/0` 配置，跨两轮 60 秒对账：

- `ip rule` 始终只有 `local` / `main` / `default` 三条，没有 `fwmark` 与 `suppress_prefixlength`
- `ping 192.168.5.5`、`ping 223.5.5.5` 全程正常
- 日志只出现一次“上游 15 秒内未握手，暂不接管默认路由”，不再每 60 秒重复

### 4.2 两个内网开关与 SNAT

导入 `allow_upstream=1`、`lan_via_tunnel=1`、`lan_snat=1` 的客户端节点：

- fw4 同时出现 `wg_node_wgn1_to_lan`（入方向）与 `lan_to_wg_node_wgn1`（出方向）
- `inet wg_node` 生成 `ip saddr 192.168.5.0/24 oifname "wgn1" masquerade`
- `lan_subnets` 自动检测为 `["192.168.5.0/24"]`
- 全程网络正常，未接管默认路由（split + 死上游）

关闭 `lan_via_tunnel` 后：`lan_to_*` 转发与 SNAT 规则被移除，`wg_node_wgn1_to_lan` 保留。

### 4.3 真实上游下的全局接管（0.6.5）

配置：`AllowedIPs = 0.0.0.0/0`、上游 `192.168.5.5:51820`、隧道地址 `10.8.0.9/32`。

| 检查项 | 结果 |
|---|---|
| 导入 | HTTP 201，规则 `11540/11541` 出现 |
| 策略表 2370 | `192.168.5.0/24 dev br-lan` + `172.17.0.0/16 dev docker0` + `default dev wgn0` |
| 每 10 秒采样 × 6 | `GW_OK` + `NET_OK` 全部通过，SSH 全程未断 |
| 对端握手 | `latest-handshake` 有值，`transfer 1128 / 1248` 字节，隧道真实承载流量 |
| 删除实例后 | 规则清空、策略表清空、外网恢复正常 |

上游不可达时的对照（fail-open）：导入后 17 秒检查，策略规则数为 0，外网正常。

## 5. 复盘

### 5.1 做对的

- 每次设备端侧操作前备份 `/etc/config/firewall` 与 `ip rule`，并挂 90–120 秒看门狗。
- VM 快照让两次实验性故障没有波及生产路由器。

### 5.2 需要改进的

1. **默认路由是最高危资源**：任何写 `default` 路由或改 `suppress_prefixlength` 的代码，必须在“上游可达”这一前提成立后才执行。创建、对账、修复、更新四个入口要共用同一判断，不允许有旁路。
2. **健康检查必须可判定**：`instanceHealthy` 依赖的路由/地址/peer 条件要和 `SyncRoutes`/`SyncAddrs` 的保留策略一致，否则会形成“下发 → 删路由 → 判不健康 → 再下发”的死循环。本次正是这个循环把一次 15 秒保护耗尽。
3. **测试基线先行**：每次测试前记录 `ip route show default`、`ip rule show`、`ping 网关/外网`，否则无法区分“代码造成”与“环境本来如此”。
4. **编译产物要校验版本**：本次曾把 0.6.2 的二进制部署到测试机（`go build` 参数写错），导致第一轮结论失真。部署脚本应强制输出 `wg-node -version` 并与预期版本比对。
5. **客户端节点的防火墙同步**：节点创建路径漏了 `syncFirewall()`，导致导入后 zone/forwarding 不生效，直到一次更新才补上。资源创建路径与更新路径要对称。

### 5.3 后续待办

- 在主路由拓扑（有 wan）上复测：服务端 NAT、客户端全局接管、LAN 双向访问。
- 把 0.6.5 打进固件镜像，避免设备端依赖手工 scp。
- 为策略路由与 `SyncRoutes` 增加 root 环境下的集成测试（netns + 假上游），把“接管/撤销/成对清理/直连复制”固化为回归用例。
- 接管后增加连通性探测与熔断：握手成功但数据面不通时，连续探测失败自动撤销接管，避免公网长期黑洞（管理面现已由直连副本保底）。

## 6. 相关提交

| 提交 | 内容 |
|---|---|
| `f24fa12` | 策略路由成对清理，避免残留 `suppress_prefixlength` 规则导致整机断网 |
| `4b85d01` | 客户端配置导入 |
| `4163f71` | 全局接管改为握手成功后才启用 |
| 未提交 | 0.6.5：策略表复制本机直连路由、客户端运行态显示 |
| 本次 | apply 不接管、对账/修复统一 fail-open、保留直连路由、客户端创建补防火墙、两个内网开关与 LAN 出隧道 SNAT |
