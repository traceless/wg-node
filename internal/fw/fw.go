// Package fw 由配置的期望态生成 nftables 脚本并原子应用。
// 规则放在独立的 inet wg_node 表里，不改动 fw4 / ufw / iptables 的任何内容。
package fw

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"

	"github.com/traceless/wg-node/internal/store"
)

// ErrUnavailable 表示系统里找不到 nft 命令。
var ErrUnavailable = errors.New("nft 命令不可用")

// Path 返回 nft 可执行文件路径，找不到时返回空串。
func Path() string {
	for _, p := range []string{"/usr/sbin/nft", "/sbin/nft", "/usr/bin/nft"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("nft"); err == nil {
		return p
	}
	return ""
}

// Available 表示当前系统能否应用防火墙规则。
func Available() bool { return Path() != "" }

// Apply 应用防火墙期望态：
//   - OpenWrt：接口注册进 fw4（zone + forwarding），隔离规则放独立表；
//   - 其它 Linux：全部规则放独立的 inet wg_node 表，不改动系统防火墙。
func Apply(cfg *store.Config) error {
	if IsOpenWrt() {
		if err := syncOpenWRT(cfg); err != nil {
			return err
		}
		nft := Path()
		if nft == "" {
			return nil
		}
		return applyScript(nft, GenerateOpenWRT(cfg))
	}
	nft := Path()
	if nft == "" {
		return ErrUnavailable
	}
	return applyScript(nft, Generate(cfg))
}

func applyScript(nft, script string) error {
	cmd := exec.Command(nft, "-f", "-")
	cmd.Stdin = strings.NewReader(script)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("应用 nftables 失败: %v: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Generate 由配置生成完整的 nftables 脚本。
func Generate(cfg *store.Config) string {
	var b strings.Builder
	// 先声明再删除：表不存在时声明会创建它，保证 delete 一定成功。
	b.WriteString("table inet wg_node\ndelete table inet wg_node\n")
	b.WriteString("table inet wg_node {\n")

	writeInput(&b, cfg)
	writeForward(&b, cfg)
	writePostrouting(&b, cfg)

	b.WriteString("}\n")
	return b.String()
}

// writeInput 放行监听端口，并按「允许访问路由器」决定隧道流量的去向。
func writeInput(b *strings.Builder, cfg *store.Config) {
	b.WriteString("\tchain input {\n")
	b.WriteString("\t\ttype filter hook input priority -10; policy accept;\n")
	for _, i := range active(cfg) {
		if i.Role == "server" && i.ListenPort > 0 {
			fmt.Fprintf(b, "\t\tudp dport %d accept comment \"%s 监听端口\"\n", i.ListenPort, i.Name)
		}
	}
	for _, i := range active(cfg) {
		if i.AllowRouter || (i.Role == "client" && i.AllowUpstream) {
			fmt.Fprintf(b, "\t\tiifname \"%s\" accept comment \"%s 允许访问本机与内网\"\n", i.Name, i.Name)
			continue
		}
		fmt.Fprintf(b, "\t\tiifname \"%s\" ct state established,related accept\n", i.Name)
		fmt.Fprintf(b, "\t\tiifname \"%s\" reject comment \"%s 禁止访问路由器\"\n", i.Name, i.Name)
	}
	b.WriteString("\t}\n")
}

// writeForward 处理客户端出网、LAN 访问客户端侧子网，以及可选的客户端互访隔离。
func writeForward(b *strings.Builder, cfg *store.Config) {
	b.WriteString("\tchain forward {\n")
	b.WriteString("\t\ttype filter hook forward priority -10; policy accept;\n")
	for _, i := range active(cfg) {
		if i.IsolateClients {
			fmt.Fprintf(b, "\t\tiifname \"%s\" oifname \"%s\" ct state established,related accept\n", i.Name, i.Name)
			fmt.Fprintf(b, "\t\tiifname \"%s\" oifname \"%s\" drop comment \"%s 客户端隔离\"\n", i.Name, i.Name, i.Name)
		}
		fmt.Fprintf(b, "\t\tiifname \"%s\" accept comment \"%s 出网\"\n", i.Name, i.Name)
		fmt.Fprintf(b, "\t\toifname \"%s\" accept comment \"%s 入向\"\n", i.Name, i.Name)
	}
	b.WriteString("\t}\n")
}

// writePostrouting 做源地址转换：服务端角色转换隧道网段，客户端角色在
// 「LAN 经隧道出网」与「上级访问本机内网」两个方向上分别转换。
func writePostrouting(b *strings.Builder, cfg *store.Config) {
	b.WriteString("\tchain postrouting {\n")
	b.WriteString("\t\ttype nat hook postrouting priority srcnat; policy accept;\n")
	for _, i := range active(cfg) {
		if !i.NAT || i.Role != "server" {
			continue
		}
		subnet := subnetOf(i.Address4)
		if subnet == "" {
			continue
		}
		fmt.Fprintf(b, "\t\tip saddr %s oifname != \"%s\" masquerade comment \"%s NAT\"\n", subnet, i.Name, i.Name)
	}
	for _, i := range active(cfg) {
		if i.Role != "client" || !i.LANViaTunnel || !i.LANSnat {
			continue
		}
		for _, sub := range i.LANSubnets {
			if _, _, err := net.ParseCIDR(sub); err != nil {
				continue
			}
			fmt.Fprintf(b, "\t\tip saddr %s oifname \"%s\" masquerade comment \"%s LAN 出隧道\"\n", sub, i.Name, i.Name)
		}
	}
	// 客户端角色：上级访问本机内网时把源地址改写为本机 LAN 地址，
	// 否则内网主机没有隧道网段的回程路由（旁路由形态必现）。
	for _, i := range active(cfg) {
		src := upstreamSnatSource(i)
		if src == "" {
			continue
		}
		for _, sub := range i.LANSubnets {
			if _, _, err := net.ParseCIDR(sub); err != nil {
				continue
			}
			fmt.Fprintf(b, "\t\tip saddr %s ip daddr %s masquerade comment \"%s 上级访问内网\"\n", src, sub, i.Name)
		}
	}
	b.WriteString("\t}\n")
}

// upstreamSnatSource 返回需要做「上级访问内网」SNAT 的隧道主机地址，不适用时返回空串。
func upstreamSnatSource(i store.Instance) string {
	if i.Role != "client" || !i.AllowUpstream || !i.UpstreamSnatEnabled() {
		return ""
	}
	ip, _, err := net.ParseCIDR(i.Address4)
	if err != nil || ip.To4() == nil {
		return ""
	}
	return ip.String() + "/32"
}

func active(cfg *store.Config) []store.Instance {
	out := make([]store.Instance, 0, len(cfg.Instances))
	for _, i := range cfg.Instances {
		if i.Enabled {
			out = append(out, i)
		}
	}
	return out
}

// subnetOf 返回实例地址所在的网段（网络号/掩码），非法时返回空串。
func subnetOf(cidr string) string {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return ""
	}
	return n.String()
}

// EnsureForwarding 在需要转发（服务端 NAT、LAN 经隧道出网、上级访问本机内网）时确保开启 IPv4 转发。
func EnsureForwarding(cfg *store.Config) {
	need := false
	for _, i := range active(cfg) {
		if (i.NAT && i.Role == "server") || (i.Role == "client" && (i.LANViaTunnel || upstreamSnatSource(i) != "")) {
			need = true
			break
		}
	}
	if !need {
		return
	}
	const p = "/proc/sys/net/ipv4/ip_forward"
	if cur, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(cur)) == "1" {
		return
	}
	_ = os.WriteFile(p, []byte("1\n"), 0o644)
}
