// twitter-read-play-light：轻量版 Twitter 播报应用。
//
// 打开窗口 → 填 X 账号 → 在应用内登录 X → 登录完成后直接把这个账号的推文
// 从最新到最旧逐条播报到匹配到的 Codie 设备（使用设备当前槽位角色的声音）。
// 不创建角色、不配数据源、不复用完整版配置。
//
// 桌面窗口通过本机 HTTP 服务与同一进程内的 API 通信；前端构建产物 front/dist
// 由 go:embed 嵌入二进制。独立 mygo 项目根：`go tool mygo build light`。
package main

import (
	"embed"
	"flag"
	"fmt"
	"log"
	"runtime"

	"twitter_read_play/internal/bootstrap"
)

//go:embed all:front/dist
var webFS embed.FS

var version = "dev"

func main() {
	var (
		dataDir = flag.String("data", "", "数据目录（默认：用户配置目录下的 TwitterReadPlayLight）")
		showVer = flag.Bool("version", false, "打印版本")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("twitter-read-play-light %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
		return
	}

	opt := bootstrap.Options{DataDir: *dataDir, Static: webFS, Version: version}
	if err := bootstrap.ServeLightDesktop(opt); err != nil {
		log.Fatal(err)
	}
}
