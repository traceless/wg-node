// Package webui 内嵌前端静态资源，供 wg-node 单二进制直接提供页面。
package webui

import "embed"

//go:embed index.html app.js app.css ui.js api.js i18n.js views vendor
var FS embed.FS
