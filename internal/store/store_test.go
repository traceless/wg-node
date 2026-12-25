package store

import (
	"strings"
	"testing"
)

// 备注只做展示，最多 40 字；超长应被配置校验拦下。
func TestValidateDescription(t *testing.T) {
	base := func(desc string) *Config {
		return &Config{Instances: []Instance{{
			Name:        "wgn0",
			Description: desc,
			Role:        "client",
			Address4:    "10.8.0.1/32",
		}}}
	}
	if err := validate(base(strings.Repeat("龙", 40))); err != nil {
		t.Fatalf("40 字备注应通过，实际报错: %v", err)
	}
	err := validate(base(strings.Repeat("龙", 41)))
	if err == nil || !strings.Contains(err.Error(), "备注超过 40 字") {
		t.Fatalf("41 字备注应被拒绝，实际: %v", err)
	}
}
