package bootstrap

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"twitter_read_play/internal/browser"
	"twitter_read_play/internal/light"
	"twitter_read_play/internal/machine"
	"twitter_read_play/internal/store"
)

// 轻量版（twitter-read-play-light）桌面入口：
// 只起 store / 设备 / 内置浏览器三件套，绝不构造 role/watch/livechat ——
// 轻量版明确「不创建角色、不复用完整版配置」。
//
// 端口从 7982 起（完整版 7991+，codie_stream_play 7981），数据目录独立
// (~/Library/Application Support/TwitterReadPlayLight)，因此两个应用可以同时开。

const lightStartPort = 7982

// BuildLight 初始化轻量版管理器并返回路由。cleanup 幂等。
func BuildLight(opt Options) (http.Handler, func(), error) {
	st, err := store.New(opt.DataDir)
	if err != nil {
		return nil, nil, err
	}
	mm, err := machine.NewManager(st)
	if err != nil {
		return nil, nil, err
	}
	bm := browser.NewManager(opt.browserDriver, st)
	srv := light.New(light.Config{
		Store: st, Machines: mm, Browser: bm, Static: opt.Static,
		Desktop: true, Origin: opt.Origin, DesktopToken: opt.DesktopToken,
	})
	cleanup := func() {
		srv.Close()
		bm.Close()
	}
	return srv.Routes(), cleanup, nil
}

// ServeLightDesktop 起轻量版本机服务并打开 MyGo 窗口（阻塞到窗口关闭）。
func ServeLightDesktop(opt Options) error {
	opt.Desktop = true
	if opt.DataDir == "" {
		opt.DataDir = DesktopDataDirLight()
	}
	logPath, closeLog := setupDesktopLog(opt.DataDir)
	defer closeLog()
	opt.desktopLogPath = logPath
	opt.webViewArgs = applyWebViewProxyArgs(opt.DataDir)
	log.Printf("twitter-read-play-light %s 启动（%s/%s，数据目录 %s）",
		opt.Version, runtime.GOOS, runtime.GOARCH, opt.DataDir)
	if logPath != "" {
		log.Printf("日志文件: %s", logPath)
	}

	drv := newMygoDriver()
	opt.browserDriver = drv
	ln, err := listenFrom(lightStartPort, 32)
	if err != nil {
		return err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	opt.Origin = fmt.Sprintf("http://localhost:%d", port)
	// 与完整版相同的窗口凭据模型：本机其它进程 / DNS 重绑定不能直接调 API。
	tbuf := make([]byte, 32)
	if _, err := rand.Read(tbuf); err != nil {
		_ = ln.Close()
		return err
	}
	opt.DesktopToken = hex.EncodeToString(tbuf)
	base := opt.Origin + "/desktop-start?t=" + opt.DesktopToken

	mux, cleanup, err := BuildLight(opt)
	if err != nil {
		_ = ln.Close()
		return err
	}
	go func() {
		if err := http.Serve(ln, mux); err != nil && err != http.ErrServerClosed {
			log.Printf("轻量版本地服务退出: %v", err)
			os.Exit(1)
		}
	}()

	// 等服务就绪再开窗口；探测用直连 client，不受进程代理影响。
	probe := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := probe.Get(opt.Origin + "/api/health")
		if err == nil {
			resp.Body.Close()
			ready = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		log.Printf("警告: %s 5s 内没能自测通过，仍然开窗", opt.Origin)
	}
	log.Printf("twitter-read-play-light 桌面模式（本地服务 %s）", opt.Origin)

	return runWindowAs(opt, base, drv, cleanup, windowSpec{
		Title: "Twitter Read Play Light", Width: 980, Height: 760, MinWidth: 760, MinHeight: 560,
		StateKey: "light-main",
	})
}

// DesktopDataDirLight 轻量版数据目录：与完整版 TwitterReadPlay 完全分开。
func DesktopDataDirLight() string {
	if base, err := os.UserConfigDir(); err == nil {
		return filepath.Join(base, "TwitterReadPlayLight")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".twitter_read_play_light")
}
