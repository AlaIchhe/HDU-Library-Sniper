package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"

	"hdu-library-sniper/internal/api"
	"hdu-library-sniper/internal/app"
	"hdu-library-sniper/internal/core"
	"hdu-library-sniper/internal/events"
)

//go:embed resources/icon.png
var appIconPNG []byte

// DesktopConfig gives the WebView the local loopback HTTP/SSE endpoint and per-launch auth token.
type DesktopConfig struct {
	BaseURL string `json:"baseUrl"`
	Token   string `json:"token"`
}

// DesktopAPI exposes startup readiness and the local HTTP/SSE bridge address to the WebView.
type DesktopAPI struct {
	readyCh chan struct{}
	mu      sync.Mutex
	cfg     DesktopConfig
	initErr error
}

func newDesktopAPI() *DesktopAPI {
	return &DesktopAPI{readyCh: make(chan struct{})}
}

func (d *DesktopAPI) setReady(cfg DesktopConfig, err error) {
	d.mu.Lock()
	d.cfg = cfg
	d.initErr = err
	d.mu.Unlock()
	close(d.readyCh)
}

// Config resolves once the embedded local HTTP/SSE server is listening, or returns the startup error.
func (d *DesktopAPI) Config(ctx context.Context) (DesktopConfig, error) {
	select {
	case <-d.readyCh:
	case <-ctx.Done():
		return DesktopConfig{}, ctx.Err()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg, d.initErr
}

func generateDesktopToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// setupFileLogging mirrors log output to a file under the app's logs directory.
// A windowsgui build has no console, so stderr alone loses every startup and
// runtime message; the desktop app is diagnosed from this file.
// It returns the file path and a closer for the open handle.
func setupFileLogging() (string, func()) {
	dir, err := mygo.App.Path(mygo.PathLogs)
	if err != nil {
		return "", func() {}
	}
	path := filepath.Join(dir, "app.log")
	if info, statErr := os.Stat(path); statErr == nil && info.Size() > 2<<20 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return "", func() {}
	}
	log.SetOutput(io.MultiWriter(os.Stderr, f))
	log.SetFlags(log.LstdFlags)
	return path, func() { _ = f.Close() }
}

func main() {
	pg := mygo.App
	pg.SetName("HDU Library Sniper")
	if os.Getenv("MYGO_GENERATE") == "" && !pg.RequestSingleInstanceLock() {
		return
	}
	logPath, closeLog := setupFileLogging()
	defer closeLog()

	mygo.Use(newDesktopUpdaterPlugin())
	mygo.Updater.SetPrereleases(strings.Contains(pg.Version(), "-"))
	desktop := newDesktopAPI()
	mygo.Bind(desktop)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	keepAwake := newPowerGuard(func(reason string) func() {
		return mygo.Power.KeepAwake(reason, false)
	})
	badge := newBadgeTracker(func(text string) {
		pg.Dock.SetBadge(text)
	})

	var (
		mu          sync.Mutex
		rt          *app.Runtime
		httpSrv     *http.Server
		unsubEvents func()
		offResume   func()
		offNet      func()
		mainWin     *mygo.Window
		tray        *mygo.Tray
		lastTrayKey string
		quitting    atomic.Bool
	)

	showWindow := func() {
		badge.ClearUnread()
		mu.Lock()
		win := mainWin
		if win != nil && !win.IsDestroyed() {
			mu.Unlock()
			if win.IsMinimized() {
				win.Restore()
			}
			win.Show()
			win.Focus()
			return
		}
		mu.Unlock()

		win = mygo.NewWindow(mygo.WindowOptions{
			Title:           "HDU Library Sniper",
			URL:             "/",
			Width:           1180,
			Height:          760,
			MinWidth:        760,
			MinHeight:       560,
			Hidden:          pg.WasOpenedAtLogin() || slices.Contains(os.Args[1:], "--background"),
			StateKey:        "main",
			BackgroundColor: "light-dark(#f8fafc, #09090b)",
		})
		win.OnFocus(func() {
			badge.ClearUnread()
		})
		win.OnClose(func(e *mygo.CloseEvent) {
			if !quitting.Load() {
				e.PreventDefault()
				win.Hide()
			}
		})
		mu.Lock()
		mainWin = win
		mu.Unlock()
	}

	var refreshDesktopState func()

	buildTrayMenu := func(statusLabel string, openAtLogin bool) *mygo.Menu {
		return mygo.NewMenu([]*mygo.MenuItem{
			{Label: statusLabel, Disabled: true},
			mygo.Separator(),
			{Label: "显示窗口", Click: func(*mygo.MenuItem, *mygo.Window) { showWindow() }},
			{Label: "立即同步预约与签到", Click: func(*mygo.MenuItem, *mygo.Window) {
				mu.Lock()
				cur := rt
				mu.Unlock()
				if cur != nil {
					cur.Scheduler.SyncAsync()
				}
			}},
			{
				Label:   "开机自启动",
				Type:    mygo.MenuItemCheckbox,
				Checked: openAtLogin,
				Click: func(item *mygo.MenuItem, _ *mygo.Window) {
					_ = pg.SetOpenAtLogin(item.Checked)
					if refreshDesktopState != nil {
						go refreshDesktopState()
					}
				},
			},
			{Label: "检查更新…", Click: func(*mygo.MenuItem, *mygo.Window) { updater.CheckForUpdates() }},
			{Label: "打开运行日志", Click: func(*mygo.MenuItem, *mygo.Window) {
				if logPath != "" {
					mygo.Shell.ShowItemInFolder(logPath)
				}
			}},
			mygo.Separator(),
			{Label: "退出", Click: func(*mygo.MenuItem, *mygo.Window) {
				quitting.Store(true)
				pg.Quit()
			}},
		})
	}

	refreshDesktopState = func() {
		mu.Lock()
		cur := rt
		tr := tray
		mu.Unlock()
		if cur == nil {
			return
		}
		needAwake, reason := cur.Scheduler.ShouldKeepAwake()
		keepAwake.Reconcile(needAwake, reason)

		status := cur.Scheduler.Status()
		authed := cur.Auth.Authenticated()
		badge.SetAuthRequired(status.State == "auth_required")

		if tr == nil {
			return
		}
		menuStatus, tooltip := buildTraySummary(authed, status.State, cur.Scheduler.NextExecutionTarget())
		openAtLogin := pg.OpenAtLogin()
		key := menuStatus + "|" + tooltip
		if openAtLogin {
			key += "|1"
		} else {
			key += "|0"
		}
		mu.Lock()
		if key == lastTrayKey {
			mu.Unlock()
			return
		}
		lastTrayKey = key
		mu.Unlock()
		tr.SetToolTip(tooltip)
		tr.SetMenu(buildTrayMenu(menuStatus, openAtLogin))
	}

	pg.OnSecondInstance(func(args []string, _ string) {
		if slices.Contains(args, "--open-log") && logPath != "" {
			mygo.Shell.ShowItemInFolder(logPath)
			return
		}
		showWindow()
	})
	pg.OnNotificationClick(func(_ string) { showWindow() })
	pg.OnActivate(func(hasVisible bool) {
		if !hasVisible {
			showWindow()
		}
	})
	pg.OnWindowAllClosed(func() {})
	pg.OnBeforeQuit(func(*mygo.QuitEvent) { quitting.Store(true) })
	pg.OnQuit(func() {
		cancel()
		keepAwake.Release()
		mu.Lock()
		unsub := unsubEvents
		unsubEvents = nil
		stopResume := offResume
		offResume = nil
		stopNet := offNet
		offNet = nil
		srv := httpSrv
		httpSrv = nil
		cur := rt
		mu.Unlock()
		if stopResume != nil {
			stopResume()
		}
		if stopNet != nil {
			stopNet()
		}
		if unsub != nil {
			unsub()
		}
		if srv != nil {
			shutCtx, shutCancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = srv.Shutdown(shutCtx)
			shutCancel()
		}
		if cur != nil {
			_ = cur.Close()
		}
	})

	pg.WhenReady(func() {
		if runtime.GOOS == "darwin" {
			pg.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
				{Label: "HDU Library Sniper", Submenu: []*mygo.MenuItem{
					{Role: mygo.RoleAbout},
					updater.MenuItem(),
					mygo.Separator(),
					{Role: mygo.RoleHide},
					{Role: mygo.RoleHideOthers},
					{Role: mygo.RoleUnhide},
					mygo.Separator(),
					{Role: mygo.RoleQuit},
				}},
				{Role: mygo.RoleEditMenu},
				{Role: mygo.RoleWindowMenu},
			}))
		}
		setupJumpList(pg)
		notifyRolledBackUpdate(pg, showWindow)

		userDir, _ := pg.Path(mygo.PathUserData)
		if logPath != "" {
			log.Printf("HDU Library Sniper %s starting; user data %s", pg.Version(), userDir)
			log.Printf("logging to %s", logPath)
		}
		token := generateDesktopToken()
		opened, err := app.Open(userDir, nil, app.Options{
			DesktopToken:  token,
			SecretKeyring: mygoKeyring{},
		})
		if err != nil {
			desktop.setReady(DesktopConfig{}, err)
			log.Printf("backend startup error: %v", err)
		} else if ln, listenErr := net.Listen("tcp", "127.0.0.1:0"); listenErr != nil {
			_ = opened.Close()
			desktop.setReady(DesktopConfig{}, listenErr)
			log.Printf("local http listen error: %v", listenErr)
		} else {
			windowInFront := func() bool {
				mu.Lock()
				win := mainWin
				mu.Unlock()
				return win != nil && !win.IsDestroyed() && win.IsVisible() && win.IsFocused() && !win.IsMinimized()
			}
			unsub := opened.Events.OnPublish(func(msg events.Message) {
				if msg.Name != events.TopicAppEvent {
					return
				}
				ev, ok := msg.Payload.(api.AppEvent)
				if !ok {
					return
				}
				switch ev.Kind {
				case api.AppEventSession, api.AppEventRuntime:
					go refreshDesktopState()
				case api.AppEventNotification:
					if ev.Notification == nil || windowInFront() {
						return
					}
					notif := *ev.Notification
					if notif.Level == core.NotifyError || notif.Level == core.NotifyWarning {
						badge.NoteAlert()
					}
					go func() {
						n := mygo.NewNotification(mygo.NotificationOptions{
							Title: notif.Title,
							Body:  notif.Body,
						})
						n.OnClick(func() { showWindow() })
						_ = n.Show()
					}()
				}
			})

			srv := &http.Server{
				Handler:           opened.Handler,
				ReadHeaderTimeout: 10 * time.Second,
			}
			go func() {
				if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
					log.Printf("local http server error: %v", serveErr)
				}
			}()

			resumeOff := mygo.Power.OnResume(func() {
				log.Printf("system resumed from sleep; waking scheduler")
				opened.Scheduler.WakeUp("system_resume")
				go refreshDesktopState()
			})
			netOff := mygo.Network.OnChanged(func(st mygo.NetworkStatus) {
				if st.Online {
					log.Printf("network became online; waking scheduler")
					opened.Scheduler.WakeUp("network_online")
					go refreshDesktopState()
				}
			})

			mu.Lock()
			rt = opened
			httpSrv = srv
			unsubEvents = unsub
			offResume = resumeOff
			offNet = netOff
			mu.Unlock()

			if pg.IsPackaged() {
				if done, _ := opened.Store.GetSetting("autostart_initialized"); done == "" {
					_ = pg.SetOpenAtLogin(true)
					_ = opened.Store.SetSetting("autostart_initialized", "1")
				}
			}

			opened.Start(ctx)
			desktop.setReady(DesktopConfig{
				BaseURL: "http://" + ln.Addr().String(),
				Token:   token,
			}, nil)
			mygo.Updater.ConfirmStart()

			go func() {
				ticker := time.NewTicker(30 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						refreshDesktopState()
					}
				}
			}()
		}

		if slices.Contains(os.Args[1:], "--open-log") && logPath != "" {
			mygo.Shell.ShowItemInFolder(logPath)
		}
		showWindow()

		initialMenu := buildTrayMenu("状态：正在初始化…", pg.OpenAtLogin())
		createdTray, trayErr := mygo.NewTray(mygo.TrayOptions{
			ID:      "main",
			Icon:    appIconPNG,
			ToolTip: "HDU Library Sniper",
			Menu:    initialMenu,
		})
		if trayErr != nil {
			log.Printf("tray setup warning: %v", trayErr)
		} else {
			createdTray.OnClick(func() { showWindow() })
			mu.Lock()
			tray = createdTray
			mu.Unlock()
			go refreshDesktopState()
		}
	})

	if err := pg.Run(); err != nil {
		log.Fatal(err)
	}
}
