package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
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

// ---------- 登录相关处理 ----------

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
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
	cfg := s.st.Snapshot()
	if body.User == "" {
		body.User = cfg.Server.Auth.User
	}
	if body.User != cfg.Server.Auth.User || !auth.Verify(cfg.Server.Auth.PassHash, body.Password) {
		writeErr(w, http.StatusUnauthorized, "bad_credentials", "用户名或口令错误")
		return
	}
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
	if len(body.New) < 6 {
		writeErr(w, http.StatusBadRequest, "weak", "新口令至少 6 位")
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
