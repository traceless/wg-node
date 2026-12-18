// Package api 提供 REST 接口，供独立前端与脚本调用。
package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/traceless/wg-node/internal/core"
	"github.com/traceless/wg-node/internal/store"
	"github.com/traceless/wg-node/internal/wg"
)

// Server 是 HTTP 层。
type Server struct {
	svc     *core.Service
	token   string
	version string
}

// New 构造 HTTP 层。
func New(svc *core.Service, token, version string) *Server {
	return &Server{svc: svc, token: token, version: version}
}

// Handler 返回带鉴权与日志的根处理器。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/", s.route)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
	})
	return s.auth(mux)
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		token := strings.TrimPrefix(h, "Bearer ")
		if len(token) != len(s.token) || subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			writeErr(w, http.StatusUnauthorized, "unauthorized", "缺少或错误的访问令牌")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/v1"), "/"), "/")
	switch {
	case len(parts) == 1 && parts[0] == "system":
		s.system(w, r)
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
		"version": s.version,
		"kernel":  strings.TrimSpace(string(kernel)),
		"os":      "linux",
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
			out = append(out, toInstanceDTO(i))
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

// ---------- DTO ----------

type clientDTO struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Address4      string   `json:"address4"`
	Address6      string   `json:"address6"`
	PublicKey     string   `json:"public_key"`
	AllowedIPs    string   `json:"allowed_ips"`
	DNS           string   `json:"dns"`
	MTU           string   `json:"mtu"`
	RemoteSubnets []string `json:"remote_subnets"`
	Expires       int64    `json:"expires"`
	Disabled      bool     `json:"disabled"`
}

type instanceDTO struct {
	Name        string      `json:"name"`
	Role        string      `json:"role"`
	Enabled     bool        `json:"enabled"`
	ListenPort  int         `json:"listen_port"`
	Address4    string      `json:"address4"`
	Address6    string      `json:"address6"`
	MTU         int         `json:"mtu"`
	DNS         string      `json:"dns"`
	Endpoint    string      `json:"endpoint"`
	NAT         bool        `json:"nat"`
	AllowRouter bool        `json:"allow_router"`
	Isolate     bool        `json:"isolate"`
	PublicKey   string      `json:"public_key"`
	Clients     []clientDTO `json:"clients"`
	ClientCount int         `json:"client_count"`
}

func toInstanceDTO(i store.Instance) instanceDTO {
	out := instanceDTO{
		Name: i.Name, Role: i.Role, Enabled: i.Enabled, ListenPort: i.ListenPort,
		Address4: i.Address4, Address6: i.Address6, MTU: i.MTU, DNS: i.DNS,
		Endpoint: i.Endpoint, NAT: i.NAT, AllowRouter: i.AllowRouter, Isolate: i.IsolateClients,
		ClientCount: len(i.Clients), Clients: []clientDTO{},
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
		PublicKey: c.PublicKey, AllowedIPs: c.ClientAllowedIPs, DNS: c.ClientDNS,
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
