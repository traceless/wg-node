package api

import (
	"io/fs"
	"net/http"
	"strings"

	webui "github.com/traceless/wg-node/web"
)

// static 提供内嵌前端资源，并对 HTML/JS/CSS 关闭浏览器缓存，避免升级后加载旧文件。
func (s *Server) static() http.Handler {
	fileServer := http.FileServer(http.FS(webui.FS))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 前端资源随二进制发布，禁止浏览器缓存，避免升级后仍加载旧页面
		w.Header().Set("Cache-Control", "no-store")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeErr(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		if r.URL.Path == "/" || r.URL.Path == "" {
			data, err := webui.FS.ReadFile("index.html")
			if err != nil {
				http.Error(w, "index not found", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

var _ fs.FS = webui.FS
