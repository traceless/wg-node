// Package wg 封装 netlink / wgctrl，提供内核 WireGuard 设备的声明式操作。
package wg

import (
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

// PeerSpec 是一次期望态里的 peer 描述。
type PeerSpec struct {
	PublicKey    string
	PresharedKey string
	Endpoint     string
	Keepalive    int
	AllowedIPs   []string
}

// DeviceStatus 是设备的运行态快照。
type DeviceStatus struct {
	Name       string
	PublicKey  string
	ListenPort int
	Peers      []PeerStatus
}

// PeerStatus 是单个 peer 的运行态。
type PeerStatus struct {
	PublicKey     string
	Endpoint      string
	AllowedIPs    []string
	LastHandshake time.Time
	ReceiveBytes  int64
	TransmitBytes int64
}

// EnsureDevice 确保指定名称的 wireguard 接口存在，返回其链路索引。
func EnsureDevice(name string, mtu int) (int, error) {
	link, err := netlink.LinkByName(name)
	if err == nil {
		if link.Type() != "wireguard" {
			return 0, fmt.Errorf("接口 %s 已存在但不是 wireguard 类型", name)
		}
		if mtu > 0 && link.Attrs().MTU != mtu {
			if err := netlink.LinkSetMTU(link, mtu); err != nil {
				return 0, fmt.Errorf("设置 %s 的 MTU 失败: %w", name, err)
			}
		}
		return link.Attrs().Index, nil
	}
	attrs := netlink.NewLinkAttrs()
	attrs.Name = name
	if mtu > 0 {
		attrs.MTU = mtu
	}
	dev := &netlink.Wireguard{LinkAttrs: attrs}
	if err := netlink.LinkAdd(dev); err != nil {
		return 0, fmt.Errorf("创建接口 %s 失败: %w", name, err)
	}
	link, err = netlink.LinkByName(name)
	if err != nil {
		return 0, err
	}
	return link.Attrs().Index, nil
}

// RemoveDevice 删除接口，忽略不存在的场景。
func RemoveDevice(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil
	}
	return netlink.LinkDel(link)
}

// ListManaged 返回当前存在的 wg-node 管理接口名（前缀 wgn）。
func ListManaged() ([]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range links {
		if l.Type() != "wireguard" {
			continue
		}
		name := l.Attrs().Name
		if len(name) >= 3 && name[:3] == "wgn" {
			out = append(out, name)
		}
	}
	return out, nil
}

// Configure 以期望态覆盖设备配置：私钥、监听端口、全部 peer。
func Configure(name, privateKey string, listenPort int, peers []PeerSpec) error {
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()

	cfg := wgtypes.Config{ReplacePeers: true}
	if privateKey != "" {
		k, err := wgtypes.ParseKey(privateKey)
		if err != nil {
			return fmt.Errorf("私钥格式非法: %w", err)
		}
		cfg.PrivateKey = &k
	}
	// 只有端口确实变化时才下发：设置 listen-port 会让内核重建 UDP socket，
	// 端口被占用时重建失败，设备会短暂失去收发能力。
	curPort := 0
	if cur, err := c.Device(name); err == nil {
		curPort = cur.ListenPort
	}
	if listenPort > 0 && listenPort != curPort {
		port := listenPort
		cfg.ListenPort = &port
	}
	for _, p := range peers {
		pk, err := wgtypes.ParseKey(p.PublicKey)
		if err != nil {
			return fmt.Errorf("peer 公钥非法 %q: %w", p.PublicKey, err)
		}
		pc := wgtypes.PeerConfig{PublicKey: pk, ReplaceAllowedIPs: true}
		if p.PresharedKey != "" {
			sk, err := wgtypes.ParseKey(p.PresharedKey)
			if err != nil {
				return fmt.Errorf("peer 预共享密钥非法: %w", err)
			}
			pc.PresharedKey = &sk
		}
		if p.Endpoint != "" {
			ua, err := net.ResolveUDPAddr("udp", p.Endpoint)
			if err != nil {
				return fmt.Errorf("endpoint 解析失败 %q: %w", p.Endpoint, err)
			}
			pc.Endpoint = ua
		}
		if p.Keepalive > 0 {
			d := time.Duration(p.Keepalive) * time.Second
			pc.PersistentKeepaliveInterval = &d
		}
		for _, cidr := range p.AllowedIPs {
			_, n, err := net.ParseCIDR(cidr)
			if err != nil {
				return fmt.Errorf("allowed_ips 非法 %q: %w", cidr, err)
			}
			pc.AllowedIPs = append(pc.AllowedIPs, *n)
		}
		cfg.Peers = append(cfg.Peers, pc)
	}
	return c.ConfigureDevice(name, cfg)
}

// SyncAddrs 使接口地址与期望集合一致（只处理期望集合与本工具写入的地址）。
func SyncAddrs(name string, desired []string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, a := range desired {
		want[a] = true
	}
	current, err := netlink.AddrList(link, netlink.FAMILY_ALL)
	if err != nil {
		return err
	}
	for _, a := range current {
		if a.IPNet == nil || a.IP.IsLinkLocalUnicast() {
			continue
		}
		if !want[a.IPNet.String()] {
			if err := netlink.AddrDel(link, &a); err != nil {
				return err
			}
		}
	}
	for _, a := range desired {
		addr, err := netlink.ParseAddr(a)
		if err != nil {
			return fmt.Errorf("地址非法 %q: %w", a, err)
		}
		if err := netlink.AddrReplace(link, addr); err != nil {
			return err
		}
		// 确保直连路由存在（Address 的 /24 网段），否则回程无路由
		if addr.IPNet != nil {
			net := &net.IPNet{IP: addr.IP.Mask(addr.IPNet.Mask), Mask: addr.IPNet.Mask}
			_ = netlink.RouteReplace(&netlink.Route{
				LinkIndex: link.Attrs().Index,
				Dst:       net,
				Scope:     netlink.SCOPE_LINK,
			})
		}
	}
	return nil
}

// SyncRoutes 使「经本接口」的静态路由与期望集合一致。
func SyncRoutes(name string, desired []string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, d := range desired {
		want[d] = true
	}
	routes, err := netlink.RouteList(link, netlink.FAMILY_ALL)
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.Dst == nil || r.LinkIndex != link.Attrs().Index {
			continue
		}
		// 内核为接口地址自动生成的直连路由（proto kernel）不能删，
		// 删掉后隧道的回程流量会按默认路由发到 WAN，表现为"能连不能上"。
		if r.Protocol == unix.RTPROT_KERNEL {
			continue
		}
		// 只管理主表路由，策略路由表（客户端全局接管）不能动
		if r.Table != unix.RT_TABLE_MAIN {
			continue
		}
		if !want[r.Dst.String()] {
			if err := netlink.RouteDel(&r); err != nil {
				return err
			}
		}
	}
	for _, d := range desired {
		_, dst, err := net.ParseCIDR(d)
		if err != nil {
			return fmt.Errorf("路由目的网段非法 %q: %w", d, err)
		}
		r := netlink.Route{LinkIndex: link.Attrs().Index, Dst: dst, Scope: netlink.SCOPE_LINK}
		if err := netlink.RouteReplace(&r); err != nil {
			return err
		}
	}
	return nil
}

// SetUp 启用接口。
func SetUp(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	return netlink.LinkSetUp(link)
}

// SetDown 停用接口。
func SetDown(name string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil
	}
	return netlink.LinkSetDown(link)
}

// SetFirewallMark 给设备打 fwmark，使隧道自身的外出报文能绕过隧道路由。
func SetFirewallMark(name string, mark int) error {
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ConfigureDevice(name, wgtypes.Config{FirewallMark: &mark})
}

// EnsurePolicyRouting 为「全局接管」的客户端接口建立 fwmark 策略路由。
// 等价于 wg-quick 的做法：not fwmark M lookup T / suppress_prefixlength 0 lookup main。
func EnsurePolicyRouting(name string, mark, table int) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	if err := SetFirewallMark(name, mark); err != nil {
		return err
	}
	defaultDst := &net.IPNet{IP: net.IPv4zero, Mask: net.CIDRMask(0, 32)}
	if err := netlink.RouteReplace(&netlink.Route{
		LinkIndex: link.Attrs().Index,
		Dst:       defaultDst,
		Table:     table,
	}); err != nil {
		return fmt.Errorf("写入策略路由表失败: %w", err)
	}
	r1 := netlink.NewRule()
	r1.Family = netlink.FAMILY_V4
	r1.Priority = policyBase(table)
	r1.Invert = true
	r1.Mark = uint32(mark)
	fullMask := uint32(0xffffffff)
	r1.Mask = &fullMask
	r1.Table = table
	if err := ensureRule(r1); err != nil {
		return err
	}
	r2 := netlink.NewRule()
	r2.Family = netlink.FAMILY_V4
	r2.Priority = policyBase(table) + 1
	r2.Table = unix.RT_TABLE_MAIN
	r2.SuppressPrefixlen = 0
	return ensureRule(r2)
}

func ensureRule(r *netlink.Rule) error {
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return err
	}
	for _, x := range rules {
		if x.Priority == r.Priority {
			return nil
		}
	}
	if err := netlink.RuleAdd(r); err != nil {
		return fmt.Errorf("写入策略路由规则失败: %w", err)
	}
	return nil
}

// policyBase 返回某路由表对应的规则起始优先级，成对占用 base 与 base+1。
func policyBase(table int) int { return 10000 + (table%800)*2 }

// ClearPolicyRouting 删除该接口的策略路由规则与表。
func ClearPolicyRouting(mark, table int) {
	base := policyBase(table)
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err == nil {
		for _, r := range rules {
			// 两条成对规则（not fwmark / suppress_prefixlength）必须一起删，
			// 只删前一条会留下 suppress 规则，导致主表默认路由被抑制、整机断网。
			if r.Priority == base || r.Priority == base+1 {
				_ = netlink.RuleDel(&r)
			}
		}
	}
	if routes, err := netlink.RouteList(nil, netlink.FAMILY_V4); err == nil {
		for _, r := range routes {
			if r.Table == table {
				_ = netlink.RouteDel(&r)
			}
		}
	}
}

// PolicyIDs 由实例名推导 fwmark 与路由表号（稳定且不易冲突）。
func PolicyIDs(name string) (int, int) {
	h := 0
	for _, ch := range name {
		h = (h*31 + int(ch)) % 100000
	}
	id := 2000 + h%800
	return id, id
}

// RouteExists 判断到指定网段、经指定接口的路由是否存在。
func RouteExists(name, cidr string) bool {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return false
	}
	_, dst, err := net.ParseCIDR(cidr)
	if err != nil {
		return false
	}
	routes, err := netlink.RouteList(link, netlink.FAMILY_V4)
	if err != nil {
		return false
	}
	for _, r := range routes {
		if r.Dst != nil && r.Dst.String() == dst.String() {
			return true
		}
	}
	return false
}

// Status 读取设备运行态。
func Status(name string) (*DeviceStatus, error) {
	c, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	dev, err := c.Device(name)
	if err != nil {
		return nil, err
	}
	out := &DeviceStatus{Name: dev.Name, PublicKey: dev.PublicKey.String(), ListenPort: dev.ListenPort}
	for _, p := range dev.Peers {
		ps := PeerStatus{
			PublicKey:     p.PublicKey.String(),
			LastHandshake: p.LastHandshakeTime,
			ReceiveBytes:  p.ReceiveBytes,
			TransmitBytes: p.TransmitBytes,
		}
		if p.Endpoint != nil {
			ps.Endpoint = p.Endpoint.String()
		}
		for _, a := range p.AllowedIPs {
			ps.AllowedIPs = append(ps.AllowedIPs, a.String())
		}
		out.Peers = append(out.Peers, ps)
	}
	return out, nil
}

// ListenPorts 返回系统内所有 wireguard 设备已占用的监听端口。
func ListenPorts() ([]int, error) {
	c, err := wgctrl.New()
	if err != nil {
		return nil, err
	}
	defer c.Close()
	devs, err := c.Devices()
	if err != nil {
		return nil, err
	}
	var out []int
	for _, d := range devs {
		if d.ListenPort > 0 {
			out = append(out, d.ListenPort)
		}
	}
	return out, nil
}

// IPv4Subnets 返回系统内所有接口的 IPv4 /24 网段，用于避让已有网段。
func IPv4Subnets() ([]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range links {
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a.IPNet == nil {
				continue
			}
			out = append(out, a.IP.Mask(net.CIDRMask(24, 32)).String()+"/24")
		}
	}
	return out, nil
}

// LANSubnets 返回本机非 WAN、非 WireGuard 接口上的 IPv4 /24 网段，用于客户端分流预设。
func LANSubnets() []string {
	wan := ""
	if routes, err := netlink.RouteList(nil, netlink.FAMILY_V4); err == nil {
		for _, r := range routes {
			if r.Dst == nil && r.LinkIndex > 0 {
				if l, err := netlink.LinkByIndex(r.LinkIndex); err == nil {
					wan = l.Attrs().Name
				}
				break
			}
		}
	}
	links, err := netlink.LinkList()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, l := range links {
		name := l.Attrs().Name
		if name == wan || name == "lo" || strings.HasPrefix(name, "wg") {
			continue
		}
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a.IPNet == nil || a.IP == nil || a.IP.IsLoopback() {
				continue
			}
			s := a.IP.Mask(net.CIDRMask(24, 32)).String() + "/24"
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// IPv4Addrs 返回接口上的 IPv4 地址（CIDR 字符串）。
func IPv4Addrs(name string) ([]string, error) {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return nil, err
	}
	addrs, err := netlink.AddrList(link, netlink.FAMILY_V4)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range addrs {
		if a.IPNet != nil {
			out = append(out, a.IPNet.String())
		}
	}
	return out, nil
}

// LinkUp 返回接口是否处于 UP 状态。
func LinkUp(name string) (bool, error) {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return false, err
	}
	return link.Attrs().Flags&net.FlagUp != 0, nil
}

// GenerateKey 生成新的私钥与其公钥。
func GenerateKey() (priv, pub string, err error) {
	k, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		return "", "", err
	}
	return k.String(), k.PublicKey().String(), nil
}

// GeneratePSK 生成预共享密钥。
func GeneratePSK() (string, error) {
	k, err := wgtypes.GenerateKey()
	if err != nil {
		return "", err
	}
	return k.String(), nil
}

// PublicOf 由私钥推导公钥。
func PublicOf(priv string) (string, error) {
	k, err := wgtypes.ParseKey(priv)
	if err != nil {
		return "", err
	}
	return k.PublicKey().String(), nil
}
