package core

import (
	"errors"
	"fmt"
	"net"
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

	// peer 数量比对：启用的客户端数 vs 内核实际 peer 数
	want := 0
	for _, cl := range i.Clients {
		if !cl.Disabled {
			want++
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
func (s *Service) ImportBackup(name string, b Backup) (store.Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if b.Version != 1 {
		return store.Instance{}, fmt.Errorf("不支持的备份版本: %d", b.Version)
	}
	src := b.Instance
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

	var updated store.Instance
	err := s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != name {
				continue
			}
			clients := make([]store.Client, len(src.Clients))
			copy(clients, src.Clients)
			*i = store.Instance{
				Name:           name,
				Role:           src.Role,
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
				Clients:        clients,
			}
			if i.Role == "" {
				i.Role = "server"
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
		s.syncFirewall()
		return updated, err
	}
	s.syncFirewall()
	return updated, nil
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
