package auth

import (
	"testing"
	"time"
)

func TestVerifyLinkToken(t *testing.T) {
	const secret = "secret"
	now := time.Unix(1_700_000_000, 0)
	tok := LinkToken(secret, now)

	if !VerifyLinkToken(secret, tok, now) {
		t.Fatal("当前窗口令牌应通过")
	}
	if VerifyLinkToken("other", tok, now) {
		t.Fatal("不同 secret 不应通过")
	}
	if VerifyLinkToken(secret, tok+"0", now) {
		t.Fatal("被篡改的令牌不应通过")
	}
	if !VerifyLinkToken(secret, tok, now.Add(LinkTokenTTL)) {
		t.Fatal("上一窗口令牌在下一窗口内应通过")
	}
	if VerifyLinkToken(secret, tok, now.Add(2*LinkTokenTTL)) {
		t.Fatal("超过一个窗口的令牌应失效")
	}
	if VerifyLinkToken(secret, LinkToken(secret, now.Add(LinkTokenTTL)), now) {
		t.Fatal("未来窗口令牌不应提前可用")
	}
}
