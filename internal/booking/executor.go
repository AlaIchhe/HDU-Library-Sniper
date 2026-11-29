package booking

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"hdu-library-sniper/internal/api"
	"hdu-library-sniper/internal/core"
	"hdu-library-sniper/internal/events"
	"hdu-library-sniper/internal/hdu"
	"hdu-library-sniper/internal/store"
)

type confirmState int

const (
	confirmUnknown confirmState = iota
	confirmAbsent
	confirmFound
)

// Executor runs immediate, dry-run, 19:59 prelock, and 20:00 burst seat reservations.
type Executor struct {
	store   *store.Store
	bus     *events.Bus
	clock   core.Clock
	sleepFn func(context.Context, time.Duration)
	gate    *hdu.WriteGate

	mu          sync.Mutex
	lockedSeats []Lock
}

func NewExecutor(st *store.Store, bus *events.Bus) *Executor {
	return NewExecutorWithOptions(st, bus, core.RealClock{}, sleepContext)
}

func NewExecutorWithOptions(st *store.Store, bus *events.Bus, clock core.Clock, sleepFn func(context.Context, time.Duration)) *Executor {
	if clock == nil {
		clock = core.RealClock{}
	}
	if sleepFn == nil {
		sleepFn = sleepContext
	}
	return &Executor{
		store:   st,
		bus:     bus,
		clock:   clock,
		sleepFn: sleepFn,
		gate:    hdu.NewWriteGate(WriteInterval, clock, sleepFn),
	}
}

// WriteGate returns the monotonic global write gate shared across booking, check-in, and manual actions.
func (e *Executor) WriteGate() *hdu.WriteGate {
	return e.gate
}

func (e *Executor) SetWriteInterval(d time.Duration) {
	e.gate.SetInterval(d)
}

// NoteExternalWrite records a completed write outside Executor (e.g. manual booking action).
func (e *Executor) NoteExternalWrite(err error) {
	if e == nil || e.gate == nil {
		return
	}
	e.gate.NoteError(err)
}

func sleepContext(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (e *Executor) pacedWrite(ctx context.Context, deadline time.Time, fn func() (hdu.ActionResult, error)) (hdu.ActionResult, error) {
	if err := e.gate.WaitBefore(ctx, deadline); err != nil {
		return hdu.ActionResult{}, err
	}
	resp, err := fn()
	e.gate.Complete()
	return resp, err
}

func (e *Executor) Run(ctx context.Context, client Client) RunResult {
	return e.RunDry(ctx, client, false)
}

func (e *Executor) RunDry(ctx context.Context, client Client, dryRun bool) RunResult {
	res := e.runAttempt(ctx, client, dryRun, true, time.Time{}, nil)
	if !dryRun {
		e.finishRun(res)
	}
	return res
}

// RunBurst submits seats after 20:00 using a decoupled read/write state machine:
//   - Slots with a prelocked seatId submit directly through the monotonic global WriteGate
//     without hammering myBookingList or Floors() on every round.
//   - Slots without a prelocked seatId (or after falling back from an unavailable primary seat)
//     query Floors() calmly at PollInterval until available, then submit through the same WriteGate.
//   - The monotonic WriteGate is never reset on 404 or timeout.
func (e *Executor) RunBurst(ctx context.Context, client Client, timeout time.Duration) RunResult {
	deadline := e.clock.Now().Add(timeout)
	finished := make(map[string]SlotResult)
	unverified := make(map[string]int)
	var busyRounds uint32
	var busySince time.Time

	for {
		res := e.runAttempt(ctx, client, false, false, deadline, finished)
		deadlineReached := false
		for _, m := range res.Slots {
			if m.Blocked {
				res.Success = false
				res.Message = m.Message
				e.clearLocks()
				e.finishRun(res)
				return res
			}
			if m.deadlineReached {
				deadlineReached = true
			}
			if m.Success || m.Terminal {
				if _, ok := finished[m.SlotID]; !ok {
					finished[m.SlotID] = m
				}
			} else if m.Unverified {
				unverified[m.SlotID]++
				if unverified[m.SlotID] >= 3 {
					if _, ok := finished[m.SlotID]; !ok {
						term := m
						term.Terminal = true
						term.Message = m.Message + "（多次未能确认，停止重试）"
						finished[m.SlotID] = term
					}
				}
			}
		}

		pending := false
		for _, m := range res.Slots {
			if !m.Success && !m.Terminal {
				if _, done := finished[m.SlotID]; !done {
					pending = true
					break
				}
			}
		}
		if res.Success || !pending || deadlineReached || !e.clock.Now().Before(deadline) || ctx.Err() != nil {
			e.clearLocks()
			e.finishRun(res)
			return res
		}

		seatQueryBusy := false
		wrote := false
		for _, m := range res.Slots {
			if m.SeatQueryBusy {
				seatQueryBusy = true
			}
			if m.attemptedWrite {
				wrote = true
			}
		}
		if seatQueryBusy {
			busyRounds++
			if busySince.IsZero() {
				busySince = e.clock.Now()
				_ = e.store.WriteAudit("booking_seat_query_busy", map[string]any{
					"reason": "座位图不可用（404 并发保护或请求超时）",
					"at":     "first",
				})
			}
		} else if !busySince.IsZero() {
			_ = e.store.WriteAudit("booking_seat_query_recovered", map[string]any{
				"busyRounds": busyRounds,
				"busyMs":     e.clock.Now().Sub(busySince).Milliseconds(),
			})
			busySince = time.Time{}
			busyRounds = 0
		}

		// When writes occurred and the global write gate already holds an active cooldown,
		// let the next round's pacedWrite sleep the exact remaining cooldown instead of
		// stacking an extra PollInterval delay on top.
		if seatQueryBusy || !wrote || e.gate.Remaining() == 0 {
			rem := deadline.Sub(e.clock.Now())
			if rem > PollInterval {
				rem = PollInterval
			}
			e.sleepFn(ctx, rem)
		}
	}
}

func (e *Executor) finishRun(res RunResult) {
	_ = e.store.WriteAudit("booking_run_finished", map[string]any{
		"planId":  res.PlanID,
		"slots":   len(res.Slots),
		"success": res.Success,
		"message": res.Message,
	})
	if e.bus == nil {
		return
	}
	notif := &core.Notification{
		Level:     core.NotifyError,
		Title:     "预约失败",
		Body:      res.Message,
		Celebrate: false,
	}
	if res.Success {
		notif.Level = core.NotifySuccess
		notif.Title = "预约成功"
		notif.Celebrate = true
	}
	e.bus.Publish(events.TopicAppEvent, api.AppEvent{
		Kind:         api.AppEventNotification,
		Invalidate:   []api.InvalidateTarget{api.InvalidateBookings, api.InvalidateNextTarget},
		Notification: notif,
	})
}

func (e *Executor) runAttempt(
	ctx context.Context,
	client Client,
	dryRun bool,
	checkBooked bool,
	deadline time.Time,
	finished map[string]SlotResult,
) RunResult {
	plan, err := e.store.EnabledPlan()
	if err != nil || plan == nil {
		return RunResult{Message: "没有启用的预约方案", Slots: []SlotResult{}}
	}
	slots := sortedSlots(plan)
	var booked map[int64]bool
	if checkBooked {
		booked = e.bookedBeginTimes(ctx, client)
	}
	now := e.clock.Now()
	results := make([]SlotResult, 0, len(slots))

	for i := range slots {
		slot := slots[i]
		if settled, done := finished[slot.ID]; done {
			results = append(results, settled)
			continue
		}
		begin, validDay := SlotBegin(&slot, plan.Weekdays, now)
		if !validDay {
			continue
		}
		beginSec := begin.Unix()
		var res SlotResult
		if booked != nil && booked[beginSec] {
			res = SlotResult{
				SlotID:  slot.ID,
				SeatNum: slot.SeatNum,
				Success: true,
				Message: "该时段已有预约，跳过重复提交",
			}
		} else {
			preferred := e.findLock(slot.ID, beginSec)
			res = e.executeSlot(ctx, client, &slot, begin, dryRun, deadline, preferred, "", booked)
			if preferred != nil && !res.Success && !res.Terminal && !res.Unverified && !res.deadlineReached &&
				hdu.IsSeatUnavailable(hdu.LibraryError(res.Message)) {
				e.removeLock(slot.ID, beginSec)
				skip := preferred.SeatNum
				if slot.SeatNum == preferred.SeatNum && len(slot.FallbackSeats) == 0 {
					skip = ""
				}
				fallbackRes := e.executeSlot(ctx, client, &slot, begin, dryRun, deadline, nil, skip, booked)
				fallbackRes.attemptedWrite = fallbackRes.attemptedWrite || res.attemptedWrite
				res = fallbackRes
			}
		}
		if res.Success {
			e.removeLock(slot.ID, beginSec)
		}
		if !res.deadlineReached {
			_ = e.store.WriteAudit("booking_slot_finished", map[string]any{
				"planId":  plan.ID,
				"slotId":  slot.ID,
				"success": res.Success,
				"seatNum": res.SeatNum,
				"message": res.Message,
			})
		}
		results = append(results, res)
		if res.Blocked || res.deadlineReached {
			break
		}
	}

	allOK := len(results) > 0
	for _, r := range results {
		if !r.Success {
			allOK = false
			break
		}
	}

	msg := ""
	switch {
	case dryRun:
		msg = "预约预演完成，未提交预约请求"
	case allOK:
		msg = "预约任务完成"
	case len(results) == 0:
		msg = "今日不在方案的重复日期内，无需预约"
	default:
		msgs := make([]string, len(results))
		for i, r := range results {
			msgs[i] = r.Message
		}
		msg = "预约失败：" + strings.Join(msgs, "；")
	}

	return RunResult{
		PlanID:  plan.ID,
		Success: allOK,
		Message: msg,
		Slots:   results,
	}
}

func (e *Executor) executeSlot(
	ctx context.Context,
	client Client,
	slot *core.PlanSlot,
	begin time.Time,
	dryRun bool,
	deadline time.Time,
	preferred *Lock,
	skipSeat string,
	snapshot map[int64]bool,
) SlotResult {
	// Path A: We already resolved a seatId at 19:59 prelock. Submit directly through the
	// global monotonic write gate without querying Floors() on every round.
	if preferred != nil && !dryRun {
		resp, bookErr := e.pacedWrite(ctx, deadline, func() (hdu.ActionResult, error) {
			return client.BookSeat(ctx, preferred.SeatID, begin, slot.DurationHours)
		})
		if errors.Is(bookErr, hdu.ErrWriteDeadlineExceeded) {
			return SlotResult{
				SlotID:          slot.ID,
				SeatNum:         preferred.SeatNum,
				Message:         bookErr.Error(),
				deadlineReached: true,
			}
		}
		var res SlotResult
		if bookErr != nil {
			res = e.bookingFailure(ctx, client, slot, begin, preferred.SeatNum, bookErr, snapshot)
		} else {
			res = e.finalizeBooking(ctx, client, slot, begin, preferred.SeatNum, resp, snapshot)
		}
		res.attemptedWrite = true
		return res
	}

	// Path B: No prelocked seatId (or dry-run / fallback after primary unavailable).
	// Query Floors() once, filter free seats by POI.state == "0", and submit through the write gate.
	all := append([]string{slot.SeatNum}, slot.FallbackSeats...)
	candidates := make([]string, 0, len(all))
	for _, s := range all {
		if skipSeat == "" || skipSeat != s {
			candidates = append(candidates, s)
		}
	}

	floors, err := client.Floors(ctx, slot.RoomQuery, begin, slot.DurationHours)
	if err != nil {
		return SlotResult{
			SlotID:        slot.ID,
			Message:       fmt.Sprintf("房间或座位查询失败: %v", err),
			SeatQueryBusy: hdu.IsSeatQueryBlocked(err),
		}
	}

	last := SlotResult{SlotID: slot.ID, Message: "未找到可用座位"}
	attemptedWrite := false
	for _, seatNum := range candidates {
		seatID, hasID := seatIDFromFloors(floors, slot.FloorID, seatNum)
		if !hasID {
			last = SlotResult{
				SlotID:  slot.ID,
				SeatNum: seatNum,
				Message: "找不到座位 " + seatNum,
			}
			continue
		}
		if !seatIsFree(floors, slot.FloorID, seatNum) {
			last = SlotResult{
				SlotID:  slot.ID,
				SeatNum: seatNum,
				Message: fmt.Sprintf("座位 %s 已被占用", seatNum),
			}
			continue
		}
		if dryRun {
			return SlotResult{
				SlotID:  slot.ID,
				SeatNum: seatNum,
				Success: true,
				Message: "预演成功，未提交预约请求",
			}
		}

		resp, bookErr := e.pacedWrite(ctx, deadline, func() (hdu.ActionResult, error) {
			return client.BookSeat(ctx, seatID, begin, slot.DurationHours)
		})
		if errors.Is(bookErr, hdu.ErrWriteDeadlineExceeded) {
			return SlotResult{
				SlotID:          slot.ID,
				SeatNum:         seatNum,
				Message:         bookErr.Error(),
				attemptedWrite:  attemptedWrite,
				deadlineReached: true,
			}
		}
		attemptedWrite = true
		var res SlotResult
		if bookErr != nil {
			res = e.bookingFailure(ctx, client, slot, begin, seatNum, bookErr, snapshot)
		} else {
			res = e.finalizeBooking(ctx, client, slot, begin, seatNum, resp, snapshot)
		}
		res.attemptedWrite = true
		if res.Success || res.Terminal || res.Unverified {
			return res
		}
		last = res
	}
	last.attemptedWrite = attemptedWrite
	return last
}

func (e *Executor) bookingFailure(
	ctx context.Context,
	client Client,
	slot *core.PlanSlot,
	begin time.Time,
	seatNum string,
	err error,
	snapshot map[int64]bool,
) SlotResult {
	if hdu.IsBanned(err) {
		e.gate.Defer(AccountBan)
		return SlotResult{
			SlotID:   slot.ID,
			SeatNum:  seatNum,
			Terminal: true,
			Blocked:  true,
			Message:  fmt.Sprintf("账号已被馆方限流，需等待 %d 分钟：%s", int(AccountBan.Minutes()), err.Error()),
		}
	}
	if hdu.IsThrottled(err) {
		e.gate.Defer(ThrottleCooldown)
		return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: err.Error()}
	}
	if hdu.IsAuthExpired(err) {
		return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: err.Error()}
	}
	if hdu.IsRequestTimeout(err) {
		state, item := e.confirmBooking(ctx, client, begin, snapshot)
		switch state {
		case confirmFound:
			foundSeat := strings.TrimSpace(item.SeatNum.String())
			if foundSeat == "" {
				foundSeat = seatNum
			}
			return SlotResult{
				SlotID:  slot.ID,
				SeatNum: foundSeat,
				Success: true,
				Message: "预约已生效（响应超时，以预约列表为准）",
			}
		case confirmUnknown:
			return SlotResult{
				SlotID:     slot.ID,
				SeatNum:    seatNum,
				Unverified: true,
				Message:    "请求超时，且预约列表暂不可用，结果未确认",
			}
		default:
			return SlotResult{
				SlotID:     slot.ID,
				SeatNum:    seatNum,
				Unverified: true,
				Message:    "请求超时，预约列表尚未显示该预约，结果未确认",
			}
		}
	}
	return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: err.Error()}
}

func (e *Executor) finalizeBooking(
	ctx context.Context,
	client Client,
	slot *core.PlanSlot,
	begin time.Time,
	seatNum string,
	resp hdu.ActionResult,
	snapshot map[int64]bool,
) SlotResult {
	if resp.OK {
		return SlotResult{
			SlotID:  slot.ID,
			SeatNum: seatNum,
			Success: true,
			Message: "预约成功",
		}
	}
	msg := resp.Message
	libErr := hdu.LibraryError(msg)
	if hdu.IsBanned(libErr) {
		e.gate.Defer(AccountBan)
		return SlotResult{
			SlotID:   slot.ID,
			SeatNum:  seatNum,
			Terminal: true,
			Blocked:  true,
			Message:  fmt.Sprintf("账号已被馆方限流，需等待 %d 分钟：%s", int(AccountBan.Minutes()), msg),
		}
	}
	if hdu.IsThrottled(libErr) {
		e.gate.Defer(ThrottleCooldown)
		return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: msg}
	}
	if hdu.IsFlowError(libErr) || hdu.IsNotOpenYet(libErr) {
		return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: msg}
	}

	state, item := e.confirmBooking(ctx, client, begin, snapshot)
	switch state {
	case confirmFound:
		foundSeat := strings.TrimSpace(item.SeatNum.String())
		if foundSeat == "" {
			foundSeat = seatNum
		}
		return SlotResult{
			SlotID:  slot.ID,
			SeatNum: foundSeat,
			Success: true,
			Message: "预约已生效（以预约列表为准）",
		}
	case confirmUnknown:
		return SlotResult{
			SlotID:     slot.ID,
			SeatNum:    seatNum,
			Unverified: true,
			Message:    "预约结果未确认（预约列表暂不可用）：" + msg,
		}
	default:
		if hdu.IsDuplicate(libErr) {
			return SlotResult{
				SlotID:   slot.ID,
				SeatNum:  seatNum,
				Terminal: true,
				Message:  "存在时间冲突的预约，请先取消后再试：" + msg,
			}
		}
		return SlotResult{SlotID: slot.ID, SeatNum: seatNum, Message: msg}
	}
}

func (e *Executor) confirmBooking(
	ctx context.Context,
	client Client,
	begin time.Time,
	snapshot map[int64]bool,
) (confirmState, hdu.RawBooking) {
	target := begin.Unix()
	for attempt := 0; attempt < 2; attempt++ {
		items, err := client.Bookings(ctx)
		if err == nil {
			for _, item := range items {
				if int64(item.Time) == target {
					return confirmFound, item
				}
			}
			return confirmAbsent, hdu.RawBooking{}
		}
		if hdu.IsAuthExpired(err) {
			return confirmUnknown, hdu.RawBooking{}
		}
		if attempt == 0 {
			e.sleepFn(ctx, 400*time.Millisecond)
		}
	}
	if snapshot != nil && snapshot[target] {
		return confirmFound, hdu.RawBooking{Time: hdu.FlexInt64(target)}
	}
	return confirmUnknown, hdu.RawBooking{}
}

func (e *Executor) bookedBeginTimes(ctx context.Context, client Client) map[int64]bool {
	items, err := client.Bookings(ctx)
	if err != nil {
		return nil
	}
	out := make(map[int64]bool, len(items))
	for _, it := range items {
		out[int64(it.Time)] = true
	}
	return out
}

// LockOnce runs the 19:59:00 single-shot prelock for each slot of the enabled plan.
// Stops immediately on ban or throttle to protect the 20:00 cumulative write budget.
func (e *Executor) LockOnce(ctx context.Context, client Client) LockResult {
	plan, err := e.store.EnabledPlan()
	if err != nil || plan == nil {
		return LockResult{Message: "没有启用的预约方案", Locks: []Lock{}}
	}
	slots := sortedSlots(plan)
	if len(slots) == 0 {
		return LockResult{PlanID: plan.ID, Message: "方案没有预约时段", Locks: []Lock{}}
	}

	started := e.clock.Now()
	locks := make([]Lock, 0, len(slots))
	var failures []string
	attempted := 0
	terminal := false

	for i := range slots {
		slot := slots[i]
		begin, validDay := SlotBegin(&slot, plan.Weekdays, started)
		if !validDay {
			failures = append(failures, slot.SeatNum+"：今日不在重复日期内")
			continue
		}
		attempted++
		lk, reason, abort := e.prelockAttempt(ctx, client, &slot, begin)
		if reason != "" {
			failures = append(failures, slot.SeatNum+"："+reason)
		} else {
			locks = append(locks, lk)
		}
		if abort {
			terminal = true
			break
		}
	}

	success := attempted > 0 && len(failures) == 0 && !terminal
	held := 0
	for _, lk := range locks {
		if lk.Locked {
			held++
		}
	}

	msg := "今日无需预锁"
	if success {
		msg = fmt.Sprintf("座位号已就绪（%d/%d，其中锁住 %d）", len(locks), attempted, held)
	} else if len(failures) > 0 {
		msg = fmt.Sprintf("预锁 %d/%d 成功（失败不重试）：%s", len(locks), attempted, strings.Join(failures, "；"))
	}

	e.mu.Lock()
	e.lockedSeats = slices.Clone(locks)
	e.mu.Unlock()

	_ = e.store.WriteAudit("booking_prelock_finished", map[string]any{
		"planId":    plan.ID,
		"success":   success,
		"slots":     len(slots),
		"attempted": attempted,
		"elapsedMs": e.clock.Now().Sub(started).Milliseconds(),
		"locks":     len(locks),
		"held":      held,
		"terminal":  terminal,
		"message":   msg,
	})

	return LockResult{
		PlanID:   plan.ID,
		Success:  success,
		Message:  msg,
		Locks:    locks,
		Terminal: terminal,
	}
}

func (e *Executor) prelockAttempt(ctx context.Context, client Client, slot *core.PlanSlot, begin time.Time) (Lock, string, bool) {
	floors, err := client.Floors(ctx, slot.RoomQuery, begin, slot.DurationHours)
	if err != nil {
		return Lock{}, fmt.Sprintf("座位查询失败: %v", err), false
	}
	seatID, ok := seatIDFromFloors(floors, slot.FloorID, slot.SeatNum)
	if !ok {
		return Lock{}, fmt.Sprintf("座位 %s 不在座位图中", slot.SeatNum), false
	}
	if !seatIsFree(floors, slot.FloorID, slot.SeatNum) {
		return Lock{}, fmt.Sprintf("座位 %s 已被占用", slot.SeatNum), false
	}
	resp, err := e.pacedWrite(ctx, time.Time{}, func() (hdu.ActionResult, error) {
		return client.LockSeat(ctx, seatID, begin, slot.DurationHours)
	})
	if err != nil {
		if hdu.IsBanned(err) {
			e.gate.Defer(AccountBan)
			return Lock{}, fmt.Sprintf("锁座触发限流封禁，已中止后续预锁: %v", err), true
		}
		if hdu.IsThrottled(err) {
			e.gate.Defer(ThrottleCooldown)
			return Lock{}, fmt.Sprintf("锁座触发限流警告，已中止后续预锁: %v", err), true
		}
		return Lock{}, fmt.Sprintf("锁座失败: %v", err), false
	}
	if !resp.OK {
		libErr := hdu.LibraryError(resp.Message)
		if hdu.IsBanned(libErr) {
			e.gate.Defer(AccountBan)
			return Lock{}, "锁座触发限流封禁，已中止后续预锁: " + resp.Message, true
		}
		if hdu.IsThrottled(libErr) {
			e.gate.Defer(ThrottleCooldown)
			return Lock{}, "锁座触发限流警告，已中止后续预锁: " + resp.Message, true
		}
		return Lock{}, "锁座被拒: " + resp.Message, false
	}
	return Lock{
		SlotID:        slot.ID,
		SeatID:        seatID,
		SeatNum:       slot.SeatNum,
		BeginSeconds:  begin.Unix(),
		DurationHours: slot.DurationHours,
		Locked:        lockEffective(resp),
	}, "", false
}

func (e *Executor) findLock(slotID string, beginSec int64) *Lock {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := range e.lockedSeats {
		if e.lockedSeats[i].SlotID == slotID && e.lockedSeats[i].BeginSeconds == beginSec {
			lk := e.lockedSeats[i]
			return &lk
		}
	}
	return nil
}

func (e *Executor) removeLock(slotID string, beginSec int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	kept := e.lockedSeats[:0]
	for _, lk := range e.lockedSeats {
		if lk.SlotID == slotID && lk.BeginSeconds == beginSec {
			continue
		}
		kept = append(kept, lk)
	}
	e.lockedSeats = kept
}

func (e *Executor) clearLocks() {
	e.mu.Lock()
	e.lockedSeats = nil
	e.mu.Unlock()
}
