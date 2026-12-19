package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// LinkTokenTTL 是免密登录令牌的时间窗口，每过一个窗口令牌自动更换。
const LinkTokenTTL = 10 * time.Minute

// linkWindow 返回时间戳所在的窗口编号。
func linkWindow(t time.Time) int64 {
	return t.Unix() / int64(LinkTokenTTL/time.Second)
}

// signLink 计算指定窗口的签名（HMAC-SHA256 截断 16 字节）。
func signLink(secret string, window int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "login:%d", window)
	return hex.EncodeToString(mac.Sum(nil)[:16])
}

// LinkToken 生成 "窗口号.签名" 形式的临时登录令牌。
// 令牌由 server.token 派生，本身不落盘；窗口变化后旧令牌自然失效。
func LinkToken(secret string, now time.Time) string {
	w := linkWindow(now)
	return fmt.Sprintf("%d.%s", w, signLink(secret, w))
}

// VerifyLinkToken 校验临时登录令牌，接受当前与上一个窗口，
// 即窗口末尾生成的链接最多还有 10 分钟可用。
func VerifyLinkToken(secret, token string, now time.Time) bool {
	wStr, sig, ok := strings.Cut(token, ".")
	if !ok || len(sig) != 32 {
		return false
	}
	window, err := strconv.ParseInt(wStr, 10, 64)
	if err != nil {
		return false
	}
	cur := linkWindow(now)
	if window != cur && window != cur-1 {
		return false
	}
	want := signLink(secret, window)
	return subtle.ConstantTimeCompare([]byte(sig), []byte(want)) == 1
}
