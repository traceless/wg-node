// Package wg 封装 netlink / wgctrl，提供内核 WireGuard 设备的声明式操作。
package wg

import (
	"fmt"
	"net"
	"os/exec"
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
	// 接口自身地址的直连路由必须保留。SyncAddrs 用 RouteReplace 补的直连路由
	// proto 是 boot 而不是 kernel，只按 proto 跳过仍会把它删掉，导致隧道回程
	// 流量无路可走（"能连不能上"），并且健康检查每轮都判定不一致而反复下发。
	self := map[string]bool{}
	if addrs, aerr := netlink.AddrList(link, netlink.FAMILY_ALL); aerr == nil {
		for _, a := range addrs {
			if a.IPNet == nil {
				continue
			}
			self[a.IPNet.String()] = true
			self[(&net.IPNet{IP: a.IP.Mask(a.IPNet.Mask), Mask: a.IPNet.Mask}).String()] = true
		}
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
		if self[r.Dst.String()] {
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

// DefaultRouteDevices 返回 main 表中 IPv4 默认路由的出接口名。
// 自检用：默认路由缺失，或默认路由指向隧道接口，都存在断网风险。
func DefaultRouteDevices() ([]string, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	for _, l := range links {
		names[l.Attrs().Index] = l.Attrs().Name
	}
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{Table: unix.RT_TABLE_MAIN}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range routes {
		if r.Dst != nil {
			if ones, _ := r.Dst.Mask.Size(); ones != 0 {
				continue
			}
		}
		if name, ok := names[r.LinkIndex]; ok {
			out = append(out, name)
		}
	}
	return out, nil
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
// exemptIfaces 非空时，为这些接口的入向流量加例外规则，直接查 main 表。
// 用入接口而不是源网段匹配：本机发出的报文源地址也在 LAN 网段内，
// 按源网段豁免会把路由器自身流量一起放开，导致接管失效。
func EnsurePolicyRouting(name string, mark, table int, exemptIfaces []string) error {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	if err := SetFirewallMark(name, mark); err != nil {
		return err
	}
	// 策略表里必须同时保留本机直连/内网路由，否则接管期间连管理面（同网段 SSH/Web）
	// 也会被塞进隧道；对端不允许转发到 LAN 时表现为整机失联。
	flushPolicyTable(table)
	copyMainRoutes(table, link.Attrs().Index)
	clearPolicyRules(table)

	base := policyBase(table)
	seen := map[string]bool{}
	slot := 0
	for _, iface := range exemptIfaces {
		if iface == "" || seen[iface] || slot >= maxExempt {
			continue
		}
		seen[iface] = true
		r := netlink.NewRule()
		r.Family = netlink.FAMILY_V4
		r.Priority = base + slot
		r.IifName = iface
		r.Table = unix.RT_TABLE_MAIN
		if err := netlink.RuleAdd(r); err != nil {
			return fmt.Errorf("写入 LAN 豁免规则失败: %w", err)
		}
		slot++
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
	r1.Priority = base + maxExempt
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
	r2.Priority = base + maxExempt + 1
	r2.Table = unix.RT_TABLE_MAIN
	r2.SuppressPrefixlen = 0
	return ensureRule(r2)
}

// flushPolicyTable 清空策略表里的历史路由，避免旧实例残留。
func flushPolicyTable(table int) {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{Table: table}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return
	}
	for _, r := range routes {
		rr := r
		netlink.RouteDel(&rr)
	}
}

// copyMainRoutes 把 main 表中的非默认路由复制进策略表，
// 保证内网、直连与管理网段在接管期间仍走本地接口。
func copyMainRoutes(table, tunnelIndex int) {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4, &netlink.Route{Table: unix.RT_TABLE_MAIN}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return
	}
	for _, r := range routes {
		if r.Dst == nil || r.Dst.Mask == nil {
			continue
		}
		if ones, _ := r.Dst.Mask.Size(); ones == 0 {
			continue // 默认路由由策略表自己的 default 接管
		}
		if r.LinkIndex == tunnelIndex {
			continue
		}
		nr := r
		nr.Table = table
		nr.Protocol = unix.RTPROT_BOOT
		nr.Flags = 0
		nr.MultiPath = nil
		netlink.RouteReplace(&nr)
	}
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

const (
	// maxExempt 是 LAN 豁免规则的最大条数（占用 base+0..base+2）。
	maxExempt = 3
	// policySlots 是每个实例占用的优先级槽位数：3 条豁免 + not fwmark + suppress，留余量。
	policySlots = 8
	// policyTableMin/Max 是本工具占用的策略路由表号范围，用于清理孤儿表。
	policyTableMin = 2000
	policyTableMax = 2799
)

// policyBase 返回某路由表对应的规则起始优先级。
func policyBase(table int) int { return 10000 + (table%800)*policySlots }

// policyLegacyBase 是旧版（每实例 2 个槽位）的起始优先级，仅用于清理升级前的残留。
func policyLegacyBase(table int) int { return 10000 + (table%800)*2 }

// clearPolicyRules 删除该表占用的全部规则，同时清理旧版布局的残留。
func clearPolicyRules(table int) {
	drop := map[int]bool{}
	base := policyBase(table)
	for i := 0; i < policySlots; i++ {
		drop[base+i] = true
	}
	old := policyLegacyBase(table)
	drop[old] = true
	drop[old+1] = true
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return
	}
	for _, r := range rules {
		// 成对规则必须一起删，只删 not fwmark 会留下 suppress 规则，
		// 导致主表默认路由被抑制、整机断网。
		if drop[r.Priority] {
			_ = netlink.RuleDel(&r)
		}
	}
}

// ClearPolicyRouting 删除该接口的策略路由规则与表。
func ClearPolicyRouting(table int) {
	clearPolicyRules(table)
	flushPolicyTable(table)
}

// CleanupOrphanPolicyTables 清理不在 known 里的策略表残留，返回被清理的表号。
// netlink 的 RouteList 默认只返回 main 表的路由，旧版清理逻辑因此删不掉策略表
// 里的路由：这些孤儿路由不参与转发，但会在 LuCI 的路由页里重复显示。
func CleanupOrphanPolicyTables(known map[int]bool) []int {
	routes, err := netlink.RouteListFiltered(netlink.FAMILY_V4,
		&netlink.Route{Table: unix.RT_TABLE_UNSPEC}, netlink.RT_FILTER_TABLE)
	if err != nil {
		return nil
	}
	orphan := map[int]bool{}
	for _, r := range routes {
		if r.Table >= policyTableMin && r.Table <= policyTableMax && !known[r.Table] {
			orphan[r.Table] = true
		}
	}
	// 只有能确认由本工具占用的表才清理：若该表被其它优先级的规则引用，
	// 说明同机有别的软件在用，整表删除会破坏对方的分流。
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return nil
	}
	foreign := map[int]bool{}
	for _, r := range rules {
		if orphan[r.Table] && !policyOwnsPriority(r.Table, r.Priority) {
			foreign[r.Table] = true
		}
	}
	var cleaned []int
	for t := range orphan {
		if foreign[t] {
			continue
		}
		clearPolicyRules(t)
		flushPolicyTable(t)
		cleaned = append(cleaned, t)
	}
	sort.Ints(cleaned)
	return cleaned
}

// policyOwnsPriority 判断优先级是否属于本工具为该表保留的规则槽位。
func policyOwnsPriority(table, priority int) bool {
	base := policyBase(table)
	if priority >= base && priority < base+policySlots {
		return true
	}
	old := policyLegacyBase(table)
	return priority == old || priority == old+1
}

// PolicyRoutingActive 判断该策略表是否已经有本工具的规则在生效。
// 用它代替内存状态做幂等判断：apply 时会清空策略规则，内存标记会与内核脱节。
func PolicyRoutingActive(table int) bool {
	rules, err := netlink.RuleList(netlink.FAMILY_V4)
	if err != nil {
		return false
	}
	for _, r := range rules {
		if r.Table == table && policyOwnsPriority(table, r.Priority) {
			return true
		}
	}
	return false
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

// PeerEndpoint 返回内核里指定 peer 当前的端点，未握手过时为空串。
func PeerEndpoint(device, pubkey string) string {
	st, err := Status(device)
	if err != nil {
		return ""
	}
	for _, p := range st.Peers {
		if p.PublicKey == pubkey {
			return p.Endpoint
		}
	}
	return ""
}

// SetPeerEndpoint 只更新指定 peer 的端点：不重建设备、不改监听端口，
// 供域名端点（DDNS / IPv6 前缀轮换）在断线后重新解析并接管。
func SetPeerEndpoint(device, pubkey, endpoint string) error {
	pk, err := wgtypes.ParseKey(pubkey)
	if err != nil {
		return fmt.Errorf("peer 公钥非法: %w", err)
	}
	ua, err := net.ResolveUDPAddr("udp", endpoint)
	if err != nil {
		return fmt.Errorf("endpoint 解析失败 %q: %w", endpoint, err)
	}
	c, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer c.Close()
	return c.ConfigureDevice(device, wgtypes.Config{
		Peers: []wgtypes.PeerConfig{{PublicKey: pk, Endpoint: ua, UpdateOnly: true}},
	})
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

// PrimaryIPv4 返回本机第一个非回环、非 WireGuard 接口的 IPv4 地址，
// 优先 br-lan，用作服务端「公网地址」的默认值。
func PrimaryIPv4() string {
	links, err := netlink.LinkList()
	if err != nil {
		return ""
	}
	fallback := ""
	for _, l := range links {
		name := l.Attrs().Name
		if name == "lo" || strings.HasPrefix(name, "wg") {
			continue
		}
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a.IP == nil || a.IP.IsLoopback() || a.IP.IsLinkLocalUnicast() {
				continue
			}
			if name == "br-lan" {
				return a.IP.String()
			}
			if fallback == "" {
				fallback = a.IP.String()
			}
		}
	}
	return fallback
}

// defaultRouteLinkName 返回主表默认路由的出接口名，找不到时返回空串。
// 默认路由的 Dst 可能是 nil，也可能是 0.0.0.0/0，两种都要识别。
func defaultRouteLinkName() string {
	routes, err := netlink.RouteList(nil, netlink.FAMILY_V4)
	if err != nil {
		return ""
	}
	for _, r := range routes {
		if r.Dst != nil {
			if ones, _ := r.Dst.Mask.Size(); ones != 0 {
				continue
			}
		}
		if r.LinkIndex <= 0 {
			continue
		}
		if l, err := netlink.LinkByIndex(r.LinkIndex); err == nil {
			return l.Attrs().Name
		}
	}
	return ""
}

// LANSubnets 返回本机可用的局域网网段（按 /24 归并），供客户端实例的 LAN 出隧道 SNAT 使用。
// 排除回环、WireGuard、WAN 接口以及容器/隧道类虚拟接口。
// WAN 由「默认路由口 + UCI network 里 wan/wan6 的设备」共同判定：开机早期默认路由尚未
// 建立，只看默认路由会把 WAN 网段误当成 LAN 写进 SNAT 规则。
// 旁路由场景下默认路由从 LAN 口出（网关是主路由），此时该口仍属 UCI lan，不会被当成 WAN。
func LANSubnets() []string {
	wan := wanLinkNames()
	links, err := netlink.LinkList()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, l := range links {
		name := l.Attrs().Name
		if name == "lo" || strings.HasPrefix(name, "wg") || wan[name] || isWanLikeLink(name) || isVirtualLink(name) {
			continue
		}
		if l.Attrs().OperState == netlink.OperDown {
			continue
		}
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a.IPNet == nil || a.IP == nil || a.IP.IsLoopback() || a.IP.IsLinkLocalUnicast() {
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

// wanLinkNames 返回应视为 WAN 的接口名集合：默认路由口，加上 UCI network 里
// wan/wan6 绑定的设备。后者用于覆盖开机早期默认路由还没建立的窗口。
// 旁路由的默认路由从 LAN 口出，该口在 UCI 里登记为 lan 时不计入 WAN。
func wanLinkNames() map[string]bool {
	out := map[string]bool{}
	if n := defaultRouteLinkName(); n != "" && !isUCILANDevice(n) {
		out[n] = true
	}
	for _, key := range []string{
		"network.wan.device", "network.wan.ifname",
		"network.wan6.device", "network.wan6.ifname",
	} {
		if v := uciGet(key); v != "" {
			out[v] = true
		}
	}
	return out
}

// isUCILANDevice 判断设备是否绑定在 UCI 的 lan 网络上。
// 旁路由没有独立 WAN，默认路由往往从 br-lan 出，这种口不能当成 WAN 排除。
func isUCILANDevice(dev string) bool {
	for _, key := range []string{"network.lan.device", "network.lan.ifname"} {
		for _, f := range strings.Fields(uciGet(key)) {
			if f == dev {
				return true
			}
		}
	}
	return false
}

// uciGet 读取 UCI 配置项；非 OpenWrt 环境或键不存在时返回空串。
func uciGet(key string) string {
	out, err := exec.Command("uci", "-q", "get", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// isWanLikeLink 兜底判断典型的上行接口名（PPPoE、移动网络、USB 共享），
// 用于 UCI 里没登记、默认路由又尚未建立的开机早期。
func isWanLikeLink(name string) bool {
	for _, p := range []string{
		"wan", "ppp", "pppoe", "usb", "wwan", "rmnet", "lte", "modem",
	} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// isVirtualLink 判断容器/隧道类虚拟接口，这些网段不应写进 LAN 出隧道的 SNAT。
func isVirtualLink(name string) bool {
	for _, p := range []string{
		"docker", "veth", "virbr", "tun", "tap", "zt", "tailscale",
		"lxcbr", "lxdbr", "cni", "kube", "dummy",
	} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// LANInterfaces 返回本机 LAN 侧（非 WAN、非隧道、非 loopback）的接口名。
// 全局接管时按入接口豁免这些接口的转发流量，使「本机 LAN 不经过隧道」仍然成立。
func LANInterfaces() []string {
	wan := defaultRouteLinkName()
	links, err := netlink.LinkList()
	if err != nil {
		return nil
	}
	var all, nonWan []string
	seenAll := map[string]bool{}
	seenNon := map[string]bool{}
	for _, l := range links {
		name := l.Attrs().Name
		if name == "lo" || strings.HasPrefix(name, "wg") {
			continue
		}
		if l.Attrs().OperState == netlink.OperDown {
			continue
		}
		addrs, err := netlink.AddrList(l, netlink.FAMILY_V4)
		if err != nil || len(addrs) == 0 {
			continue
		}
		if !seenAll[name] {
			seenAll[name] = true
			all = append(all, name)
		}
		if name != wan && !seenNon[name] {
			seenNon[name] = true
			nonWan = append(nonWan, name)
		}
	}
	out := nonWan
	if len(out) == 0 {
		out = all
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
