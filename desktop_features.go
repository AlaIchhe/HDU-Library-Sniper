package main

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"

	"hdu-library-sniper/internal/auth"
	"hdu-library-sniper/internal/core"
)

// mygoKeyring adapts mygo.Secrets to auth.Keyring so the desktop app stores its
// AES-256-GCM master key in the OS credential store (Keychain / Credential Manager / Secret Service).
type mygoKeyring struct{}

func (mygoKeyring) Get(key string) ([]byte, error) {
	v, err := mygo.Secrets.Get(key)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return nil, auth.ErrKeyNotFound
	}
	return v, err
}

func (mygoKeyring) Set(key string, value []byte) error {
	return mygo.Secrets.Set(key, value)
}

// formatUpdaterError translates raw Go / network errors from update checks into concise Chinese hints.
func formatUpdaterError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded"):
		return "连接更新服务器超时，请稍后重试或检查代理设置"
	case strings.Contains(msg, "no such host") || strings.Contains(msg, "lookup "):
		return "无法解析更新服务器域名，请检查网络连接或 DNS 设置"
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "eof"):
		return "无法连接到 GitHub 更新源，请检查网络或代理配置"
	case strings.Contains(msg, "tls") || strings.Contains(msg, "x509") || strings.Contains(msg, "certificate"):
		return "更新服务器证书校验失败，请检查系统时间或网络代理"
	default:
		return err.Error()
	}
}

// powerGuard manages a single OS keep-awake assertion so the host does not suspend
// during an imminent 20:00 booking window, active booking run, or pending auto check-in.
type powerGuard struct {
	mu      sync.Mutex
	acquire func(reason string) func()
	release func()
	reason  string
}

func newPowerGuard(acquire func(reason string) func()) *powerGuard {
	return &powerGuard{acquire: acquire}
}

func (g *powerGuard) Reconcile(need bool, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !need {
		if g.release != nil {
			g.release()
			g.release = nil
			g.reason = ""
			log.Printf("power keep-awake released")
		}
		return
	}
	if g.release != nil && g.reason == reason {
		return
	}
	if g.release != nil {
		g.release()
		g.release = nil
	}
	if g.acquire != nil {
		g.release = g.acquire(reason)
		g.reason = reason
		log.Printf("power keep-awake enabled: %s", reason)
	}
}

func (g *powerGuard) Release() {
	g.Reconcile(false, "")
}

// buildTraySummary derives the tray menu status line and hover tooltip from current runtime state.
func buildTraySummary(authenticated bool, runtimeState string, next core.NextExecutionTarget) (menuStatus, tooltip string) {
	switch {
	case !authenticated || runtimeState == "auth_required":
		return "状态：登录已失效，请重新登录", "HDU Library Sniper · 登录已失效"
	case runtimeState == "running":
		return "状态：正在执行自动抢座…", "HDU Library Sniper · 正在抢座"
	case next.Kind == core.NextTargetBooking && next.At != "":
		return "下次预约：" + next.At, "HDU Library Sniper · 下次预约 " + next.At
	case next.Kind == core.NextTargetCheckIn && next.At != "":
		return "下次签到：" + next.At, "HDU Library Sniper · 下次签到 " + next.At
	default:
		return "状态：已登录 · 暂无待执行任务", "HDU Library Sniper · 已登录"
	}
}

// badgeTracker computes the Dock/taskbar badge text from auth-required state and unread alerts.
type badgeTracker struct {
	mu           sync.Mutex
	authRequired bool
	unreadAlerts int
	lastText     string
	apply        func(text string)
}

func newBadgeTracker(apply func(text string)) *badgeTracker {
	return &badgeTracker{apply: apply}
}

func (b *badgeTracker) SetAuthRequired(required bool) {
	b.mu.Lock()
	b.authRequired = required
	text, changed := b.nextLocked()
	b.mu.Unlock()
	if changed && b.apply != nil {
		b.apply(text)
	}
}

func (b *badgeTracker) NoteAlert() {
	b.mu.Lock()
	b.unreadAlerts++
	text, changed := b.nextLocked()
	b.mu.Unlock()
	if changed && b.apply != nil {
		b.apply(text)
	}
}

func (b *badgeTracker) ClearUnread() {
	b.mu.Lock()
	b.unreadAlerts = 0
	text, changed := b.nextLocked()
	b.mu.Unlock()
	if changed && b.apply != nil {
		b.apply(text)
	}
}

func (b *badgeTracker) nextLocked() (string, bool) {
	var text string
	switch {
	case b.authRequired:
		text = "!"
	case b.unreadAlerts > 0:
		text = fmt.Sprintf("%d", b.unreadAlerts)
	default:
		text = ""
	}
	if text == b.lastText {
		return text, false
	}
	b.lastText = text
	return text, true
}

func newDesktopUpdaterPlugin() mygo.Plugin {
	return updater.New(updater.Options{
		OfferRelaunch: true,
		ErrorDetail:   formatUpdaterError,
	})
}

func setupJumpList(pg *mygo.Application) {
	if runtime.GOOS != "windows" {
		return
	}
	if err := pg.JumpList.SetTasks([]mygo.JumpListTask{
		{
			Title:       "打开主窗口",
			Description: "显示 HDU Library Sniper 主窗口",
		},
		{
			Title:       "打开运行日志",
			Description: "在资源管理器中定位 app.log",
			Args:        []string{"--open-log"},
		},
	}); err != nil {
		log.Printf("jumplist setup warning: %v", err)
	}
}

func notifyRolledBackUpdate(pg *mygo.Application, onClick func()) {
	prev := mygo.Updater.RolledBack()
	if prev == "" {
		return
	}
	log.Printf("updater rolled back failed update %s to %s", prev, pg.Version())
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:    "updater-rollback",
		Title: "已自动回滚异常更新",
		Body:  fmt.Sprintf("版本 %s 启动失败，已自动回退到 %s", prev, pg.Version()),
	})
	if onClick != nil {
		n.OnClick(onClick)
	}
	go func() {
		_ = n.Show()
	}()
}
