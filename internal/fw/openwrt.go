package fw

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"github.com/traceless/wg-node/internal/store"
)

// zonePrefix 是本工具在 fw4 里创建的所有段名前缀。
const zonePrefix = "wg_node_"

// IsOpenWrt 判断当前系统是否使用 OpenWrt 的 fw4（UCI 管理防火墙）。
// OpenWrt 的 forward 链默认 policy drop，独立 nft 表里的 accept 无法绕过它，
// 因此必须把接口注册成 fw4 的 zone。
func IsOpenWrt() bool {
	if _, err := os.Stat("/etc/config/firewall"); err != nil {
		return false
	}
	if _, err := exec.LookPath("uci"); err != nil {
		return false
	}
	if _, err := exec.LookPath("fw4"); err != nil {
		return false
	}
	return true
}

// desiredSections 返回期望的 fw4 段（段名 -> 选项 -> 值，"type" 为段类型）。
func desiredSections(cfg *store.Config) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, i := range active(cfg) {
		sec := zonePrefix + i.Name
		zone := zonePrefix + i.Name
		input := "REJECT"
		// 客户端节点开启「允许上级访问本机与内网」时，上级还要能访问本机自身地址，
		// 因此 input 也要放行，否则访问 LAN 地址会命中 input 链被 REJECT。
		if i.AllowRouter || (i.Role == "client" && i.AllowUpstream) {
			input = "ACCEPT"
		}
		z := map[string]string{
			"type":    "zone",
			"name":    zone,
			"input":   input,
			"output":  "ACCEPT",
			"forward": "ACCEPT",
			"device":  i.Name,
		}
		out[sec] = z

		// 监听端口需要单独的放行规则：zone 是按设备匹配的，UDP 握手包从 wan/lan 进来不会命中 zone。
		// 必须显式写 src="*"，否则 fw4 会把规则生成到 output 链，入站握手包仍被 input 默认策略丢弃。
		if i.Role == "server" && i.ListenPort > 0 {
			out[sec+"_port"] = map[string]string{
				"type":      "rule",
				"name":      sec + "_port",
				"proto":     "udp",
				"dest_port": strconv.Itoa(i.ListenPort),
				"target":    "ACCEPT",
				"src":       "*",
			}
		}

		out[sec+"_to_wan"] = map[string]string{"type": "forwarding", "src": zone, "dest": "wan"}
		// 入方向：隧道 → 本机 LAN，允许上级主动访问本机内网
		if i.Role != "client" || i.AllowUpstream {
			out[sec+"_to_lan"] = map[string]string{"type": "forwarding", "src": zone, "dest": "lan"}
		}
		// 出方向始终放行：LAN 流量是否走隧道由路由决定，防火墙不再做二次判断。
		// 否则「路由进隧道、防火墙丢弃」会让 LAN 设备直接断网。
		out["lan_to_"+sec] = map[string]string{"type": "forwarding", "src": "lan", "dest": zone}
	}
	return out
}

// currentSections 读取 uci 里现有的、由本工具管理的段。
func currentSections() (map[string]map[string]string, error) {
	out, err := exec.Command("uci", "-q", "show", "firewall").Output()
	if err != nil {
		return nil, fmt.Errorf("读取 uci 失败: %v", err)
	}
	res := map[string]map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "firewall.") {
			continue
		}
		body := strings.TrimPrefix(line, "firewall.")
		eq := strings.Index(body, "=")
		if eq < 0 {
			continue
		}
		key, val := body[:eq], strings.Trim(body[eq+1:], "'")
		dot := strings.Index(key, ".")
		if dot < 0 {
			continue
		}
		sec, opt := key[:dot], key[dot+1:]
		if !managedSection(sec) {
			continue
		}
		if res[sec] == nil {
			res[sec] = map[string]string{}
		}
		res[sec][opt] = val
	}
	return res, nil
}

// managedSection 判断段名是否属于本工具。
func managedSection(sec string) bool {
	if strings.HasPrefix(sec, zonePrefix) {
		return true
	}
	if strings.HasPrefix(sec, "lan_to_"+zonePrefix) {
		return true
	}
	return false
}

// syncOpenWRT 把期望的 zone/forwarding 应用到 fw4，变化时 reload。
func syncOpenWRT(cfg *store.Config) error {
	want := desiredSections(cfg)
	have, err := currentSections()
	if err != nil {
		return err
	}

	var lines []string
	// 删除不再需要的段
	names := make([]string, 0, len(have))
	for s := range have {
		names = append(names, s)
	}
	sort.Strings(names)
	for _, s := range names {
		if _, ok := want[s]; !ok {
			lines = append(lines, "delete firewall."+s)
		}
	}
	// 逐段比对并写入差异
	keys := make([]string, 0, len(want))
	for s := range want {
		keys = append(keys, s)
	}
	sort.Strings(keys)
	for _, s := range keys {
		opts := want[s]
		cur := have[s]
		for opt, val := range opts {
			if opt == "type" {
				if cur == nil {
					lines = append(lines, "set firewall."+s+"="+val)
				}
				continue
			}
			if cur != nil && cur[opt] == val {
				continue
			}
			lines = append(lines, "set firewall."+s+"."+opt+"="+val)
		}
		// 清掉已经不存在的选项（例如关闭 NAT 后残留的 masq）
		for opt := range cur {
			if _, ok := opts[opt]; !ok && opt != ".type" && opt != ".name" && opt != ".anonymous" {
				lines = append(lines, "delete firewall."+s+"."+opt)
			}
		}
	}
	if len(lines) == 0 {
		// uci 与期望一致，但运行中的 nft 可能落后（快照恢复、手工刷新等），
		// 表现为"配置里有 forwarding、nft 里没有"，此时仍需 reload。
		if !fw4RunningStale(want) {
			return nil
		}
	} else {
		lines = append(lines, "commit firewall")
		cmd := exec.Command("uci", "-q", "batch")
		cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("写入 fw4 配置失败: %v: %s", err, strings.TrimSpace(stderr.String()))
		}
	}
	// reload 必须同步完成，否则紧随其后的客户端会短暂不可达
	reload := exec.Command("/etc/init.d/firewall", "reload")
	var rerr bytes.Buffer
	reload.Stderr = &rerr
	if err := reload.Run(); err != nil {
		return fmt.Errorf("fw4 reload 失败: %v: %s", err, strings.TrimSpace(rerr.String()))
	}
	return nil
}

// fw4RunningStale 检查运行中的 fw4 是否缺少期望的 zone 转发链。
// 只做判断不修改配置；fw4 未运行时返回 false，避免反复触发 reload。
func fw4RunningStale(want map[string]map[string]string) bool {
	nft := Path()
	if nft == "" {
		return false
	}
	if err := exec.Command(nft, "list", "table", "inet", "fw4").Run(); err != nil {
		return false
	}
	for _, opts := range want {
		if opts["type"] != "zone" {
			continue
		}
		chain := "forward_" + opts["name"]
		if err := exec.Command(nft, "list", "chain", "inet", "fw4", chain).Run(); err != nil {
			return true
		}
	}
	return false
}

// GenerateOpenWRT 在 OpenWrt 下只保留 fw4 不负责的部分：
// 客户端隔离，以及隧道方向的源地址转换。
// 客户端角色的 LAN 出网 SNAT 必须按 LAN 网段精确匹配，不能给 zone 加 masq，
// 否则会连隧道进来又转发的流量一起改写。
func GenerateOpenWRT(cfg *store.Config) string {
	var b strings.Builder
	b.WriteString("table inet wg_node\ndelete table inet wg_node\n")

	iso, nat, lanNat, upNat := false, false, false, false
	for _, i := range active(cfg) {
		if i.IsolateClients {
			iso = true
		}
		if i.NAT && i.Role == "server" && subnetOf(i.Address4) != "" {
			nat = true
		}
		if i.Role == "client" && i.LANViaTunnel && i.LANSnat && len(i.LANSubnets) > 0 {
			lanNat = true
		}
		if upstreamSnatActive(i) && len(i.LANSubnets) > 0 {
			upNat = true
		}
	}
	if !iso && !nat && !lanNat && !upNat {
		return b.String()
	}

	b.WriteString("table inet wg_node {\n")
	if iso {
		b.WriteString("\tchain forward {\n")
		b.WriteString("\t\ttype filter hook forward priority -10; policy accept;\n")
		for _, i := range active(cfg) {
			if !i.IsolateClients {
				continue
			}
			fmt.Fprintf(&b, "\t\tiifname \"%s\" oifname \"%s\" ct state established,related accept\n", i.Name, i.Name)
			fmt.Fprintf(&b, "\t\tiifname \"%s\" oifname \"%s\" drop comment \"%s 客户端隔离\"\n", i.Name, i.Name, i.Name)
		}
		b.WriteString("\t}\n")
	}
	if nat || lanNat || upNat {
		b.WriteString("\tchain postrouting {\n")
		b.WriteString("\t\ttype nat hook postrouting priority srcnat; policy accept;\n")
		for _, i := range active(cfg) {
			if !i.NAT || i.Role != "server" {
				continue
			}
			sub := subnetOf(i.Address4)
			if sub == "" {
				continue
			}
			fmt.Fprintf(&b, "\t\tip saddr %s oifname != \"%s\" masquerade comment \"%s NAT\"\n", sub, i.Name, i.Name)
		}
		// 客户端角色：本机 LAN 经隧道出网时改写源地址，对端无需知道本机 LAN 网段
		for _, i := range active(cfg) {
			if i.Role != "client" || !i.LANViaTunnel || !i.LANSnat {
				continue
			}
			for _, sub := range i.LANSubnets {
				if _, _, err := net.ParseCIDR(sub); err != nil {
					continue
				}
				fmt.Fprintf(&b, "\t\tip saddr %s oifname \"%s\" masquerade comment \"%s LAN 出隧道\"\n", sub, i.Name, i.Name)
			}
		}
		// 客户端角色：上级访问本机内网时把源地址改写为本机 LAN 地址，
		// 否则内网主机（主路由、旁路由同网段主机）没有隧道网段的回程路由。
		// 按入接口匹配，覆盖上级与同网段其他设备端转发的流量。
		for _, i := range active(cfg) {
			if !upstreamSnatActive(i) {
				continue
			}
			for _, sub := range i.LANSubnets {
				if _, _, err := net.ParseCIDR(sub); err != nil {
					continue
				}
				fmt.Fprintf(&b, "\t\tiifname \"%s\" ip daddr %s masquerade comment \"%s 上级访问内网\"\n", i.Name, sub, i.Name)
			}
		}
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}
