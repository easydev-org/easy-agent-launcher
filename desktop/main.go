//go:build desktop

package main

import (
	"embed"
	"flag"
	"log/slog"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	cfgPath := flag.String("config", "", "launcher config file (default <data>/config.json)")
	dataDir := flag.String("data", "", "launcher data directory (default ~/.easy-agent)")
	flag.Parse()
	if *cfgPath == "" && *dataDir != "" {
		*cfgPath = *dataDir + "/config.json"
	}
	app, err := NewDesktopApp(*cfgPath)
	if err != nil {
		slog.Error("desktop init", "err", err)
		os.Exit(1)
	}

	// tray: most actions are also available inside the web UI; the tray keeps
	// the app reachable while the window is hidden.
	tray := &menu.Menu{
		Items: []*menu.MenuItem{
			menu.Text("打开控制台", func(*menu.CallbackData) { app.OpenWebUI() }),
			menu.Text("重启服务", func(*menu.CallbackData) { _ = app.Restart() }),
			menu.Text("查看日志目录", func(*menu.CallbackData) { app.OpenLogs() }),
			menu.Separator(),
			menu.Text("退出（停止所有服务）", func(*menu.CallbackData) { app.Quit() }),
		},
	}

	err = wails.Run(&options.App{
		Title:     "EasyAgent",
		Width:     1240,
		Height:    840,
		MinWidth:  900,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:    app.startup,
		OnDomReady:   app.domReady,
		OnBeforeExit: app.beforeExit,
		OnShutdown:   app.shutdown,
		Bind:         []interface{}{app},
		SystemTray:   tray,
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: "easydev-org.easy-agent.desktop",
			OnSecondInstanceLaunch: func(data options.SecondInstanceData) {
				if app.ctx != nil {
					runtime.WindowUnminimise(app.ctx)
					runtime.Show(app.ctx)
				}
			},
		},
		Mac: &mac.Options{
			TitleBar:             mac.TitleBarDefault(),
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			About: &mac.AboutInfo{
				Title:   "EasyAgent",
				Message: "easy-agent desktop (core + resource services)",
			},
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
		},
	})
	if err != nil {
		slog.Error("wails run", "err", err)
		os.Exit(1)
	}
}
