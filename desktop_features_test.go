package main

import (
	"errors"
	"testing"

	"hdu-library-sniper/internal/core"
)

func TestPowerGuardReconcileAndRelease(t *testing.T) {
	acquires := 0
	releases := 0
	var lastReason string

	guard := newPowerGuard(func(reason string) func() {
		acquires++
		lastReason = reason
		return func() { releases++ }
	})

	guard.Reconcile(false, "")
	if acquires != 0 || releases != 0 {
		t.Fatalf("unexpected calls when idle: acquires=%d releases=%d", acquires, releases)
	}

	guard.Reconcile(true, "即将进入 20:00 自动抢座窗口")
	guard.Reconcile(true, "即将进入 20:00 自动抢座窗口") // idempotent
	if acquires != 1 || releases != 0 || lastReason != "即将进入 20:00 自动抢座窗口" {
		t.Fatalf("unexpected state after acquire: acquires=%d releases=%d reason=%q", acquires, releases, lastReason)
	}

	guard.Reconcile(true, "正在执行图书馆抢座")
	if acquires != 2 || releases != 1 || lastReason != "正在执行图书馆抢座" {
		t.Fatalf("expected reason swap to release old and acquire new: acquires=%d releases=%d", acquires, releases)
	}

	guard.Release()
	guard.Release() // idempotent
	if acquires != 2 || releases != 2 {
		t.Fatalf("expected clean single release: acquires=%d releases=%d", acquires, releases)
	}
}

func TestBuildTraySummary(t *testing.T) {
	status, tip := buildTraySummary(false, "idle", core.NextExecutionTarget{})
	if status == "" || tip != "HDU Library Sniper · 登录已失效" {
		t.Fatalf("unauthenticated summary = (%q, %q)", status, tip)
	}

	status, tip = buildTraySummary(true, "running", core.NextExecutionTarget{})
	if tip != "HDU Library Sniper · 正在抢座" || status == "" {
		t.Fatalf("running summary = (%q, %q)", status, tip)
	}

	status, tip = buildTraySummary(true, "idle", core.NextExecutionTarget{
		Kind: core.NextTargetBooking,
		At:   "2026/12/17 20:00:00",
	})
	if status != "下次预约：2026/12/17 20:00:00" || tip != "HDU Library Sniper · 下次预约 2026/12/17 20:00:00" {
		t.Fatalf("booking summary = (%q, %q)", status, tip)
	}

	status, tip = buildTraySummary(true, "idle", core.NextExecutionTarget{
		Kind: core.NextTargetCheckIn,
		At:   "2026/12/18 08:01:00",
	})
	if status != "下次签到：2026/12/18 08:01:00" || tip != "HDU Library Sniper · 下次签到 2026/12/18 08:01:00" {
		t.Fatalf("checkin summary = (%q, %q)", status, tip)
	}
}

func TestBadgeTrackerTransitions(t *testing.T) {
	var seen []string
	bt := newBadgeTracker(func(text string) {
		seen = append(seen, text)
	})

	bt.NoteAlert()
	bt.NoteAlert()
	bt.SetAuthRequired(true)
	bt.ClearUnread() // auth_required keeps "!"
	bt.SetAuthRequired(false)
	bt.ClearUnread() // no-op when already ""

	want := []string{"1", "2", "!", ""}
	if len(seen) != len(want) {
		t.Fatalf("badge transitions = %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("badge[%d] = %q, want %q (all: %v)", i, seen[i], want[i], seen)
		}
	}
}

func TestFormatUpdaterError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errors.New("Get https://github.com/...: context deadline exceeded"), "连接更新服务器超时，请稍后重试或检查代理设置"},
		{errors.New("dial tcp: lookup github.com: no such host"), "无法解析更新服务器域名，请检查网络连接或 DNS 设置"},
		{errors.New("dial tcp 1.2.3.4:443: connect: connection refused"), "无法连接到 GitHub 更新源，请检查网络或代理配置"},
		{errors.New("x509: certificate has expired"), "更新服务器证书校验失败，请检查系统时间或网络代理"},
	}
	for _, tc := range cases {
		if got := formatUpdaterError(tc.err); got != tc.want {
			t.Fatalf("formatUpdaterError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
