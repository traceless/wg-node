// Package api 提供 REST 接口，供独立前端与脚本调用。
package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/traceless/wg-node/internal/core"
	"github.com/traceless/wg-node/internal/store"
	"github.com/traceless/wg-node/internal/wg"
)

// Server 是 HTTP 层。
type Server struct {
	svc     *core.Service
	st      *store.Store
	sess    *sessionStore
	guard   *loginGuard
	token   string
	version string
}

// New 构造 HTTP 层。
func New(svc *core.Service, st *store.Store, token, version string) *Server {
	return &Server{svc: svc, st: st, sess: newSessions(), guard: newLoginGuard(), token: token, version: version}
}

// Handler 返回根处理器：登录相关接口免鉴权，其余走会话或令牌。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/login", s.login)
	mux.HandleFunc("/api/v1/login/token", s.loginToken)
	mux.HandleFunc("/api/v1/logout", s.logout)
	mux.HandleFunc("/api/v1/session", s.session)
	mux.HandleFunc("/api/v1/password", s.requireAuth(s.changePassword))
	mux.HandleFunc("/api/v1/", s.requireAuth(s.route))
	mux.Handle("/", s.static())
	return mux
}

func (s *Server) requireAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "未登录或会话已过期")
			return
		}
		h(w, r)
	}
}

// importInstance 以客户端配置文本创建实例。
func (s *Server) importInstance(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		return
	}
	var body struct {
		Config        string   `json:"config"`
		Name          string   `json:"name"`
		AllowUpstream bool     `json:"allow_upstream"`
		UpstreamSnat  *bool    `json:"upstream_snat"`
		LANViaTunnel  bool     `json:"lan_via_tunnel"`
		LANSnat       *bool    `json:"lan_snat"`
		LANSubnets    []string `json:"lan_subnets"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	inst, err := s.svc.ImportInstance(body.Config, core.InstanceInput{
		Name:          body.Name,
		AllowUpstream: body.AllowUpstream,
		UpstreamSnat:  body.UpstreamSnat,
		LANViaTunnel:  body.LANViaTunnel,
		LANSnat:       body.LANSnat,
		LANSubnets:    body.LANSubnets,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, toInstanceDTO(inst))
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1"), "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] == "system":
		s.system(w, r)
	case len(parts) == 2 && parts[0] == "system":
		s.systemAction(w, r, parts[1])
	case len(parts) == 2 && parts[0] == "instances" && parts[1] == "import":
		s.importInstance(w, r)
	case len(parts) == 1 && parts[0] == "instances":
		s.instances(w, r)
	case len(parts) >= 2 && parts[0] == "instances":
		s.instance(w, r, parts[1], parts[2:])
	default:
		writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
	}
}

// ---------- /system ----------

func (s *Server) system(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		return
	}
	kernel, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	fwOK, fwErr := s.svc.FirewallState()
	writeJSON(w, http.StatusOK, map[string]any{
		"version":   s.version,
		"kernel":    strings.TrimSpace(string(kernel)),
		"os":        "linux",
		"lan_cidrs": wg.LANSubnets(),
		"firewall": map[string]any{
			"available": fwOK,
			"error":     fwErr,
		},
	})
}

// ---------- /instances ----------

func (s *Server) instances(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := s.svc.Config()
		out := make([]instanceDTO, 0, len(cfg.Instances))
		for _, i := range cfg.Instances {
			d := toInstanceDTO(i)
			attachRuntime(&d)
			out = append(out, d)
		}
		writeJSON(w, http.StatusOK, map[string]any{"instances": out})
	case http.MethodPost:
		var in core.InstanceInput
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		inst, err := s.svc.CreateInstance(in)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "create_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, toInstanceDTO(inst))
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
	}
}

// ---------- /instances/{name}/... ----------

func (s *Server) instance(w http.ResponseWriter, r *http.Request, name string, rest []string) {
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			inst, ok := s.svc.Instance(name)
			if !ok {
				writeErr(w, http.StatusNotFound, "not_found", "实例不存在")
				return
			}
			writeJSON(w, http.StatusOK, toInstanceDTO(inst))
		case http.MethodPut:
			var in core.InstanceInput
			if err := decode(r, &in); err != nil {
				writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
				return
			}
			inst, err := s.svc.UpdateInstance(name, in)
			if err != nil {
				writeErr(w, http.StatusBadRequest, "update_failed", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, toInstanceDTO(inst))
		case http.MethodDelete:
			if err := s.svc.DeleteInstance(name); err != nil {
				writeErr(w, http.StatusBadRequest, "delete_failed", err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
		}
		return
	}
	switch rest[0] {
	case "toggle":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		var body struct {
			Enabled bool `json:"enabled"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		inst, err := s.svc.SetEnabled(name, body.Enabled)
		if err != nil {
			writeErr(w, statusOf(err), "toggle_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, toInstanceDTO(inst))
	case "backup":
		s.backup(w, r, name)
	case "status":
		st, err := s.svc.Status(name)
		if err != nil {
			writeErr(w, statusOf(err), "status_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	case "clients":
		s.clients(w, r, name, rest[1:])
	default:
		writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
	}
}

func (s *Server) clients(w http.ResponseWriter, r *http.Request, name string, rest []string) {
	if len(rest) == 0 {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		var in core.ClientInput
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		cl, conf, err := s.svc.AddClient(name, in)
		if err != nil {
			writeErr(w, statusOf(err), "add_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"client": toClientDTO(cl), "config": conf})
		return
	}
	id := rest[0]
	if len(rest) >= 2 && rest[1] == "config" {
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		conf, err := s.svc.ClientConf(name, id)
		if err != nil {
			writeErr(w, statusOf(err), "config_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"config": conf})
		return
	}
	if len(rest) >= 2 && rest[1] == "toggle" {
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		var body struct {
			Disabled bool `json:"disabled"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		if err := s.svc.ToggleClient(name, id, body.Disabled); err != nil {
			writeErr(w, statusOf(err), "toggle_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	switch r.Method {
	case http.MethodPut:
		var in core.ClientInput
		if err := decode(r, &in); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		cl, err := s.svc.UpdateClient(name, id, in)
		if err != nil {
			writeErr(w, statusOf(err), "update_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, toClientDTO(cl))
	case http.MethodDelete:
		if err := s.svc.DeleteClient(name, id); err != nil {
			writeErr(w, statusOf(err), "delete_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
	}
}

// ---------- 系统级动作 ----------

func (s *Server) systemAction(w http.ResponseWriter, r *http.Request, action string) {
	switch action {
	case "check":
		if r.Method != http.MethodGet {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		issues := core.SortedIssues(s.svc.Check())
		writeJSON(w, http.StatusOK, map[string]any{"issues": issues})
	case "repair":
		if r.Method != http.MethodPost {
			writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
			return
		}
		fixed := s.svc.Repair()
		writeJSON(w, http.StatusOK, map[string]any{
			"fixed":  fixed,
			"issues": core.SortedIssues(s.svc.Check()),
		})
	default:
		writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
	}
}

// ---------- 备份 ----------

func (s *Server) backup(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodGet:
		b, err := s.svc.ExportBackup(name)
		if err != nil {
			writeErr(w, statusOf(err), "backup_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"backup": b})
	case http.MethodPost:
		var body struct {
			Backup core.Backup `json:"backup"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, http.StatusBadRequest, "bad_json", err.Error())
			return
		}
		inst, err := s.svc.ImportBackup(name, body.Backup)
		if err != nil {
			writeErr(w, statusOf(err), "restore_failed", err.Error())
			return
		}
		writeJSON(w, http.StatusOK, toInstanceDTO(inst))
	default:
		writeErr(w, http.StatusMethodNotAllowed, "method", "方法不支持")
	}
}

// ---------- DTO ----------

type clientDTO struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Address4      string   `json:"address4"`
	Address6      string   `json:"address6"`
	PublicKey     string   `json:"public_key"`
	PrivateKey    string   `json:"private_key"`
	PresharedKey  string   `json:"preshared_key"`
	AllowedIPs    string   `json:"allowed_ips"`
	DNS           string   `json:"dns"`
	MTU           string   `json:"mtu"`
	RemoteSubnets []string `json:"remote_subnets"`
	Expires       int64    `json:"expires"`
	Disabled      bool     `json:"disabled"`
}

type instanceDTO struct {
	Name          string      `json:"name"`
	Role          string      `json:"role"`
	Enabled       bool        `json:"enabled"`
	ListenPort    int         `json:"listen_port"`
	Address4      string      `json:"address4"`
	Address6      string      `json:"address6"`
	MTU           int         `json:"mtu"`
	DNS           string      `json:"dns"`
	Endpoint      string      `json:"endpoint"`
	NAT           bool        `json:"nat"`
	AllowRouter   bool        `json:"allow_router"`
	Isolate       bool        `json:"isolate"`
	AllowUpstream bool        `json:"allow_upstream"`
	UpstreamSnat  bool        `json:"upstream_snat"`
	LANViaTunnel  bool        `json:"lan_via_tunnel"`
	LANSnat       bool        `json:"lan_snat"`
	LANSubnets    []string    `json:"lan_subnets"`
	PublicKey     string      `json:"public_key"`
	PrivateKey    string      `json:"private_key"`
	Peer          *store.Peer `json:"peer,omitempty"`
	Clients       []clientDTO `json:"clients"`
	ClientCount   int         `json:"client_count"`
	// Running / LastHandshakeSec 来自内核运行态，只用于列表展示。
	Running          bool  `json:"running"`
	LastHandshakeSec int64 `json:"last_handshake_sec"`
	// KernelEndpoint 是内核里该 peer 实际使用的端点，可能因域名重解析或
	// endpoint roaming 与配置里的 endpoint 不同。
	KernelEndpoint string `json:"kernel_endpoint"`
}

// attachRuntime 给列表 DTO 补充运行态摘要，失败时保持默认值（未运行）。
func attachRuntime(d *instanceDTO) {
	dev, err := wg.Status(d.Name)
	if err != nil {
		return
	}
	d.Running = true
	for _, p := range dev.Peers {
		if d.KernelEndpoint == "" && p.Endpoint != "" {
			d.KernelEndpoint = p.Endpoint
		}
		if p.LastHandshake.IsZero() {
			continue
		}
		sec := int64(time.Since(p.LastHandshake).Seconds())
		if d.LastHandshakeSec < 0 || sec < d.LastHandshakeSec {
			d.LastHandshakeSec = sec
		}
	}
}

func toInstanceDTO(i store.Instance) instanceDTO {
	subnets := i.LANSubnets
	if subnets == nil {
		subnets = []string{}
	}
	out := instanceDTO{
		Name: i.Name, Role: i.Role, Enabled: i.Enabled, ListenPort: i.ListenPort,
		Address4: i.Address4, Address6: i.Address6, MTU: i.MTU, DNS: i.DNS,
		Endpoint: i.Endpoint, NAT: i.NAT, AllowRouter: i.AllowRouter, Isolate: i.IsolateClients,
		AllowUpstream: i.AllowUpstream, UpstreamSnat: i.UpstreamSnatEnabled(),
		LANViaTunnel: i.LANViaTunnel,
		LANSnat:      i.LANSnat, LANSubnets: subnets,
		ClientCount: len(i.Clients), Clients: []clientDTO{},
		PrivateKey: i.PrivateKey, Peer: i.Peer,
		LastHandshakeSec: -1,
	}
	if pub, err := wg.PublicOf(i.PrivateKey); err == nil {
		out.PublicKey = pub
	}
	for _, cl := range i.Clients {
		out.Clients = append(out.Clients, toClientDTO(cl))
	}
	return out
}

func toClientDTO(c store.Client) clientDTO {
	subnets := c.RemoteSubnets
	if subnets == nil {
		subnets = []string{}
	}
	return clientDTO{
		ID: c.ID, Name: c.Name, Address4: c.Address4, Address6: c.Address6,
		PublicKey: c.PublicKey, PrivateKey: c.PrivateKey, PresharedKey: c.PresharedKey,
		AllowedIPs: c.ClientAllowedIPs, DNS: c.ClientDNS,
		MTU: c.ClientMTU, RemoteSubnets: subnets, Expires: c.Expires, Disabled: c.Disabled,
	}
}

// ---------- helpers ----------

func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("请求体为空")
	}
	return json.Unmarshal(body, v)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, kind, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"code": kind, "message": msg}})
}

func statusOf(err error) int {
	if errors.Is(err, core.ErrNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}
