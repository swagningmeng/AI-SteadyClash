//go:build windows

// AI-SteadyClash is a native single-user Windows desktop and tray application.
package main

import (
	"context"
	"errors"
	"flag"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"aisteadyclash/internal/desktop"
	"aisteadyclash/internal/nativeui"
	"aisteadyclash/internal/sysproxy"
	"aisteadyclash/internal/tray"
	"aisteadyclash/internal/webui"
	"golang.org/x/sys/windows"
)

func main() {
	runtime.GOMAXPROCS(min(4, runtime.GOMAXPROCS(0)))
	debug.SetMemoryLimit(12 << 20)
	if err := run(); err != nil {
		tray.Alert(err.Error())
	}
}

func run() error {
	home, err := os.UserCacheDir()
	if err != nil {
		return errors.New("无法定位当前用户的本地数据目录。")
	}
	exe, err := os.Executable()
	if err != nil {
		return errors.New("无法定位客户端程序。")
	}
	dir := flag.String("dir", filepath.Join(home, "AI-SteadyClash"), "本地私有配置目录")
	quiet := flag.Bool("tray", false, "启动到托盘")
	recoverProxy := flag.Bool("restore-proxy", false, "仅恢复中断前的系统代理")
	serve := flag.Bool("console", false, "启动本地控制台但不打开浏览器")
	duration := flag.Duration("duration", 0, "运行指定时长后正常退出，默认持续运行")
	flag.Parse()
	if flag.NArg() != 0 {
		return errors.New("无法识别的参数。")
	}

	if *duration < 0 {
		return errors.New("运行时长不能为负数。")
	}
	if *recoverProxy {
		if err := sysproxy.Restore(*dir); err != nil {
			return errors.New("系统代理无法还原，请检查是否有其他实例或系统代理设置已被改动。")
		}
		return nil
	}
	nativeui.EnableDPI()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	name, _ := windows.UTF16PtrFromString("Local\\AI-SteadyClash-Show-" + user.User.Sid.String())
	event, err := windows.CreateEvent(nil, 0, 0, name)
	if event != 0 {
		defer windows.CloseHandle(event)
	}
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return windows.SetEvent(event)
	}
	if err != nil {
		return err
	}
	if *duration > 0 {
		defer time.AfterFunc(*duration, cancel).Stop()
	}
	app := desktop.New(*dir, filepath.Join(filepath.Dir(exe), "mihomo.exe"), func() {
		tray.Update()
		nativeui.Update()
	})
	web := &console{app: app}
	if *serve {
		if err = web.start(); err != nil {
			return err
		}
	}
	host := &nativeui.Host{Context: ctx, Control: app, Web: web.open, Alert: tray.Alert}
	appDone := make(chan error, 1)
	go func() { appDone <- app.Run(ctx); cancel() }()
	awake := make(chan struct{})
	go func() {
		defer close(awake)
		for {
			if _, e := windows.WaitForSingleObject(event, windows.INFINITE); e != nil || ctx.Err() != nil {
				return
			}
			host.Open()
		}
	}()
	if !*quiet {
		host.Open()
	}
	var background sync.Once
	menu := tray.Menu{
		Snapshot: func() tray.State {
			s := app.Snapshot()
			if *quiet && !s.Busy && (s.Phase == "blocked" || s.Phase == "locked" || s.Phase == "stopped") {
				background.Do(func() { go nativeui.ReleaseBackground() })
			}
			return menuState(s)
		},
		Action: func(cmd string) {
			switch cmd {
			case "quit":
				cancel()
			case "open":
				host.Open()
			case "web":
				go func() {
					if e := web.open(); e != nil {
						tray.Alert(e.Error())
					}
				}()
			default:
				go func() {
					a := menuAction(cmd, app.Snapshot())
					if e := app.Do(ctx, a); e != nil && ctx.Err() == nil {
						tray.Alert(e.Error())
					}
				}()
			}
		},
	}
	trayErr := tray.Run(ctx, menu)
	cancel()
	_ = windows.SetEvent(event)
	<-awake
	host.Wait()
	web.close()
	return errors.Join(trayErr, <-appDone)
}

// Lazy initialization keeps port 17890 closed until explicitly requested.
type console struct {
	mu     sync.Mutex
	app    *desktop.App
	server *http.Server
	closed bool
}

func (c *console) start() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return desktop.ErrStopped
	}
	if c.server != nil {
		return nil
	}
	ln, err := net.Listen("tcp4", webui.Address)
	if err != nil {
		return errors.New("网页控制台端口 17890 已被占用，仍可使用桌面窗口。")
	}
	srv := webui.New(c.app)
	c.server = srv
	go func() {
		_ = srv.Serve(ln)
		c.mu.Lock()
		c.server = nil
		c.mu.Unlock()
	}()
	return nil
}
func (c *console) open() error {
	if err := c.start(); err != nil {
		return err
	}
	if tray.OpenConsole() != nil {
		return errors.New("请在浏览器中访问 http://127.0.0.1:17890/")
	}
	return nil
}
func (c *console) close() {
	c.mu.Lock()
	c.closed = true
	srv := c.server
	c.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
	}
}
func menuAction(cmd string, s desktop.State) desktop.Action {
	a := desktop.Action{Kind: cmd}
	if r, ok := strings.CutPrefix(cmd, "region:"); ok {
		a.Kind = "region"
		a.Region = r
	}
	if cmd == "system" || cmd == "tun" {
		on := (cmd == "system" && !s.System) || (cmd == "tun" && !s.TUN)
		a.Enabled = &on
	}
	return a
}
func menuState(s desktop.State) tray.State {
	label := map[string]string{"starting": "启动中", "screening": "筛选中", "recovering": "正在恢复", "verifying": "复核中", "switching": "正在切换", "heartbeat": "存活检查", "locked": "正常", "blocked": "无合格节点", "stopped": "等待配置"}[s.Phase]
	if s.Busy {
		label = "处理中"
	} else if !s.Running && s.Error != "" {
		label = "请检查控制台"
	}
	return tray.State{Status: label, Ready: s.Running && !s.Busy, Current: s.Current, Country: s.Country, Locked: s.Locked, Regions: s.Regions, System: s.System, TUN: s.TUN}
}
