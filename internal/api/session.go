package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/traceless/wg-node/internal/auth"
	"github.com/traceless/wg-node/internal/store"
)

const cookieName = "wgn_session"

const sessionTTL = 12 * time.Hour

// sessionStore 是内存会话表，进程重启即失效。
type sessionStore struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func newSessions() *sessionStore { return &sessionStore{m: map[string]time.Time{}} }

func (s *sessionStore) create() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	s.mu.Lock()
	s.m[id] = time.Now().Add(sessionTTL)
	s.mu.Unlock()
	return id
}

func (s *sessionStore) valid(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[id]
	if !ok {
		return false
	}
	if time.Now().After(exp) {
		delete(s.m, id)
		return false
	}
	return true
}

func (s *sessionStore) drop(id string) {
	s.mu.Lock()
	delete(s.m, id)
	s.mu.Unlock()
}

// ---------- 登录失败冻结 ----------

const (
	// maxLoginFailures 是触发冻结的连续失败次数。
	maxLoginFailures = 5
	// loginLockDuration 是触发后的冻结时长。
	loginLockDuration = 10 * time.Minute
	// maxPasswordLen 是口令输入长度上限，避免超长输入拖慢哈希校验。
	maxPasswordLen = 128
)

type loginAttempt struct {
	fails int
	until time.Time
	last  time.Time
}

// loginGuard 按来源 IP 统计登录失败次数，超过阈值后冻结一段时间。
// 状态只存在内存里，进程重启即清零。
type loginGuard struct {
	mu sync.Mutex
	m  map[string]*loginAttempt
}

func newLoginGuard() *loginGuard { return &loginGuard{m: map[string]*loginAttempt{}} }

// blocked 返回剩余冻结时长，未冻结时返回 0。
func (g *loginGuard) blocked(key string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := g.m[key]
	if a == nil || a.until.IsZero() || time.Now().After(a.until) {
		return 0
	}
	return time.Until(a.until)
}

// fail 记录一次失败，返回已连续失败次数以及触发冻结时的冻结时长。
func (g *loginGuard) fail(key string) (int, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()

	now := time.Now()
	g.pruneLocked(now)

	a := g.m[key]
	if a == nil {
		a = &loginAttempt{}
		g.m[key] = a
	}
	a.last = now
	a.fails++
	if a.fails >= maxLoginFailures {
		a.fails = 0
		a.until = now.Add(loginLockDuration)
		return maxLoginFailures, loginLockDuration
	}
	return a.fails, 0
}

func (g *loginGuard) reset(key string) {
	g.mu.Lock()
	delete(g.m, key)
	g.mu.Unlock()
}

func (g *loginGuard) pruneLocked(now time.Time) {
	for k, a := range g.m {
		if now.Sub(a.last) > 2*loginLockDuration {
			delete(g.m, k)
		}
	}
}

// writeLocked 返回 429 并带上 Retry-After。
func writeLocked(w http.ResponseWriter, d time.Duration) {
	secs := int(math.Ceil(d.Seconds()))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeErr(w, http.StatusTooManyRequests, "locked",
		fmt.Sprintf("口令错误次数过多，请 %d 分钟后重试", (secs+59)/60))
}

// clientIP 取请求来源 IP，用于失败计数。
func clientIP(r *http.Request) string {
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// ---------- 登录相关处理 ----------

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		return
	}

	ip := clientIP(r)
	if d := s.guard.blocked(ip); d > 0 {
		writeLocked(w, d)
		return
	}

	var body struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	body.User = strings.TrimSpace(body.User)
	if len(body.User) > 64 || len(body.Password) > maxPasswordLen {
		writeErr(w, http.StatusBadRequest, "bad_input", "用户名或口令过长")
		return
	}
	if body.Password == "" {
		writeErr(w, http.StatusBadRequest, "bad_input", "口令不能为空")
		return
	}

	cfg := s.st.Snapshot()
	if body.User == "" {
		body.User = cfg.Server.Auth.User
	}
	if body.User != cfg.Server.Auth.User || !auth.Verify(cfg.Server.Auth.PassHash, body.Password) {
		n, lock := s.guard.fail(ip)
		if lock > 0 {
			log.Printf("登录失败次数达到上限，来源 %s 已冻结 %s", ip, lock)
			writeLocked(w, lock)
			return
		}
		log.Printf("登录失败（%d/%d）：用户 %q 来源 %s", n, maxLoginFailures, body.User, ip)
		remain := maxLoginFailures - n
		writeErr(w, http.StatusUnauthorized, "bad_credentials",
			fmt.Sprintf("用户名或口令错误，还可尝试 %d 次", remain))
		return
	}
	s.guard.reset(ip)
	s.issueSession(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": cfg.Server.Auth.User})
}

// loginToken 用临时登录令牌换取浏览器会话，供 LuCI 页面携带 token 免密跳转。
// 令牌每 10 分钟轮换一次，只出现在 URL fragment 中，不会进入服务端访问日志。
func (s *Server) loginToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		return
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if !auth.VerifyLinkToken(s.token, body.Token, time.Now()) {
		writeErr(w, http.StatusUnauthorized, "bad_token", "登录令牌无效或已过期")
		return
	}
	s.issueSession(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": s.st.Snapshot().Server.Auth.User})
}

// issueSession 创建会话并种下登录 Cookie。
func (s *Server) issueSession(w http.ResponseWriter) {
	id := s.sess.create()
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    id,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.sess.drop(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(cookieName)
	if err != nil || !s.sess.valid(c.Value) {
		writeErr(w, http.StatusUnauthorized, "unauthorized", "未登录")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": s.st.Snapshot().Server.Auth.User})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		return
	}
	var body struct {
		Old string `json:"old"`
		New string `json:"new"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
		return
	}
	if len(body.New) < 8 || len(body.New) > maxPasswordLen {
		writeErr(w, http.StatusBadRequest, "weak", "新口令长度需为 8-128 位")
		return
	}
	if body.New == body.Old {
		writeErr(w, http.StatusBadRequest, "weak", "新口令不能与原口令相同")
		return
	}
	cfg := s.st.Snapshot()
	if !auth.Verify(cfg.Server.Auth.PassHash, body.Old) {
		writeErr(w, http.StatusUnauthorized, "bad_credentials", "原口令错误")
		return
	}
	hash, err := auth.Hash(body.New)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "hash", err.Error())
		return
	}
	if err := s.st.Update(func(c *store.Config) error {
		c.Server.Auth.PassHash = hash
		return nil
	}); err != nil {
		writeErr(w, http.StatusInternalServerError, "save", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// authorized 判断请求是否携带有效会话或访问令牌。
func (s *Server) authorized(r *http.Request) bool {
	if c, err := r.Cookie(cookieName); err == nil && s.sess.valid(c.Value) {
		return true
	}
	h := r.Header.Get("Authorization")
	return s.tokenValid(strings.TrimPrefix(h, "Bearer "))
}

// tokenValid 恒定时间比较访问令牌。
func (s *Server) tokenValid(token string) bool {
	return len(token) == len(s.token) && subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}
