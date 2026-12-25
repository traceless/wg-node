package fw

import (
	"strings"
	"testing"

	"github.com/traceless/wg-node/internal/store"
)

func snatCfg(allowUpstream bool) *store.Config {
	return &store.Config{Instances: []store.Instance{{
		Name:          "wgn1",
		Role:          "client",
		Enabled:       true,
		Address4:      "10.8.0.4/32",
		AllowUpstream: allowUpstream,
		LANSubnets:    []string{"192.168.6.0/24"},
		Peer:          &store.Peer{PublicKey: "pub", Endpoint: "127.0.0.1:51830", AllowedIPs: []string{"0.0.0.0/0"}},
	}}}
}

// 「允许上级访问本机与内网」是一个开关：放行与 SNAT 一起生效，
// 且按入接口匹配（覆盖上级 10.x 转发流量）。两条代码路径都要一致。
func TestUpstreamSnatRules(t *testing.T) {
	want := `iifname "wgn1" ip daddr 192.168.6.0/24 masquerade`
	scripts := map[string]string{
		"nft":     Generate(snatCfg(true)),
		"openwrt": GenerateOpenWRT(snatCfg(true)),
	}
	for name, script := range scripts {
		if !strings.Contains(script, want) {
			t.Fatalf("%s 路径缺少上级访问内网 SNAT 规则:\n%s", name, script)
		}
	}

	for name, cfg := range map[string]*store.Config{"nft": snatCfg(false)} {
		if strings.Contains(Generate(cfg), "上级访问内网") {
			t.Fatalf("%s 路径在未开启「允许上级访问本机与内网」时仍生成规则", name)
		}
	}
	if strings.Contains(GenerateOpenWRT(snatCfg(false)), "上级访问内网") {
		t.Fatal("openwrt 路径在未开启「允许上级访问本机与内网」时仍生成规则")
	}
}
