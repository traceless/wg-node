package core

import (
	"errors"
	"fmt"
	"net"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/traceless/wg-node/internal/fw"
	"github.com/traceless/wg-node/internal/store"
	"github.com/traceless/wg-node/internal/wg"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// Issue 是一条自检结果。
type Issue struct {
	Level   string `json:"level"`   // error | warning
	Code    string `json:"code"`    // 机器可读的标识
	Scope   string `json:"scope"`   // 实例名或 system
	Detail  string `json:"detail"`  // 面向人的说明
	Fixable bool   `json:"fixable"` // 能否一键修复
}

// Check 对比配置与内核实际状态，返回全部问题。
func (s *Service) Check() []Issue {
	cfg := s.st.Snapshot()
	out := []Issue{}

	if !fw.Available() {
		out = append(out, Issue{Level: "warning", Code: "firewall_unavailable", Scope: "system",
			Detail: "未检测到 nft 命令，防火墙规则不会应用"})
	}

	out = append(out, checkSystem()...)

	known := map[string]bool{}
	for _, i := range cfg.Instances {
		known[i.Name] = true
		out = append(out, checkInstance(i)...)
	}

	managed, err := wg.ListManaged()
	if err == nil {
		for _, name := range managed {
			if !known[name] {
				out = append(out, Issue{Level: "warning", Code: "orphan_iface", Scope: name,
					Detail: "内核里存在本工具命名规则下的接口，但配置中已无该实例", Fixable: true})
			}
		}
	}
	return out
}

func checkInstance(i store.Instance) []Issue {
	var out []Issue

	// 客户端配置自身的合法性问题（不可自动修复）
	seenAddr := map[string]string{}
	for _, cl := range i.Clients {
		if _, err := wgtypes.ParseKey(cl.PublicKey); err != nil {
			out = append(out, Issue{Level: "error", Code: "bad_pubkey", Scope: i.Name,
				Detail: fmt.Sprintf("客户端 %s 的公钥非法", cl.Name)})
		}
		if cl.Address4 != "" {
			if !inSubnet(i.Address4, cl.Address4) {
				out = append(out, Issue{Level: "error", Code: "addr_out_of_subnet", Scope: i.Name,
					Detail: fmt.Sprintf("客户端 %s 的地址 %s 不在隧道网段内", cl.Name, cl.Address4)})
			}
			if prev, dup := seenAddr[cl.Address4]; dup {
				out = append(out, Issue{Level: "error", Code: "addr_duplicate", Scope: i.Name,
					Detail: fmt.Sprintf("客户端 %s 与 %s 使用了相同地址 %s", cl.Name, prev, cl.Address4)})
			}
			seenAddr[cl.Address4] = cl.Name
		}
		if cl.Expires > 0 && cl.Expires < time.Now().Unix() && !cl.Disabled {
			out = append(out, Issue{Level: "warning", Code: "expired_enabled", Scope: i.Name,
				Detail: fmt.Sprintf("客户端 %s 已到期但仍处于启用状态", cl.Name), Fixable: true})
		}
	}

	if !i.Enabled {
		if st, err := wg.Status(i.Name); err == nil && st.ListenPort > 0 {
			out = append(out, Issue{Level: "warning", Code: "disabled_but_up", Scope: i.Name,
				Detail: "实例已停用，但内核接口仍在运行", Fixable: true})
		}
		return out
	}

	st, err := wg.Status(i.Name)
	if err != nil {
		out = append(out, Issue{Level: "error", Code: "iface_missing", Scope: i.Name,
			Detail: "接口不存在或不可读: " + err.Error(), Fixable: true})
		return out
	}
	if i.ListenPort > 0 && st.ListenPort != i.ListenPort {
		out = append(out, Issue{Level: "warning", Code: "port_mismatch", Scope: i.Name,
			Detail: fmt.Sprintf("监听端口不一致：配置 %d，内核 %d", i.ListenPort, st.ListenPort), Fixable: true})
	}

	// peer 数量比对：客户端实例固定只有上游一个 peer，服务端才统计启用的设备端
	want := 0
	if i.Role == "client" && i.Peer != nil {
		want = 1
	} else {
		for _, cl := range i.Clients {
			if !cl.Disabled {
				want++
			}
		}
	}
	if len(st.Peers) != want {
		out = append(out, Issue{Level: "warning", Code: "peer_count_mismatch", Scope: i.Name,
			Detail: fmt.Sprintf("peer 数量不一致：配置 %d，内核 %d", want, len(st.Peers)), Fixable: true})
	}

	// 地址比对（按主机地址 + 掩码比较，避免把网络地址当成期望值）
	if actual, err := wg.IPv4Addrs(i.Name); err == nil {
		if !sameIPv4(actual, i.Address4) {
			out = append(out, Issue{Level: "warning", Code: "addr_mismatch", Scope: i.Name,
				Detail: fmt.Sprintf("接口地址与配置不一致：期望 %s，实际 %s", i.Address4, strings.Join(actual, ",")), Fixable: true})
		}
	}

	if link, err := wg.LinkUp(i.Name); err == nil && !link {
		out = append(out, Issue{Level: "warning", Code: "iface_down", Scope: i.Name,
			Detail: "接口存在但处于 DOWN 状态", Fixable: true})
	}
	return out
}

// Repair 幂等地修复可修复项，返回修复后的自检结果。
func (s *Service) Repair() []Issue {
	var fixed []Issue
	if _, err := s.EnforceExpiry(); err != nil {
		fixed = append(fixed, Issue{Level: "warning", Code: "expire_failed", Scope: "system", Detail: err.Error()})
	}
	for _, e := range s.ReconcileAll() {
		fixed = append(fixed, Issue{Level: "warning", Code: "apply_failed", Scope: "system", Detail: e.Error()})
	}
	return fixed
}

// ---------- 备份与恢复 ----------

// Backup 是整实例的导出结构。
type Backup struct {
	Version    int            `json:"version"`
	ExportedAt int64          `json:"exported_at"`
	Instance   store.Instance `json:"instance"`
}

// ExportBackup 导出实例（含客户端私钥）。
func (s *Service) ExportBackup(name string) (Backup, error) {
	var inst store.Instance
	found := false
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == name {
			inst, found = i, true
			break
		}
	}
	if !found {
		return Backup{}, ErrNotFound
	}
	return Backup{Version: 1, ExportedAt: time.Now().Unix(), Instance: inst}, nil
}

// ImportBackup 用备份覆盖指定实例的服务器设置与客户端。
func (s *Service) ImportBackup(name string, b Backup) (updated store.Instance, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()

	if b.Version != 1 {
		return store.Instance{}, fmt.Errorf("不支持的备份版本: %d", b.Version)
	}
	src := b.Instance
	role := src.Role
	if role == "" {
		role = "server"
	}
	if role != "client" && role != "server" {
		return store.Instance{}, fmt.Errorf("备份中的角色非法: %q", src.Role)
	}
	if role == "client" {
		if src.Peer == nil || src.Peer.PublicKey == "" || src.Peer.Endpoint == "" {
			return store.Instance{}, errors.New("备份缺少客户端上游配置（Peer）")
		}
	}
	if src.Address4 == "" {
		return store.Instance{}, errors.New("备份缺少隧道网段")
	}
	if _, _, err := net.ParseCIDR(src.Address4); err != nil {
		return store.Instance{}, fmt.Errorf("备份的隧道网段非法: %q", src.Address4)
	}
	if _, err := wgtypes.ParseKey(src.PrivateKey); err != nil {
		return store.Instance{}, errors.New("备份中的服务器私钥非法")
	}
	seen := map[string]bool{}
	for _, cl := range src.Clients {
		if cl.Address4 != "" && !inSubnet(src.Address4, cl.Address4) {
			return store.Instance{}, fmt.Errorf("客户端 %s 的地址 %s 不在备份网段内", cl.Name, cl.Address4)
		}
		if cl.Address4 != "" {
			if seen[cl.Address4] {
				return store.Instance{}, fmt.Errorf("备份中客户端地址重复: %s", cl.Address4)
			}
			seen[cl.Address4] = true
		}
		if _, err := wgtypes.ParseKey(cl.PublicKey); err != nil {
			return store.Instance{}, fmt.Errorf("客户端 %s 的公钥非法", cl.Name)
		}
		if cl.PrivateKey != "" {
			if _, err := wgtypes.ParseKey(cl.PrivateKey); err != nil {
				return store.Instance{}, fmt.Errorf("客户端 %s 的私钥非法", cl.Name)
			}
		}
	}

	err = s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != name {
				continue
			}
			// 不允许跨角色覆盖：恢复客户端备份到服务端实例（或反之）会把
			// Peer 与设备端列表错配，直接拒绝比静默改写安全。
			if i.Role != role {
				return fmt.Errorf("备份角色 %s 与实例角色 %s 不一致", role, i.Role)
			}
			clients := make([]store.Client, len(src.Clients))
			copy(clients, src.Clients)
			*i = store.Instance{
				Name:           name,
				Role:           role,
				Enabled:        src.Enabled,
				PrivateKey:     src.PrivateKey,
				ListenPort:     src.ListenPort,
				Address4:       src.Address4,
				Address6:       src.Address6,
				MTU:            src.MTU,
				DNS:            src.DNS,
				Endpoint:       src.Endpoint,
				NAT:            src.NAT,
				AllowRouter:    src.AllowRouter,
				IsolateClients: src.IsolateClients,
				AllowUpstream:  src.AllowUpstream,
				UpstreamSnat:   src.UpstreamSnat,
				LANViaTunnel:   src.LANViaTunnel,
				LANSnat:        src.LANSnat,
				LANSubnets:     append([]string(nil), src.LANSubnets...),
				Peer:           src.Peer,
				Clients:        clients,
			}
			if i.MTU == 0 {
				i.MTU = 1420
			}
			updated = *i
			return nil
		}
		return ErrNotFound
	})
	if err != nil {
		return store.Instance{}, err
	}
	if err := applyInstance(updated); err != nil {
		return updated, err
	}
	return updated, nil
}

// checkSystem 检查系统级状态：默认路由与 lan 防火墙区域。
// 这些不属于 wg-node 管理范围，但被改错时同样会导致断网，因此只告警、不自动修复。
func checkSystem() []Issue {
	var out []Issue
	if devs, err := wg.DefaultRouteDevices(); err == nil {
		if len(devs) == 0 {
			out = append(out, Issue{Level: "warning", Code: "default_route_missing", Scope: "system",
				Detail: "未找到 IPv4 默认路由，本机无法访问外部网络"})
		}
		for _, d := range devs {
			if strings.HasPrefix(d, "wgn") {
				out = append(out, Issue{Level: "warning", Code: "default_via_tunnel", Scope: "system",
					Detail: "默认路由经由隧道接口 " + d + "，上游不可达时本机将断网"})
			}
		}
	}
	out = append(out, checkLANZone()...)
	return out
}

// checkLANZone 检查 OpenWrt 的 lan 区域是否偏离常规配置。非 OpenWrt 环境直接跳过。
func checkLANZone() []Issue {
	if _, err := exec.LookPath("uci"); err != nil {
		return nil
	}
	raw, err := exec.Command("uci", "-q", "show", "firewall").Output()
	if err != nil {
		return nil
	}
	secs := map[string]map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "firewall.") {
			continue
		}
		body := strings.TrimPrefix(line, "firewall.")
		eq := strings.Index(body, "=")
		if eq < 0 {
			continue
		}
		dot := strings.Index(body, ".")
		if dot < 0 || dot > eq {
			// 形如 firewall.lan=zone，记录段类型
			sec := body[:eq]
			if secs[sec] == nil {
				secs[sec] = map[string]string{}
			}
			secs[sec][".type"] = strings.Trim(body[eq+1:], "'")
			continue
		}
		sec, opt := body[:dot], body[dot+1:eq]
		if secs[sec] == nil {
			secs[sec] = map[string]string{}
		}
		secs[sec][opt] = strings.Trim(body[eq+1:], "'")
	}

	var out []Issue
	found := false
	for name, s := range secs {
		if s["name"] != "lan" && !(name == "lan" && s[".type"] == "zone") {
			continue
		}
		found = true
		if s["masq"] == "1" {
			out = append(out, Issue{Level: "warning", Code: "lan_masq_on", Scope: "system",
				Detail: "lan 区域开启了 masq，出 LAN 的转发流量源地址会被改写，可能与隧道回程冲突"})
		}
		if f, ok := s["forward"]; ok && f != "ACCEPT" {
			out = append(out, Issue{Level: "warning", Code: "lan_forward_disabled", Scope: "system",
				Detail: "lan 区域 forward 为 " + f + "，局域网设备无法互访或上网"})
		}
	}
	if !found {
		out = append(out, Issue{Level: "warning", Code: "lan_zone_missing", Scope: "system",
			Detail: "未找到名为 lan 的防火墙区域，局域网转发规则可能失效"})
	}
	return out
}

// ---------- 小工具 ----------

func inSubnet(cidr, ip string) bool {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return false
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	return n.Contains(parsed)
}

func sameIPv4(actual []string, want string) bool {
	wip, wnet, err := net.ParseCIDR(want)
	if err != nil {
		return false
	}
	wones, _ := wnet.Mask.Size()
	for _, a := range actual {
		aip, anet, err := net.ParseCIDR(a)
		if err != nil {
			continue
		}
		aones, _ := anet.Mask.Size()
		if aones == wones && aip.Equal(wip) {
			return true
		}
	}
	return false
}

// SortedIssues 按实例与级别排序，便于界面展示。
func SortedIssues(list []Issue) []Issue {
	sort.SliceStable(list, func(a, b int) bool {
		if list[a].Scope != list[b].Scope {
			return list[a].Scope < list[b].Scope
		}
		return list[a].Code < list[b].Code
	})
	return list
}
