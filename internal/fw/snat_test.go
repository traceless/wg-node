package fw

import (
	"strings"
	"testing"

	"github.com/traceless/wg-node/internal/store"
)

func snatCfg(snat *bool) *store.Config {
	return &store.Config{Instances: []store.Instance{{
		Name:          "wgn1",
		Role:          "client",
		Enabled:       true,
		Address4:      "10.8.0.4/32",
		AllowUpstream: true,
		UpstreamSnat:  snat,
		LANSubnets:    []string{"192.168.6.0/24"},
		Peer:          &store.Peer{PublicKey: "pub", Endpoint: "127.0.0.1:51830", AllowedIPs: []string{"0.0.0.0/0"}},
	}}}
}

// 上级访问本机内网时，两条代码路径都要把源地址改写为本机 LAN 地址。
func TestUpstreamSnatRules(t *testing.T) {
	want := `ip saddr 10.8.0.4/32 ip daddr 192.168.6.0/24 masquerade`
	scripts := map[string]string{
		"nft":     Generate(snatCfg(nil)),
		"openwrt": GenerateOpenWRT(snatCfg(nil)),
	}
	for name, script := range scripts {
		if !strings.Contains(script, want) {
			t.Fatalf("%s 路径缺少上级访问内网 SNAT 规则:\n%s", name, script)
		}
	}

	off := false
	for name, cfg := range map[string]*store.Config{"nft": snatCfg(&off), "openwrt": snatCfg(&off)} {
		var script string
		if name == "nft" {
			script = Generate(cfg)
		} else {
			script = GenerateOpenWRT(cfg)
		}
		if strings.Contains(script, "上级访问内网") {
			t.Fatalf("%s 路径在关闭 upstream_snat 后仍生成规则:\n%s", name, script)
		}
	}
}
