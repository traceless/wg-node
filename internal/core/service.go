// Package core 实现实例与对端的业务规则，并负责把期望态下发到内核。
package core

import (
	"errors"
	"fmt"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/traceless/wg-node/internal/fw"
	"github.com/traceless/wg-node/internal/store"
	"github.com/traceless/wg-node/internal/wg"
)

// ErrNotFound 表示目标实例或客户端不存在。
var ErrNotFound = errors.New("对象不存在")

// Service 是业务层入口。
type Service struct {
	st *store.Store
	// mu 保护实例配置的读取-修改-下发；防火墙应用放在锁外，用 fwMu 单独串行化，
	// 避免 fw4 reload 这类外部命令阻塞其它写操作。
	mu    sync.Mutex
	fwMu  sync.Mutex
	fwOK  bool
	fwErr error
}

// New 构造业务层。
func New(st *store.Store) *Service { return &Service{st: st} }

// InstanceInput 是新建实例的入参。
type InstanceInput struct {
	Name          string      `json:"name"`
	Description   string      `json:"description"`
	Role          string      `json:"role"`
	Address4      string      `json:"address4"`
	Address6      string      `json:"address6"`
	ListenPort    int         `json:"listen_port"`
	MTU           int         `json:"mtu"`
	DNS           string      `json:"dns"`
	Endpoint      string      `json:"endpoint"`
	NAT           bool        `json:"nat"`
	AllowRouter   *bool       `json:"allow_router"`
	Isolate       bool        `json:"isolate_clients"`
	AllowUpstream bool        `json:"allow_upstream"`
	LANViaTunnel  bool        `json:"lan_via_tunnel"`
	LANSnat       *bool       `json:"lan_snat"`
	LANSubnets    []string    `json:"lan_subnets"`
	Enabled       *bool       `json:"enabled"`
	Peer          *store.Peer `json:"peer"`
	PrivateKey    string      `json:"private_key"`
}

// ClientInput 是新增/编辑客户端的入参。
type ClientInput struct {
	Name          string   `json:"name"`
	AllowedIPs    string   `json:"allowed_ips"`
	DNS           string   `json:"dns"`
	Expires       FlexInt  `json:"expires"`
	RemoteSubnets []string `json:"remote_subnets"`
	MTU           string   `json:"mtu"`
}

// FlexInt 兼容 JSON 里的数字与字符串（前端日期控件传的是字符串）。
type FlexInt int64

func (f *FlexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), "\"")
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return fmt.Errorf("无效的整数: %s", string(b))
	}
	*f = FlexInt(v)
	return nil
}

func (f FlexInt) MarshalJSON() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(f), 10)), nil
}

// lanExempt 返回全局接管时需要按入接口豁免的 LAN 侧接口。
// 开启「本机 LAN 经隧道出网」时返回 nil，LAN 流量与路由器自身一致走隧道。
func lanExempt(i store.Instance) []string {
	if i.LANViaTunnel {
		return nil
	}
	ifaces := wg.LANInterfaces()
	return ifaces
}

// CreateInstance 新建实例并立即下发。
// routeAliveWindow 判定上游是否可用的握手时效：超过该时间没有新握手视为隧道已断。
const routeAliveWindow = 150 * time.Second

// recentHandshake 判断实例是否有过时效内的握手。
func recentHandshake(name string) bool {
	st, err := wg.Status(name)
	if err != nil {
		return false
	}
	for _, p := range st.Peers {
		if !p.LastHandshake.IsZero() && time.Since(p.LastHandshake) < routeAliveWindow {
			return true
		}
	}
	return false
}

// syncDefaultRoute 依据最近握手时间启用或撤销默认路由接管（fail-open）。
// 是否已接管以内核里的策略规则为准，因此可以每 10 秒无副作用地重复调用。
func (s *Service) syncDefaultRoute(i store.Instance) {
	mark, table := wg.PolicyIDs(i.Name)
	alive := recentHandshake(i.Name)
	active := wg.PolicyRoutingActive(table)
	switch {
	case alive && !active:
		if err := wg.EnsurePolicyRouting(i.Name, mark, table, lanExempt(i)); err != nil {
			log.Printf("[%s] 启用默认路由接管失败: %v", i.Name, err)
			return
		}
		log.Printf("[%s] 上游握手正常，已接管默认路由", i.Name)
	case !alive && active:
		wg.ClearPolicyRouting(table)
		log.Printf("[%s] 上游 %d 秒未握手，已撤销默认路由接管（回落到本机 WAN）",
			i.Name, int(routeAliveWindow.Seconds()))
	}
}

// StartRouteMonitor 启动默认路由接管的健康监控：每 10 秒复核握手状态，
// 隧道断开立即撤销接管，恢复后重新接管，避免 LAN 流量长时间灌进死隧道。
func (s *Service) StartRouteMonitor() {
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for range t.C {
			cfg := s.st.Snapshot()
			if cfg == nil {
				continue
			}
			for _, i := range cfg.Instances {
				if !i.Enabled || i.Role != "client" || i.Peer == nil || i.Peer.RouteMode != "default" {
					continue
				}
				s.syncDefaultRoute(i)
			}
		}
	}()
}

// StartEndpointGuard 启动端点守护：每 60 秒对配置里使用域名的客户端端点做重解析。
// 只有「握手已超时」且「解析结果与内核当前端点不一致」时才更新，避免与内核的
// endpoint roaming 抢地址，也不在链路正常时来回切换。
func (s *Service) StartEndpointGuard() {
	go func() {
		t := time.NewTicker(60 * time.Second)
		defer t.Stop()
		for range t.C {
			cfg := s.st.Snapshot()
			if cfg == nil {
				continue
			}
			for _, i := range cfg.Instances {
				s.syncPeerEndpoint(i)
			}
		}
	}()
}

// syncPeerEndpoint 处理单个实例的域名端点漂移。
func (s *Service) syncPeerEndpoint(i store.Instance) {
	if !i.Enabled || i.Role != "client" || i.Peer == nil || i.Peer.Endpoint == "" {
		return
	}
	host, _, err := net.SplitHostPort(i.Peer.Endpoint)
	if err != nil || net.ParseIP(strings.Trim(host, "[]")) != nil {
		// 非法写法或字面 IP：没有漂移的可能，不需要守护。
		return
	}
	if recentHandshake(i.Name) {
		return
	}
	ua, rerr := net.ResolveUDPAddr("udp", i.Peer.Endpoint)
	if rerr != nil {
		// DNS 暂时不可用，留到下一个周期重试。
		log.Printf("[%s] 端点域名解析失败，稍后重试: %v", i.Name, rerr)
		return
	}
	cur := wg.PeerEndpoint(i.Name, i.Peer.PublicKey)
	next := ua.String()
	if cur == next {
		return
	}
	if err := wg.SetPeerEndpoint(i.Name, i.Peer.PublicKey, i.Peer.Endpoint); err != nil {
		log.Printf("[%s] 刷新端点失败: %v", i.Name, err)
		return
	}
	log.Printf("[%s] 端点已按域名重新解析: %s -> %s", i.Name, cur, next)
}

// maybeApplyDefaultRoute 等上游握手成功后再接管默认路由。
// 上游不可达时直接接管会把整机流量灌进死隧道，导致设备失联，因此握手失败就不启用。
func (s *Service) maybeApplyDefaultRoute(i store.Instance) {
	if i.Role != "client" || i.Peer == nil || i.Peer.RouteMode != "default" {
		return
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if recentHandshake(i.Name) {
			s.syncDefaultRoute(i)
			return
		}
		time.Sleep(time.Second)
	}
	_, table := wg.PolicyIDs(i.Name)
	wg.ClearPolicyRouting(table)
	log.Printf("[%s] 上游 15 秒内未握手，暂不接管默认路由（本机上网不受影响）", i.Name)
}

// ImportInstance 从标准客户端配置文本创建 role=client 的实例。
// 其余选项（两个方向的内网访问开关、SNAT、LAN 网段）沿用入参。
func (s *Service) ImportInstance(conf string, in InstanceInput) (store.Instance, error) {
	parsed, err := ParseClientConf(conf)
	if err != nil {
		return store.Instance{}, err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		used := map[string]bool{}
		for _, i := range s.st.Snapshot().Instances {
			used[i.Name] = true
		}
		for n := 0; n < 100; n++ {
			cand := fmt.Sprintf("wgn%d", n)
			if !used[cand] {
				in.Name = cand
				break
			}
		}
	}
	in.Role = "client"
	in.Address4 = parsed.Address4
	in.Address6 = parsed.Address6
	in.DNS = parsed.DNS
	in.MTU = parsed.MTU
	in.PrivateKey = parsed.PrivateKey
	in.Peer = &store.Peer{
		PublicKey:    parsed.PublicKey,
		PresharedKey: parsed.PresharedKey,
		Endpoint:     parsed.Endpoint,
		AllowedIPs:   parsed.AllowedIPs,
		Keepalive:    parsed.Keepalive,
	}
	return s.CreateInstance(in)
}

// normalizeLANSubnets 过滤非法网段并去重排序，防止把 0.0.0.0/0 之类误写进 SNAT。
func normalizeLANSubnets(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, raw := range in {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		_, n, err := net.ParseCIDR(raw)
		if err != nil {
			continue
		}
		v := n.String()
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// resolveLANSnat 未显式指定时，LAN 经隧道出网默认开启 SNAT。
func resolveLANSnat(v *bool, lanViaTunnel bool) bool {
	if !lanViaTunnel {
		return false
	}
	if v == nil {
		return true
	}
	return *v
}

func (s *Service) CreateInstance(in InstanceInput) (inst store.Instance, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()

	if in.Role == "" {
		in.Role = "server"
	}
	if in.Role != "server" && in.Role != "client" {
		return store.Instance{}, fmt.Errorf("未知角色: %s", in.Role)
	}
	if in.Name == "" {
		return store.Instance{}, errors.New("实例名不能为空")
	}
	cfg := s.st.Snapshot()
	for _, i := range cfg.Instances {
		if i.Name == in.Name {
			return store.Instance{}, fmt.Errorf("实例 %s 已存在", in.Name)
		}
	}

	sysSubnets, _ := wg.IPv4Subnets()
	sysPorts, _ := wg.ListenPorts()

	addr := in.Address4
	if addr == "" {
		prefix := nextFreeSubnet(cfg.Instances, sysSubnets)
		if prefix == "" {
			return store.Instance{}, errors.New("没有可用的 /24 网段")
		}
		addr = prefix + "1/24"
	}
	port := in.ListenPort
	if port == 0 {
		port = nextFreePort(cfg.Instances, sysPorts)
	}
	mtu := in.MTU
	if mtu == 0 {
		mtu = 1420
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	if in.Role == "client" {
		if in.Peer == nil || in.Peer.PublicKey == "" {
			return store.Instance{}, errors.New("客户端模式需要上级节点的公钥")
		}
		if in.Peer.Endpoint == "" {
			return store.Instance{}, errors.New("客户端模式需要上级节点的 Endpoint")
		}
		if in.Address4 == "" {
			return store.Instance{}, errors.New("客户端模式需要隧道地址，例如 10.9.0.2/32")
		}
		peer := *in.Peer
		if len(peer.AllowedIPs) == 0 {
			peer.AllowedIPs = []string{"0.0.0.0/0"}
		}
		if peer.Keepalive == 0 {
			peer.Keepalive = 25
		}
		peer.RouteMode = "split"
		for _, a := range peer.AllowedIPs {
			if a == "0.0.0.0/0" || a == "::/0" {
				peer.RouteMode = "default"
			}
		}
		priv := in.PrivateKey
		if priv == "" {
			generated, _, gerr := wg.GenerateKey()
			if gerr != nil {
				return store.Instance{}, gerr
			}
			priv = generated
		}
		// 留空表示自动探测：探测结果不落盘，每次应用防火墙时按当前接口重算。
		subs := normalizeLANSubnets(in.LANSubnets)
		inst = store.Instance{
			Name:          in.Name,
			Description:   strings.TrimSpace(in.Description),
			Role:          "client",
			Enabled:       enabled,
			PrivateKey:    priv,
			Address4:      in.Address4,
			MTU:           mtu,
			DNS:           in.DNS,
			AllowUpstream: in.AllowUpstream,
			LANViaTunnel:  in.LANViaTunnel,
			LANSnat:       resolveLANSnat(in.LANSnat, in.LANViaTunnel),
			LANSubnets:    subs,
			Peer:          &peer,
		}
		if err := s.st.Update(func(c *store.Config) error {
			c.Instances = append(c.Instances, inst)
			return nil
		}); err != nil {
			return store.Instance{}, err
		}
		if err := applyInstance(inst); err != nil {
			return inst, err
		}
		// 客户端实例同样要写 fw4 zone/forwarding 与隧道出网 SNAT（由 defer 统一应用）
		go s.maybeApplyDefaultRoute(inst)
		return inst, nil
	}

	priv, _, err := wg.GenerateKey()
	if err != nil {
		return store.Instance{}, err
	}
	// 服务端默认：允许客户端访问内网、客户端 DNS 1.1.1.1、公网地址取本机网卡地址
	allowRouter := true
	if in.AllowRouter != nil {
		allowRouter = *in.AllowRouter
	}
	dns := in.DNS
	if dns == "" {
		dns = "1.1.1.1"
	}
	endpoint := in.Endpoint
	if endpoint == "" {
		endpoint = wg.PrimaryIPv4()
	}
	inst = store.Instance{
		Name:           in.Name,
		Description:    strings.TrimSpace(in.Description),
		Role:           "server",
		Enabled:        enabled,
		PrivateKey:     priv,
		ListenPort:     port,
		Address4:       addr,
		MTU:            mtu,
		DNS:            dns,
		Endpoint:       endpoint,
		NAT:            in.NAT,
		AllowRouter:    allowRouter,
		IsolateClients: in.Isolate,
		Clients:        []store.Client{},
	}
	if err := s.st.Update(func(c *store.Config) error {
		c.Instances = append(c.Instances, inst)
		return nil
	}); err != nil {
		return store.Instance{}, err
	}
	if err := applyInstance(inst); err != nil {
		// 配置已落盘但下发失败：把刚创建的实例撤掉，避免配置与内核不一致。
		s.restoreInstance(inst.Name, nil)
		return inst, err
	}
	return inst, nil
}

// restoreInstance 把实例恢复为 prev（nil 表示删除该实例），用于下发失败后的回滚。
func (s *Service) restoreInstance(name string, prev *store.Instance) {
	_ = s.st.Update(func(c *store.Config) error {
		if prev == nil {
			out := c.Instances[:0]
			for _, i := range c.Instances {
				if i.Name != name {
					out = append(out, i)
				}
			}
			c.Instances = out
			return nil
		}
		for idx := range c.Instances {
			if c.Instances[idx].Name == name {
				c.Instances[idx] = *prev
			}
		}
		return nil
	})
}

// findInstance 返回指定实例的副本，用于下发失败时回滚。
func (s *Service) findInstance(name string) (store.Instance, bool) {
	snap := s.st.Snapshot()
	if snap == nil {
		return store.Instance{}, false
	}
	for _, i := range snap.Instances {
		if i.Name == name {
			return i, true
		}
	}
	return store.Instance{}, false
}

// SetEnabled 启停实例：停用时撤销策略路由并移除设备，启用时重新下发。
func (s *Service) SetEnabled(name string, enabled bool) (updated store.Instance, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	if err := s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			if c.Instances[idx].Name != name {
				continue
			}
			c.Instances[idx].Enabled = enabled
			updated = c.Instances[idx]
			return nil
		}
		return ErrNotFound
	}); err != nil {
		return store.Instance{}, err
	}
	prev, hasPrev := s.findInstance(name)
	if enabled {
		if aerr := applyInstance(updated); aerr != nil {
			if hasPrev {
				s.restoreInstance(name, &prev)
			}
			return prev, fmt.Errorf("启用失败，配置已回滚: %w", aerr)
		}
		return updated, nil
	}
	// 停用只把接口置 DOWN：保留私钥、peer、端口与 ifindex，重新启用时不删了重建，
	// 与服务停止（Teardown）和启动对账（applyInstance）的语义保持一致。
	_, table := wg.PolicyIDs(name)
	wg.ClearPolicyRouting(table)
	if derr := wg.SetDown(name); derr != nil {
		if hasPrev {
			s.restoreInstance(name, &prev)
		}
		return prev, fmt.Errorf("停用失败，配置已回滚: %w", derr)
	}
	return updated, nil
}

// DeleteInstance 删除实例并从内核移除接口。
func (s *Service) DeleteInstance(name string) (err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	found := false
	if err := s.st.Update(func(c *store.Config) error {
		out := c.Instances[:0]
		for _, i := range c.Instances {
			if i.Name == name {
				found = true
				continue
			}
			out = append(out, i)
		}
		c.Instances = out
		return nil
	}); err != nil {
		return err
	}
	if !found {
		return ErrNotFound
	}
	if _, table := wg.PolicyIDs(name); true {
		wg.ClearPolicyRouting(table)
	}
	return wg.RemoveDevice(name)
}

// Teardown 停用全部实例接口并撤销策略路由与防火墙，用于显式停止服务。
// 接口置为 DOWN 而不删除：私钥、peer、端口都留在内核里，重新启动直接复用；
// 配置仍是唯一真值，下次启动按 config.json 重新对账。
func (s *Service) Teardown() (errs []error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg := s.st.Snapshot()
	for _, i := range cfg.Instances {
		_, table := wg.PolicyIDs(i.Name)
		wg.ClearPolicyRouting(table)
		if err := wg.SetDown(i.Name); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
		}
	}

	// 用空实例列表同步防火墙：删除 fw4 段并清空独立表。
	empty := *cfg
	empty.Instances = nil
	s.fwMu.Lock()
	defer s.fwMu.Unlock()
	if err := fw.Apply(&empty); err != nil && !errors.Is(err, fw.ErrUnavailable) {
		errs = append(errs, err)
	}
	return errs
}

// UpdateInstance 更新服务器设置并增量下发。
func (s *Service) UpdateInstance(name string, in InstanceInput) (updated store.Instance, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	prev, hasPrev := s.findInstance(name)
	err = s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != name {
				continue
			}
			if in.Address4 != "" && in.Address4 != i.Address4 {
				if len(i.Clients) > 0 {
					return errors.New("已有客户端时不能修改隧道网段")
				}
				i.Address4 = in.Address4
			}
			if in.Address6 != "" && in.Address6 != i.Address6 {
				if len(i.Clients) > 0 {
					return errors.New("已有客户端时不能修改隧道网段")
				}
				i.Address6 = in.Address6
			}
			if in.ListenPort > 0 {
				i.ListenPort = in.ListenPort
			}
			if in.MTU > 0 {
				i.MTU = in.MTU
			}
			if in.DNS != "" {
				i.DNS = in.DNS
			}
			i.Endpoint = in.Endpoint
			if i.Endpoint == "" && i.Role == "server" {
				// 与创建路径保持一致：留空表示取本机网卡地址
				i.Endpoint = wg.PrimaryIPv4()
			}
			i.Description = strings.TrimSpace(in.Description)
			i.NAT = in.NAT
			if in.AllowRouter != nil {
				i.AllowRouter = *in.AllowRouter
			}
			i.IsolateClients = in.Isolate
			if in.Enabled != nil {
				i.Enabled = *in.Enabled
			}
			// 客户端角色：两个方向的内网访问开关互相独立
			if i.Role == "client" {
				i.AllowUpstream = in.AllowUpstream
				i.LANViaTunnel = in.LANViaTunnel
				i.LANSnat = resolveLANSnat(in.LANSnat, in.LANViaTunnel)
				// 留空表示自动探测；探测结果不落盘，应用时按当前接口重算。
				i.LANSubnets = normalizeLANSubnets(in.LANSubnets)
			}
			if i.Role == "client" && in.Peer != nil {
				peer := *in.Peer
				if len(peer.AllowedIPs) == 0 {
					peer.AllowedIPs = []string{"0.0.0.0/0"}
				}
				if peer.Keepalive == 0 {
					peer.Keepalive = 25
				}
				peer.RouteMode = "split"
				for _, a := range peer.AllowedIPs {
					if a == "0.0.0.0/0" || a == "::/0" {
						peer.RouteMode = "default"
					}
				}
				if in.PrivateKey != "" {
					i.PrivateKey = in.PrivateKey
				}
				i.Peer = &peer
			}
			updated = *i
			return nil
		}
		return ErrNotFound
	})
	if err != nil {
		return store.Instance{}, err
	}
	if aerr := applyInstance(updated); aerr != nil {
		if hasPrev {
			s.restoreInstance(name, &prev)
		}
		return store.Instance{}, fmt.Errorf("下发失败，配置已回滚: %w", aerr)
	}
	// apply 会清掉默认接管的策略规则，改完配置后重新等握手，成功再接管
	if updated.Role == "client" && updated.Peer != nil && updated.Peer.RouteMode == "default" {
		go s.maybeApplyDefaultRoute(updated)
	}
	return updated, nil
}

// AddClient 新增客户端，返回客户端与它的 .conf 文本。
func (s *Service) AddClient(instName string, in ClientInput) (cl store.Client, conf string, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	if in.Name == "" {
		return store.Client{}, "", errors.New("客户端名称不能为空")
	}
	if msg := validateMTU(in.MTU); msg != "" {
		return store.Client{}, "", errors.New(msg)
	}
	if msg := validateClientNets(in); msg != "" {
		return store.Client{}, "", errors.New(msg)
	}
	cfg := s.st.Snapshot()
	var inst *store.Instance
	for idx := range cfg.Instances {
		if cfg.Instances[idx].Name == instName {
			inst = &cfg.Instances[idx]
			break
		}
	}
	if inst == nil {
		return store.Client{}, "", ErrNotFound
	}
	host, err := nextClientHost(*inst)
	if err != nil {
		return store.Client{}, "", err
	}
	priv, pub, err := wg.GenerateKey()
	if err != nil {
		return store.Client{}, "", err
	}
	psk, err := wg.GeneratePSK()
	if err != nil {
		return store.Client{}, "", err
	}
	allowed := in.AllowedIPs
	if allowed == "" {
		allowed = "0.0.0.0/0"
	}
	cl = store.Client{
		ID:               "c_" + randomID(),
		Name:             in.Name,
		PublicKey:        pub,
		PrivateKey:       priv,
		PresharedKey:     psk,
		Address4:         host,
		ClientAllowedIPs: allowed,
		ClientDNS:        in.DNS,
		ClientMTU:        in.MTU,
		RemoteSubnets:    in.RemoteSubnets,
		Expires:          int64(in.Expires),
	}
	if err := s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			if c.Instances[idx].Name == instName {
				c.Instances[idx].Clients = append(c.Instances[idx].Clients, cl)
				return nil
			}
		}
		return ErrNotFound
	}); err != nil {
		return store.Client{}, "", err
	}
	after := s.st.Snapshot()
	for _, i := range after.Instances {
		if i.Name == instName {
			if err := applyInstance(i); err != nil {
				return cl, "", err
			}
			text, err := ClientConf(i, cl)
			return cl, text, err
		}
	}
	return cl, "", nil
}

// UpdateClient 编辑客户端（名称、分流、DNS、到期、对端网段、MTU）。
func (s *Service) UpdateClient(instName, id string, in ClientInput) (updated store.Client, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	if msg := validateMTU(in.MTU); msg != "" {
		return store.Client{}, errors.New(msg)
	}
	if msg := validateClientNets(in); msg != "" {
		return store.Client{}, errors.New(msg)
	}
	err = s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != instName {
				continue
			}
			for cidx := range i.Clients {
				cl := &i.Clients[cidx]
				if cl.ID != id {
					continue
				}
				if in.Name != "" {
					cl.Name = in.Name
				}
				if in.AllowedIPs != "" {
					cl.ClientAllowedIPs = in.AllowedIPs
				}
				cl.ClientDNS = in.DNS
				cl.ClientMTU = in.MTU
				cl.RemoteSubnets = in.RemoteSubnets
				cl.Expires = int64(in.Expires)
				updated = *cl
				return nil
			}
			return ErrNotFound
		}
		return ErrNotFound
	})
	if err != nil {
		return store.Client{}, err
	}
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == instName {
			err = applyInstance(i)
			return updated, err
		}
	}
	return updated, nil
}

// DeleteClient 删除客户端。
func (s *Service) DeleteClient(instName, id string) (err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	err = s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != instName {
				continue
			}
			for cidx := range i.Clients {
				if i.Clients[cidx].ID == id {
					i.Clients = append(i.Clients[:cidx], i.Clients[cidx+1:]...)
					return nil
				}
			}
			return ErrNotFound
		}
		return ErrNotFound
	})
	if err != nil {
		return err
	}
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == instName {
			return applyInstance(i)
		}
	}
	return nil
}

// ToggleClient 启用或禁用客户端。
func (s *Service) ToggleClient(instName, id string, disabled bool) (err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	err = s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			if i.Name != instName {
				continue
			}
			for cidx := range i.Clients {
				if i.Clients[cidx].ID == id {
					i.Clients[cidx].Disabled = disabled
					return nil
				}
			}
			return ErrNotFound
		}
		return ErrNotFound
	})
	if err != nil {
		return err
	}
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == instName {
			return applyInstance(i)
		}
	}
	return nil
}

// ClientConf 生成某个客户端的 .conf 文本。
func (s *Service) ClientConf(instName, id string) (string, error) {
	for _, i := range s.st.Snapshot().Instances {
		if i.Name != instName {
			continue
		}
		for _, cl := range i.Clients {
			if cl.ID == id {
				return ClientConf(i, cl)
			}
		}
		return "", ErrNotFound
	}
	return "", ErrNotFound
}

// ReconcileAll 把全部实例的期望态与内核对齐，并清理已删除实例的接口。
func (s *Service) ReconcileAll() (errs []error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); ferr != nil {
			errs = append(errs, ferr)
		}
	}()
	cfg := s.st.Snapshot()
	known := map[string]bool{}
	knownTables := map[int]bool{}
	for _, i := range cfg.Instances {
		known[i.Name] = true
		if i.Enabled && i.Role == "client" && i.Peer != nil && i.Peer.RouteMode == "default" {
			_, table := wg.PolicyIDs(i.Name)
			knownTables[table] = true
		}
		if !i.Enabled {
			// 只需确保设备不存在，不存在就什么都不做
			if _, err := wg.Status(i.Name); err == nil {
				if err := applyInstance(i); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
				}
			}
			continue
		}
		reason := instanceHealthIssue(i)
		if reason == "" {
			// 健康时也要复核默认路由接管：上游断掉就撤销，避免把整机流量灌进死隧道
			if i.Role == "client" && i.Peer != nil && i.Peer.RouteMode == "default" {
				s.syncDefaultRoute(i)
			}
			continue
		}
		if err := applyInstance(i); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", i.Name, err))
		} else {
			log.Printf("[%s] 对账发现不一致（%s），已重新下发", i.Name, reason)
			// 重新下发会清掉策略规则，交给后台等握手后再接管
			if i.Role == "client" && i.Peer != nil && i.Peer.RouteMode == "default" {
				go s.maybeApplyDefaultRoute(i)
			}
		}
	}
	if managed, err := wg.ListManaged(); err == nil {
		for _, name := range managed {
			if !known[name] {
				if err := wg.RemoveDevice(name); err != nil {
					errs = append(errs, fmt.Errorf("清理 %s: %w", name, err))
				}
			}
		}
	} else {
		errs = append(errs, err)
	}
	// 清理已删除/已停用实例遗留的策略路由表（历史版本删不干净）
	if cleaned := wg.CleanupOrphanPolicyTables(knownTables); len(cleaned) > 0 {
		log.Printf("清理残留策略路由表: %v", cleaned)
	}
	return errs
}

// instanceHealthy 判断内核状态是否已与配置一致，用于避免无意义的下发。
func instanceHealthy(i store.Instance) bool {
	return instanceHealthIssue(i) == ""
}

// instanceHealthIssue 返回内核状态与配置不一致的第一处原因，健康时返回空串。
// 保留具体原因是为了在周期对账的日志里能直接看出为什么重新下发。
func instanceHealthIssue(i store.Instance) string {
	st, err := wg.Status(i.Name)
	if err != nil {
		return "接口不可用"
	}
	if i.ListenPort > 0 && st.ListenPort != i.ListenPort {
		return fmt.Sprintf("监听端口不一致（配置 %d，实际 %d）", i.ListenPort, st.ListenPort)
	}
	want := map[string]bool{}
	if i.Role == "client" && i.Peer != nil {
		want[i.Peer.PublicKey] = true
	} else {
		for _, c := range i.Clients {
			if !c.Disabled {
				want[c.PublicKey] = true
			}
		}
	}
	if len(st.Peers) != len(want) {
		return fmt.Sprintf("peer 数量不一致（配置 %d，实际 %d）", len(want), len(st.Peers))
	}
	for _, p := range st.Peers {
		if !want[p.PublicKey] {
			return "存在配置里没有的 peer"
		}
	}
	if i.Address4 != "" {
		actual, err := wg.IPv4Addrs(i.Name)
		if err != nil {
			return "读取接口地址失败"
		}
		if !sameIPv4(actual, i.Address4) {
			return fmt.Sprintf("接口地址不一致（配置 %s，实际 %s）", i.Address4, strings.Join(actual, ","))
		}
		// 直连路由缺失时必须重新下发，否则回程流量会走到 WAN。
		// /32 是单机地址，本身不需要网段路由（内核只留一条 host 路由），跳过检查，
		// 否则客户端会每轮对账都被判定为不健康并重复下发。
		if _, subnet, err := net.ParseCIDR(i.Address4); err == nil {
			if ones, bits := subnet.Mask.Size(); ones < bits && !wg.RouteExists(i.Name, subnet.String()) {
				return "直连路由缺失 " + subnet.String()
			}
		}
	}
	if up, err := wg.LinkUp(i.Name); err == nil && !up {
		return "接口未 UP"
	}
	return ""
}

// syncFirewall 重新生成并应用防火墙规则；nft 不可用时静默跳过。
func (s *Service) syncFirewall() error {
	s.fwMu.Lock()
	defer s.fwMu.Unlock()
	cfg := s.st.Snapshot()
	// LAN 网段留空表示自动探测：不落盘，每次应用时按当前接口重算，
	// 避免 LAN 网段或接口变化后 SNAT 规则滞后。
	if subs := wg.LANSubnets(); len(subs) > 0 {
		for idx := range cfg.Instances {
			inst := &cfg.Instances[idx]
			if inst.Role != "client" || len(inst.LANSubnets) > 0 {
				continue
			}
			// 出方向（LAN 经隧道）与入方向（上级访问内网 SNAT）都需要本机 LAN 网段。
			if inst.LANViaTunnel || inst.AllowUpstream {
				inst.LANSubnets = subs
			}
		}
	}
	fw.EnsureForwarding(cfg)
	err := fw.Apply(cfg)
	if errors.Is(err, fw.ErrUnavailable) {
		s.fwOK = false
		s.fwErr = nil
		return nil
	}
	s.fwOK = err == nil
	s.fwErr = err
	return err
}

// FirewallState 返回防火墙应用状态，供 /system 展示。
func (s *Service) FirewallState() (available bool, errMsg string) {
	s.fwMu.Lock()
	defer s.fwMu.Unlock()
	if !fw.Available() {
		return false, ""
	}
	if s.fwErr != nil {
		return true, s.fwErr.Error()
	}
	return true, ""
}

// EnforceExpiry 禁用已到期客户端，返回被禁用的数量。
func (s *Service) EnforceExpiry() (changed int, err error) {
	s.mu.Lock()
	defer func() {
		s.mu.Unlock()
		if ferr := s.syncFirewall(); err == nil {
			err = ferr
		}
	}()
	now := time.Now().Unix()
	changed = 0
	touched := map[string]bool{}
	if err := s.st.Update(func(c *store.Config) error {
		for idx := range c.Instances {
			i := &c.Instances[idx]
			for cidx := range i.Clients {
				cl := &i.Clients[cidx]
				if cl.Expires > 0 && cl.Expires < now && !cl.Disabled {
					cl.Disabled = true
					changed++
					touched[i.Name] = true
				}
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	if changed == 0 {
		return 0, nil
	}
	for _, i := range s.st.Snapshot().Instances {
		if touched[i.Name] {
			if err := applyInstance(i); err != nil {
				return changed, err
			}
			if i.Role == "client" && i.Peer != nil && i.Peer.RouteMode == "default" {
				go s.maybeApplyDefaultRoute(i)
			}
		}
	}
	return changed, nil
}

// applyInstance 把单个实例的期望态下发到内核。
func applyInstance(i store.Instance) error {
	if !i.Enabled {
		return wg.SetDown(i.Name)
	}
	if _, err := wg.EnsureDevice(i.Name, i.MTU); err != nil {
		return err
	}
	var peers []wg.PeerSpec
	if i.Role == "client" && i.Peer != nil {
		peers = append(peers, wg.PeerSpec{
			PublicKey:    i.Peer.PublicKey,
			PresharedKey: i.Peer.PresharedKey,
			Endpoint:     i.Peer.Endpoint,
			Keepalive:    i.Peer.Keepalive,
			AllowedIPs:   i.Peer.AllowedIPs,
		})
	} else {
		for _, cl := range i.Clients {
			if cl.Disabled {
				continue
			}
			allowed := []string{cl.Address4 + "/32"}
			if cl.Address6 != "" {
				allowed = append(allowed, cl.Address6+"/128")
			}
			allowed = append(allowed, cl.RemoteSubnets...)
			peers = append(peers, wg.PeerSpec{
				PublicKey:    cl.PublicKey,
				PresharedKey: cl.PresharedKey,
				Keepalive:    25,
				AllowedIPs:   allowed,
			})
		}
	}
	if err := wg.Configure(i.Name, i.PrivateKey, i.ListenPort, peers); err != nil {
		return err
	}
	var addrs []string
	if i.Address4 != "" {
		addrs = append(addrs, i.Address4)
	}
	if i.Address6 != "" {
		addrs = append(addrs, i.Address6)
	}
	if err := wg.SyncAddrs(i.Name, addrs); err != nil {
		return err
	}
	var routes []string
	if i.Role == "client" && i.Peer != nil {
		// 客户端：经隧道可达的网段就是 peer 的 AllowedIPs（默认路由另行处理）
		for _, a := range i.Peer.AllowedIPs {
			if a == "0.0.0.0/0" || a == "::/0" {
				continue
			}
			routes = append(routes, a)
		}
	} else {
		// 隧道自身网段必须在期望集合里，否则会被当成多余路由删除，
		// 导致回程流量走默认路由（发到 WAN）而不是隧道。
		if _, subnet, err := net.ParseCIDR(i.Address4); err == nil {
			routes = append(routes, subnet.String())
		}
		for _, cl := range i.Clients {
			if cl.Disabled {
				continue
			}
			routes = append(routes, cl.RemoteSubnets...)
		}
	}
	// 必须先启用接口，否则在 DOWN 的接口上写路由会返回 "network is down"
	if err := wg.SetUp(i.Name); err != nil {
		return err
	}
	if err := wg.SyncRoutes(i.Name, routes); err != nil {
		return err
	}
	if i.Role == "client" && i.Peer != nil {
		// 默认接管（0.0.0.0/0）绝不能在 apply 时直接生效：上游不可达时
		// 整机流量会被灌进死隧道，设备立刻失联。策略路由只在握手确认成功后，
		// 由 maybeApplyDefaultRoute / syncDefaultRoute 写入。
		_, table := wg.PolicyIDs(i.Name)
		wg.ClearPolicyRouting(table)
	}
	return nil
}

// PeerStatus 是合并了配置与内核状态的一个客户端视图。
type PeerStatus struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Address4   string   `json:"address4"`
	PublicKey  string   `json:"public_key"`
	Disabled   bool     `json:"disabled"`
	Expires    int64    `json:"expires"`
	AllowedIPs []string `json:"allowed_ips"`
	Endpoint   string   `json:"endpoint"`
	Online     bool     `json:"online"`
	Handshake  int64    `json:"handshake"`
	Rx         int64    `json:"rx"`
	Tx         int64    `json:"tx"`
}

// InstanceStatus 是实例的运行态视图。
type InstanceStatus struct {
	Name        string       `json:"name"`
	Role        string       `json:"role"`
	Running     bool         `json:"running"`
	PublicKey   string       `json:"public_key"`
	ListenPort  int          `json:"listen_port"`
	KernelPeers int          `json:"kernel_peers"`
	Peers       []PeerStatus `json:"peers"`
	Error       string       `json:"error,omitempty"`
}

// Status 读取实例运行态并与配置合并。
func (s *Service) Status(instName string) (InstanceStatus, error) {
	var inst *store.Instance
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == instName {
			cp := i
			inst = &cp
			break
		}
	}
	if inst == nil {
		return InstanceStatus{}, ErrNotFound
	}
	out := InstanceStatus{Name: inst.Name, Role: inst.Role, ListenPort: inst.ListenPort}
	dev, err := wg.Status(inst.Name)
	if err != nil {
		out.Error = err.Error()
		for _, cl := range inst.Clients {
			out.Peers = append(out.Peers, PeerStatus{ID: cl.ID, Name: cl.Name, Address4: cl.Address4,
				PublicKey: cl.PublicKey, Disabled: cl.Disabled, Expires: cl.Expires})
		}
		return out, nil
	}
	out.Running = true
	out.KernelPeers = len(dev.Peers)
	out.PublicKey = dev.PublicKey
	out.ListenPort = dev.ListenPort
	now := time.Now()
	byKey := map[string]wg.PeerStatus{}
	for _, p := range dev.Peers {
		byKey[p.PublicKey] = p
	}
	// 客户端角色：把上级 peer 的运行态返回，供卡片显示连接状态
	if inst.Role == "client" && inst.Peer != nil {
		ps := PeerStatus{Name: "upstream", Address4: inst.Peer.Endpoint, PublicKey: inst.Peer.PublicKey}
		if p, ok := byKey[inst.Peer.PublicKey]; ok {
			ps.Endpoint = p.Endpoint
			ps.Rx = p.ReceiveBytes
			ps.Tx = p.TransmitBytes
			ps.AllowedIPs = p.AllowedIPs
			if !p.LastHandshake.IsZero() {
				ps.Handshake = p.LastHandshake.Unix()
				ps.Online = now.Sub(p.LastHandshake) < 180*time.Second
			}
		}
		out.Peers = append(out.Peers, ps)
	}
	for _, cl := range inst.Clients {
		ps := PeerStatus{ID: cl.ID, Name: cl.Name, Address4: cl.Address4, PublicKey: cl.PublicKey,
			Disabled: cl.Disabled, Expires: cl.Expires}
		if p, ok := byKey[cl.PublicKey]; ok {
			ps.Endpoint = p.Endpoint
			ps.Rx = p.ReceiveBytes
			ps.Tx = p.TransmitBytes
			ps.AllowedIPs = p.AllowedIPs
			if !p.LastHandshake.IsZero() {
				ps.Handshake = p.LastHandshake.Unix()
				ps.Online = now.Sub(p.LastHandshake) < 180*time.Second
			}
		}
		out.Peers = append(out.Peers, ps)
	}
	return out, nil
}

// nextFreeSubnet 从 10.8.0.0/24 起找一个未占用的 /24，返回前缀（不含主机位）。
func nextFreeSubnet(existing []store.Instance, sysSubnets []string) string {
	used := map[string]bool{}
	for _, i := range existing {
		if ip, _, err := net.ParseCIDR(i.Address4); err == nil {
			used[ip.Mask(net.CIDRMask(24, 32)).String()+"/24"] = true
		}
	}
	for _, s := range sysSubnets {
		used[s] = true
	}
	for third := 8; third < 64; third++ {
		base := fmt.Sprintf("10.%d.0.0/24", third)
		if !used[base] {
			return fmt.Sprintf("10.%d.0.", third)
		}
	}
	return ""
}

// nextFreePort 从 51820 起找一个未被占用的端口。
func nextFreePort(existing []store.Instance, sysPorts []int) int {
	used := map[int]bool{}
	for _, i := range existing {
		if i.ListenPort > 0 {
			used[i.ListenPort] = true
		}
	}
	for _, p := range sysPorts {
		used[p] = true
	}
	for p := 51820; p < 51900; p++ {
		if used[p] {
			continue
		}
		// 再确认该 UDP 端口确实可以绑定
		conn, err := net.ListenPacket("udp", fmt.Sprintf(":%d", p))
		if err != nil {
			continue
		}
		_ = conn.Close()
		return p
	}
	return 51820
}

// nextClientHost 在实例的 /24 里分配下一个可用主机地址（2-254）。
func nextClientHost(i store.Instance) (string, error) {
	ip, ipnet, err := net.ParseCIDR(i.Address4)
	if err != nil {
		return "", fmt.Errorf("实例网段非法: %w", err)
	}
	base := ip.Mask(ipnet.Mask)
	used := map[string]bool{}
	for _, cl := range i.Clients {
		if cl.Address4 != "" {
			used[cl.Address4] = true
		}
	}
	for host := 2; host <= 254; host++ {
		candidate := make(net.IP, len(base))
		copy(candidate, base)
		candidate[len(candidate)-1] = byte(host)
		if !used[candidate.String()] {
			return candidate.String(), nil
		}
	}
	return "", errors.New("该网段已无可用地址")
}

func validateMTU(mtu string) string {
	if mtu == "" {
		return ""
	}
	n, err := strconv.Atoi(strings.TrimSpace(mtu))
	if err != nil || n < 576 || n > 1500 {
		return "客户端 MTU 需在 576-1500 之间"
	}
	return ""
}

// validateClientNets 校验设备端的 AllowedIPs 与所在子网。
// 这两项最终会进入 peer 的 AllowedIPs，非法值会在 wg.Configure 解析时失败，
// 若先落盘再下发就会出现"已保存但整个实例反复下发失败"的状态。
func validateClientNets(in ClientInput) string {
	for _, raw := range strings.Split(in.AllowedIPs, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(raw); err != nil {
			return "AllowedIPs 中的网段非法: " + raw
		}
	}
	for _, raw := range in.RemoteSubnets {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(raw); err != nil {
			return "设备端所在子网非法: " + raw
		}
	}
	return ""
}

func randomID() string {
	priv, err := wg.GeneratePSK()
	if err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	clean := strings.NewReplacer("+", "", "/", "", "=", "").Replace(priv)
	if len(clean) > 12 {
		clean = clean[:12]
	}
	return strings.ToLower(clean)
}

// Config 返回当前配置快照。
func (s *Service) Config() *store.Config { return s.st.Snapshot() }

// Instance 按名称取实例。
func (s *Service) Instance(name string) (store.Instance, bool) {
	for _, i := range s.st.Snapshot().Instances {
		if i.Name == name {
			return i, true
		}
	}
	return store.Instance{}, false
}

// SortedNames 返回按名称排序的实例名，供列表接口使用。
func (s *Service) SortedNames() []string {
	cfg := s.st.Snapshot()
	names := make([]string, 0, len(cfg.Instances))
	for _, i := range cfg.Instances {
		names = append(names, i.Name)
	}
	sort.Strings(names)
	return names
}
