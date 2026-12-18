package core

import (
	"fmt"
	"net"
	"strings"

	"github.com/traceless/wg-node/internal/store"
	"github.com/traceless/wg-node/internal/wg"
)

// ClientConf 生成客户端可直接导入 WireGuard 的配置文本。
func ClientConf(i store.Instance, cl store.Client) (string, error) {
	serverPub, err := wg.PublicOf(i.PrivateKey)
	if err != nil {
		return "", err
	}
	bits := 24
	if _, n, err := net.ParseCIDR(i.Address4); err == nil {
		if ones, _ := n.Mask.Size(); ones > 0 {
			bits = ones
		}
	}
	var b strings.Builder
	b.WriteString("[Interface]\n")
	b.WriteString("PrivateKey = " + cl.PrivateKey + "\n")
	b.WriteString(fmt.Sprintf("Address = %s/%d\n", cl.Address4, bits))
	if cl.Address6 != "" {
		b.WriteString("Address = " + cl.Address6 + "/64\n")
	}
	dns := cl.ClientDNS
	if dns == "" {
		dns = i.DNS
	}
	if dns != "" {
		b.WriteString("DNS = " + dns + "\n")
	}
	if cl.ClientMTU != "" {
		b.WriteString("MTU = " + cl.ClientMTU + "\n")
	}
	b.WriteString("\n[Peer]\n")
	b.WriteString("PublicKey = " + serverPub + "\n")
	if cl.PresharedKey != "" {
		b.WriteString("PresharedKey = " + cl.PresharedKey + "\n")
	}
	endpoint := i.Endpoint
	if endpoint != "" && i.ListenPort > 0 && !strings.Contains(endpoint, ":") {
		endpoint = fmt.Sprintf("%s:%d", endpoint, i.ListenPort)
	}
	if endpoint != "" {
		b.WriteString("Endpoint = " + endpoint + "\n")
	}
	allowed := cl.ClientAllowedIPs
	if allowed == "" {
		allowed = "0.0.0.0/0"
	}
	b.WriteString("AllowedIPs = " + allowed + "\n")
	b.WriteString("PersistentKeepalive = 25\n")
	return b.String(), nil
}
