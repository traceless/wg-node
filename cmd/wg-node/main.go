// wg-node 是一个同时支持 Debian/Ubuntu 与 OpenWrt 的 WireGuard 管理服务。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/traceless/wg-node/internal/api"
	"github.com/traceless/wg-node/internal/auth"
	"github.com/traceless/wg-node/internal/core"
	"github.com/traceless/wg-node/internal/fw"
	"github.com/traceless/wg-node/internal/store"
)

const version = "0.6.10"

// legacyDefaultPassword 是历史版本使用的固定初始口令；
// 启动时若发现仍在使用它，会自动轮换成随机口令并打印到日志。
const legacyDefaultPassword = "123456"

func main() {
	log.SetOutput(os.Stdout) // procd 下 stdout 记为 info，stderr 会被记为 err
	cfgPath := flag.String("config", "/etc/wg-node/config.json", "配置文件路径")
	listen := flag.String("listen", "", "覆盖 Web 监听地址（默认取配置文件）")
	once := flag.Bool("once", false, "只执行一次对账后退出")
	loginToken := flag.Bool("login-token", false, "打印当前免密登录令牌后退出")
	showVersion := flag.Bool("version", false, "打印版本后退出")
	flag.Parse()

	if *showVersion {
		log.Printf("wg-node %s", version)
		return
	}

	st, err := store.Open(*cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}

	// 供 LuCI 等受信任前端生成免密跳转链接，令牌随 10 分钟窗口轮换。
	if *loginToken {
		fmt.Println(auth.LinkToken(st.Snapshot().Server.Token, time.Now()))
		return
	}
	svc := core.New(st)
	cfg := st.Snapshot()

	// 首次启动生成随机管理口令并打印到日志；仍在使用历史固定口令时一并轮换。
	if cfg.Server.Auth.PassHash == "" || auth.Verify(cfg.Server.Auth.PassHash, legacyDefaultPassword) {
		pw, perr := auth.RandomPassword()
		if perr != nil {
			log.Fatalf("生成随机口令失败: %v", perr)
		}
		hash, herr := auth.Hash(pw)
		if herr != nil {
			log.Fatalf("生成口令失败: %v", herr)
		}
		if uerr := st.Update(func(c *store.Config) error {
			c.Server.Auth.PassHash = hash
			return nil
		}); uerr != nil {
			log.Fatalf("保存口令失败: %v", uerr)
		}
		log.Printf("已生成管理口令：用户名 %s，初始口令 %s（仅本次打印，请登录后在「系统」页修改）",
			cfg.Server.Auth.User, pw)
		cfg = st.Snapshot()
	}

	if *once {
		errs := svc.ReconcileAll()
		for _, e := range errs {
			log.Printf("对账失败: %v", e)
		}
		if len(errs) > 0 {
			os.Exit(1)
		}
		log.Printf("对账完成，实例数 %d", len(cfg.Instances))
		return
	}

	for _, e := range svc.ReconcileAll() {
		log.Printf("启动对账: %v", e)
	}
	if !fw.Available() {
		log.Printf("警告: 未找到 nft 命令，防火墙规则不会应用")
	}

	addr := cfg.Server.Listen
	if *listen != "" {
		addr = *listen
	}
	log.Printf("wg-node %s 启动，Web 监听 %s", version, addr)

	go schedule(svc)
	svc.StartRouteMonitor()
	svc.StartEndpointGuard()

	srv := &http.Server{
		Addr:              addr,
		Handler:           api.New(svc, st, cfg.Server.Token, version).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务退出: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	// 显式停止时停用接口并撤销路由/防火墙，避免“服务已停但隧道仍在”。
	for _, e := range svc.Teardown() {
		log.Printf("停止清理: %v", e)
	}
	log.Printf("wg-node 已退出")
}

// schedule 运行内置定时任务：状态对账与到期检查。
func schedule(svc *core.Service) {
	reconcile := time.NewTicker(60 * time.Second)
	expiry := time.NewTicker(30 * time.Second)
	defer reconcile.Stop()
	defer expiry.Stop()
	for {
		select {
		case <-reconcile.C:
			for _, e := range svc.ReconcileAll() {
				log.Printf("周期对账: %v", e)
			}
		case <-expiry.C:
			n, err := svc.EnforceExpiry()
			if err != nil {
				log.Printf("到期检查失败: %v", err)
			} else if n > 0 {
				log.Printf("已禁用 %d 个到期客户端", n)
			}
		}
	}
}
