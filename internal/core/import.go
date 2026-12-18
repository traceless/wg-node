package core

import (
	"errors"
	"net"
	"strconv"
	"strings"
)

// ImportedClient 是从客户端配置文本解析出来的结果。
type ImportedClient struct {
	PrivateKey   string
	Address4     string
	Address6     string
	DNS          string
	MTU          int
	PublicKey    string
	PresharedKey string
	Endpoint     string
	AllowedIPs   []string
	Keepalive    int
}

// ParseClientConf 解析标准 WireGuard 客户端配置（服务端生成或手工编写）。
func ParseClientConf(text string) (ImportedClient, error) {
	var out ImportedClient
	section := ""
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.ToLower(strings.Trim(line, "[]"))
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch section {
		case "interface":
			switch key {
			case "privatekey":
				out.PrivateKey = val
			case "address":
				for _, a := range strings.Split(val, ",") {
					a = strings.TrimSpace(a)
					if a == "" {
						continue
					}
					ip, _, err := net.ParseCIDR(a)
					if err != nil {
						if ip2 := net.ParseIP(a); ip2 != nil {
							ip = ip2
						} else {
							continue
						}
					}
					if ip.To4() != nil {
						// 统一收敛为 /32：服务端生成的配置常带 /24，
						// 直接沿用会与本机其它同网段接口产生路由冲突。
						out.Address4 = ip.String() + "/32"
					} else if out.Address6 == "" {
						out.Address6 = ip.String() + "/128"
					}
				}
			case "dns":
				out.DNS = strings.ReplaceAll(val, " ", "")
			case "mtu":
				if n, err := strconv.Atoi(val); err == nil {
					out.MTU = n
				}
			}
		case "peer":
			switch key {
			case "publickey":
				out.PublicKey = val
			case "presharedkey":
				out.PresharedKey = val
			case "endpoint":
				out.Endpoint = val
			case "allowedips":
				for _, a := range strings.Split(val, ",") {
					if a = strings.TrimSpace(a); a != "" {
						out.AllowedIPs = append(out.AllowedIPs, a)
					}
				}
			case "persistentkeepalive":
				if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
					out.Keepalive = n
				}
			}
		}
	}
	if out.PrivateKey == "" {
		return out, errors.New("配置里没有 [Interface] PrivateKey")
	}
	if out.PublicKey == "" {
		return out, errors.New("配置里没有 [Peer] PublicKey")
	}
	if out.Endpoint == "" {
		return out, errors.New("配置里没有 [Peer] Endpoint")
	}
	if out.Address4 == "" {
		return out, errors.New("配置里没有 IPv4 地址（Address）")
	}
	if len(out.AllowedIPs) == 0 {
		out.AllowedIPs = []string{"0.0.0.0/0"}
	}
	if out.Keepalive == 0 {
		out.Keepalive = 25
	}
	if out.MTU == 0 {
		out.MTU = 1420
	}
	return out, nil
}
