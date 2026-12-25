// Package store 负责配置的加载、校验与原子持久化。
package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sync"
)

// 配置 schema 版本，用于将来的迁移。
const SchemaVersion = 1

// Auth 是 Web UI 的登录凭据。
type Auth struct {
	User     string `json:"user"`
	PassHash string `json:"pass_hash"`
}

// TLS 是可选的自签证书配置。
type TLS struct {
	Enabled bool   `json:"enabled"`
	Cert    string `json:"cert"`
	Key     string `json:"key"`
}

// Server 是 Web 服务自身设置。
type Server struct {
	Listen string `json:"listen"`
	Auth   Auth   `json:"auth"`
	TLS    TLS    `json:"tls"`
	Token  string `json:"token"`
}

// Client 是服务端实例下的一个客户端（对应一个 peer）。
type Client struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	PublicKey        string   `json:"public_key"`
	PrivateKey       string   `json:"private_key"`
	PresharedKey     string   `json:"preshared_key"`
	Address4         string   `json:"address4"`
	Address6         string   `json:"address6"`
	ClientAllowedIPs string   `json:"client_allowed_ips"`
	ClientDNS        string   `json:"client_dns"`
	ClientMTU        string   `json:"client_mtu"`
	RemoteSubnets    []string `json:"remote_subnets"`
	Expires          int64    `json:"expires"`
	Disabled         bool     `json:"disabled"`
}

// Peer 是客户端角色实例的上游节点设置。
type Peer struct {
	Name         string   `json:"name"`
	PublicKey    string   `json:"public_key"`
	PresharedKey string   `json:"preshared_key"`
	Endpoint     string   `json:"endpoint"`
	AllowedIPs   []string `json:"allowed_ips"`
	Keepalive    int      `json:"keepalive"`
	RouteMode    string   `json:"route_mode"`
}

// Instance 是一个 WireGuard 实例，角色为 server 或 client。
type Instance struct {
	Name           string `json:"name"`
	Role           string `json:"role"`
	Enabled        bool   `json:"enabled"`
	PrivateKey     string `json:"private_key"`
	ListenPort     int    `json:"listen_port"`
	Address4       string `json:"address4"`
	Address6       string `json:"address6"`
	MTU            int    `json:"mtu"`
	DNS            string `json:"dns"`
	Endpoint       string `json:"endpoint"`
	NAT            bool   `json:"nat"`
	AllowRouter    bool   `json:"allow_router"`
	IsolateClients bool   `json:"isolate_clients"`
	// AllowLANLegacy 是 0.6.3 之前的单一开关，加载时迁移到 AllowUpstream。
	AllowLANLegacy bool `json:"allow_lan,omitempty"`
	// AllowUpstream 允许上级节点主动访问本机 LAN（入方向，隧道→lan）。
	AllowUpstream bool `json:"allow_upstream"`
	// UpstreamSnat 在上级访问本机内网时把源地址改写为本机 LAN 地址。
	// 留空表示默认开启，只有显式关闭才落 false。
	UpstreamSnat *bool `json:"upstream_snat,omitempty"`
	// LANViaTunnel 允许本机 LAN 的流量经隧道出网（出方向，lan→隧道）。
	LANViaTunnel bool `json:"lan_via_tunnel"`
	// LANSnat 在 LAN 流量出隧道时做源地址转换，对端无需知道本机 LAN 网段。
	LANSnat bool `json:"lan_snat"`
	// LANSubnets 是允许走隧道的本机 LAN 网段，空时自动检测。
	LANSubnets []string `json:"lan_subnets,omitempty"`
	Clients    []Client `json:"clients,omitempty"`
	Peer       *Peer    `json:"peer,omitempty"`
}

// UpstreamSnatEnabled 表示「上级访问本机内网时自动 SNAT」是否生效，未显式设置时默认开启。
func (i Instance) UpstreamSnatEnabled() bool { return i.UpstreamSnat == nil || *i.UpstreamSnat }

// Config 是磁盘上的完整配置。
type Config struct {
	Version   int        `json:"version"`
	Server    Server     `json:"server"`
	Instances []Instance `json:"instances"`
}

// Store 提供并发安全的配置读写。
type Store struct {
	path string
	mu   sync.RWMutex
	cfg  *Config
}

var ifaceNameRe = regexp.MustCompile(`^wgn[0-9]{1,2}$`)

// Open 加载配置，文件不存在时创建默认配置。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	s := &Store{path: path}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		s.cfg = defaultConfig()
		return s, s.persist(s.cfg)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	generated := normalize(&cfg)
	s.cfg = &cfg
	// 补生成了访问令牌时立即落盘，避免多个进程各自生成不同令牌。
	if generated {
		if err := s.persist(&cfg); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func defaultConfig() *Config {
	return &Config{
		Version: SchemaVersion,
		Server: Server{
			Listen: "0.0.0.0:7099",
			Auth:   Auth{User: "admin"},
			Token:  randomHex(24),
		},
		Instances: []Instance{},
	}
}

// normalize 补齐缺省字段，返回是否补生成了访问令牌。
func normalize(c *Config) (tokenGenerated bool) {
	if c.Version == 0 {
		c.Version = SchemaVersion
	}
	if c.Server.Listen == "" {
		c.Server.Listen = "0.0.0.0:7099"
	}
	if c.Server.Token == "" {
		c.Server.Token = randomHex(24)
		tokenGenerated = true
	}
	if c.Server.Auth.User == "" {
		c.Server.Auth.User = "admin"
	}
	for i := range c.Instances {
		if c.Instances[i].Role == "" {
			c.Instances[i].Role = "server"
		}
		if c.Instances[i].MTU == 0 {
			c.Instances[i].MTU = 1420
		}
		// 旧版单一 allow_lan 语义是「允许上级访问本机内网」，迁移到新开关
		if c.Instances[i].AllowLANLegacy {
			c.Instances[i].AllowUpstream = true
			c.Instances[i].AllowLANLegacy = false
		}
	}
	return
}

// Snapshot 返回配置的深拷贝，调用方可安全读取。
func (s *Store) Snapshot() *Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return deepCopy(s.cfg)
}

// Update 在副本上应用修改，校验通过后原子落盘。
func (s *Store) Update(fn func(*Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := deepCopy(s.cfg)
	if err := fn(next); err != nil {
		return err
	}
	if err := validate(next); err != nil {
		return err
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.cfg = next
	return nil
}

func (s *Store) persist(c *Config) error {
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	return os.Chmod(s.path, 0o600)
}

func validate(c *Config) error {
	seenName := map[string]bool{}
	seenPort := map[int]bool{}
	for _, in := range c.Instances {
		if !ifaceNameRe.MatchString(in.Name) {
			return fmt.Errorf("实例名 %q 非法，必须形如 wgn0", in.Name)
		}
		if seenName[in.Name] {
			return fmt.Errorf("实例名 %q 重复", in.Name)
		}
		seenName[in.Name] = true
		if in.Role != "server" && in.Role != "client" {
			return fmt.Errorf("实例 %s 角色非法: %q", in.Name, in.Role)
		}
		if in.ListenPort != 0 {
			if seenPort[in.ListenPort] {
				return fmt.Errorf("监听端口 %d 重复", in.ListenPort)
			}
			seenPort[in.ListenPort] = true
		}
		if in.Address4 != "" {
			if _, _, err := net.ParseCIDR(in.Address4); err != nil {
				return fmt.Errorf("实例 %s 的 IPv4 地址非法: %q", in.Name, in.Address4)
			}
		}
		if in.Address6 != "" {
			if _, _, err := net.ParseCIDR(in.Address6); err != nil {
				return fmt.Errorf("实例 %s 的 IPv6 地址非法: %q", in.Name, in.Address6)
			}
		}
		for _, cl := range in.Clients {
			if cl.Address4 != "" {
				if _, _, err := net.ParseCIDR(cl.Address4 + "/32"); err != nil {
					return fmt.Errorf("客户端 %s 的地址非法: %q", cl.Name, cl.Address4)
				}
			}
		}
	}
	return nil
}

func deepCopy(c *Config) *Config {
	raw, _ := json.Marshal(c)
	var out Config
	_ = json.Unmarshal(raw, &out)
	return &out
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
