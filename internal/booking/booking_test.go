package booking

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"hdu-library-sniper/internal/core"
	"hdu-library-sniper/internal/hdu"
	"hdu-library-sniper/internal/store"
)

type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps []time.Duration
}

func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	c.mu.Lock()
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type fakeClient struct {
	mu            sync.Mutex
	clock         core.Clock
	bookings      []hdu.RawBooking
	bookingsCalls int
	floorErrs     []error
	seatStates    map[string]string
	lockResult    string
	lockResps     []hdu.ActionResult
	lockErrs      []error
	bookResps     []hdu.ActionResult
	bookErrs      []error
	bookedSeats   []string
	bookTimes     []time.Time
	lockTimes     []time.Time
	floorsCalls   int
	bookCalls     int
	lockCalls     int
}

func (f *fakeClient) now() time.Time {
	if f.clock != nil {
		return f.clock.Now()
	}
	return time.Now()
}

func (f *fakeClient) Bookings(context.Context) ([]hdu.RawBooking, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bookingsCalls++
	return f.bookings, nil
}

func (f *fakeClient) Floors(context.Context, string, time.Time, int64) ([]hdu.FloorNode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.floorsCalls++
	if len(f.floorErrs) > 0 {
		err := f.floorErrs[0]
		f.floorErrs = f.floorErrs[1:]
		if err != nil {
			return nil, err
		}
	}
	stateFor := func(seat string) hdu.FlexString {
		if s, ok := f.seatStates[seat]; ok {
			return hdu.FlexString(s)
		}
		return "0"
	}
	return []hdu.FloorNode{
		{
			RoomName: "三楼",
			SeatMap: &struct {
				Info *hdu.FloorInfo `json:"info"`
				POIs []hdu.SeatPOI  `json:"POIs"`
			}{
				Info: &hdu.FloorInfo{ID: 3, Name: "三楼"},
				POIs: []hdu.SeatPOI{
					{ID: "seat-101", Title: "101", State: stateFor("101")},
					{ID: "seat-102", Title: "102", State: stateFor("102")},
				},
			},
		},
	}, nil
}

func (f *fakeClient) BookSeat(_ context.Context, seatID string, _ time.Time, _ int64) (hdu.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bookCalls++
	f.bookedSeats = append(f.bookedSeats, seatID)
	f.bookTimes = append(f.bookTimes, f.now())
	if len(f.bookErrs) > 0 {
		err := f.bookErrs[0]
		f.bookErrs = f.bookErrs[1:]
		if err != nil {
			return hdu.ActionResult{}, err
		}
	}
	if len(f.bookResps) > 0 {
		r := f.bookResps[0]
		f.bookResps = f.bookResps[1:]
		return r, nil
	}
	return hdu.ActionResult{OK: true, Result: "success"}, nil
}

func (f *fakeClient) LockSeat(context.Context, string, time.Time, int64) (hdu.ActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lockCalls++
	f.lockTimes = append(f.lockTimes, f.now())
	if len(f.lockErrs) > 0 {
		err := f.lockErrs[0]
		f.lockErrs = f.lockErrs[1:]
		if err != nil {
			return hdu.ActionResult{}, err
		}
	}
	if len(f.lockResps) > 0 {
		r := f.lockResps[0]
		f.lockResps = f.lockResps[1:]
		return r, nil
	}
	res := f.lockResult
	if res == "" {
		res = "fail"
	}
	return hdu.ActionResult{OK: true, Result: res}, nil
}

func (f *fakeClient) UnlockAllSeats(context.Context) (hdu.ActionResult, error) {
	return hdu.ActionResult{OK: true}, nil
}

func newBookingFixtureWithClock(t *testing.T, weekdays []int, multiSlot bool, clk *fakeClock, writeInterval time.Duration) (*store.Store, *Executor) {
	t.Helper()
	st, err := store.OpenMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	slots := []core.PlanSlot{
		{
			ID: "s1", RoomType: "自习室", RoomQuery: "q=1",
			FloorID: 3, FloorName: "三楼", SeatNum: "101", FallbackSeats: []string{"102"},
			StartHour: 8, DurationHours: 4,
		},
	}
	if multiSlot {
		slots = append(slots, core.PlanSlot{
			ID: "s2", RoomType: "自习室", RoomQuery: "q=1",
			FloorID: 3, FloorName: "三楼", SeatNum: "102",
			StartHour: 12, DurationHours: 4,
		})
	}
	if err := st.SavePlan(&core.BookingPlan{
		ID: "p1", Name: "自习室", Slots: slots, Weekdays: weekdays, Enabled: true,
		CreatedAt: "2026-01-01T00:00:00.000Z", UpdatedAt: "2026-01-01T00:00:00.000Z",
	}); err != nil {
		t.Fatal(err)
	}

	var exec *Executor
	if clk != nil {
		exec = NewExecutorWithOptions(st, nil, clk, clk.Sleep)
	} else {
		exec = NewExecutorWithOptions(st, nil, core.RealClock{}, func(context.Context, time.Duration) {})
	}
	exec.SetWriteInterval(writeInterval)
	return st, exec
}

func newBookingFixture(t *testing.T, weekdays []int, multiSlot bool) (*store.Store, *Executor) {
	return newBookingFixtureWithClock(t, weekdays, multiSlot, nil, 0)
}

func TestPrelockDirectSubmitAndFallbackOnUnavailable(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 11, 29, 19, 59, 0, 0, core.Shanghai))
	_, exec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, false, clk, WriteInterval)
	fake := &fakeClient{
		clock:      clk,
		lockResult: "fail", // mirrors real HDU server behavior on free seats
		bookResps: []hdu.ActionResult{
			{OK: false, Result: "fail", Message: "该座位无法预约"},
			{OK: true, Result: "success"},
		},
	}
	lr := exec.LockOnce(context.Background(), fake)
	if !lr.Success || len(lr.Locks) != 1 || lr.Locks[0].Locked || fake.floorsCalls != 1 {
		t.Fatalf("expected prelock seatId retained even on result=fail, got %+v floors=%d", lr, fake.floorsCalls)
	}
	// Advance to 20:00:01; Path A submits prelocked seatId directly without querying Floors(),
	// then falls back to Path B (Floors() + fallback seat) strictly obeying the 10s WriteGate.
	clk.Advance(61 * time.Second)
	res := exec.Run(context.Background(), fake)
	if !res.Success || !slices.Equal(fake.bookedSeats, []string{"seat-101", "seat-102"}) {
		t.Fatalf("expected direct prelock submit then fallback booking success, got res=%+v booked=%v", res, fake.bookedSeats)
	}
	if fake.floorsCalls != 2 {
		t.Fatalf("expected 2 Floors calls (1 prelock + 0 direct submit + 1 fallback), got %d", fake.floorsCalls)
	}
	if gap := fake.bookTimes[1].Sub(fake.bookTimes[0]); gap != WriteInterval {
		t.Fatalf("expected fallback write to wait full %v, got %v", WriteInterval, gap)
	}
}

func TestSkipsOccupiedSeatAndAlreadyBookedSlot(t *testing.T) {
	_, exec := newBookingFixture(t, []int{1, 2, 3, 4, 5, 6, 7}, false)
	fake := &fakeClient{seatStates: map[string]string{"101": "1", "102": "0"}}
	res := exec.Run(context.Background(), fake)
	if !res.Success || !slices.Equal(fake.bookedSeats, []string{"seat-102"}) {
		t.Fatalf("expected occupied seat 101 skipped and 102 booked, res=%+v booked=%v", res, fake.bookedSeats)
	}

	fakeAllBusy := &fakeClient{seatStates: map[string]string{"101": "1", "102": "3"}}
	resBusy := exec.Run(context.Background(), fakeAllBusy)
	if resBusy.Success || fakeAllBusy.bookCalls != 0 {
		t.Fatalf("expected 0 writes when all candidates occupied, res=%+v calls=%d", resBusy, fakeAllBusy.bookCalls)
	}

	slot := core.PlanSlot{RoomType: "自习室", StartHour: 8}
	begin, _ := SlotBegin(&slot, []int{1, 2, 3, 4, 5, 6, 7}, time.Now())
	fakeBooked := &fakeClient{
		bookings: []hdu.RawBooking{{Time: hdu.FlexInt64(begin.Unix())}},
	}
	resBooked := exec.Run(context.Background(), fakeBooked)
	if !resBooked.Success || fakeBooked.bookCalls != 0 || fakeBooked.floorsCalls != 0 {
		t.Fatalf("expected already-booked slot skipped cleanly, res=%+v calls=%d/%d", resBooked, fakeBooked.floorsCalls, fakeBooked.bookCalls)
	}
}

func TestLockContracts(t *testing.T) {
	_, exec := newBookingFixture(t, []int{1, 2, 3, 4, 5, 6, 7}, false)
	rejected := &fakeClient{lockResps: []hdu.ActionResult{{OK: false, Message: "参数错误"}}}
	lr := exec.LockOnce(context.Background(), rejected)
	if lr.Success || len(lr.Locks) != 0 {
		t.Fatalf("expected CODE!=ok lock rejected, got %+v", lr)
	}

	// Multi-slot prelock continues across an occupied slot.
	_, gExec := newBookingFixture(t, []int{1, 2, 3, 4, 5, 6, 7}, true)
	groupClient := &fakeClient{seatStates: map[string]string{"101": "1", "102": "0"}}
	glr := gExec.LockOnce(context.Background(), groupClient)
	if glr.Success || len(glr.Locks) != 1 || glr.Locks[0].SeatNum != "102" || groupClient.lockCalls != 1 {
		t.Fatalf("expected slot 2 locked even after slot 1 occupied, got %+v lockCalls=%d", glr, groupClient.lockCalls)
	}

	// Multi-slot prelock MUST abort immediately on ban or throttle to protect the 20:00 write bucket.
	for _, tc := range []struct {
		name         string
		msg          string
		wantCooldown time.Duration
	}{
		{name: "ban", msg: "请求过于频繁，请10分钟后再试", wantCooldown: AccountBan},
		{name: "throttle", msg: "请求太频繁了", wantCooldown: ThrottleCooldown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := newFakeClock(time.Date(2026, 11, 29, 19, 59, 0, 0, core.Shanghai))
			_, bExec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, true, clk, WriteInterval)
			bClient := &fakeClient{
				clock:     clk,
				lockResps: []hdu.ActionResult{{OK: false, Message: tc.msg}},
			}
			res := bExec.LockOnce(context.Background(), bClient)
			if res.Success || !res.Terminal || bClient.lockCalls != 1 {
				t.Fatalf("expected immediate abort on %s, got res=%+v lockCalls=%d", tc.name, res, bClient.lockCalls)
			}
			if rem := bExec.WriteGate().Remaining(); rem < tc.wantCooldown {
				t.Fatalf("expected global WriteGate cooled down >= %v, got %v", tc.wantCooldown, rem)
			}
		})
	}
}

func TestRunBurstMonotonicWriteGateThrough404AndMultiSlot(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 11, 29, 19, 59, 0, 0, core.Shanghai))
	_, exec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, true, clk, WriteInterval)

	fake := &fakeClient{
		clock: clk,
		// Simulate 20:00 peak: 404 -> early open rejection -> 404 -> throttle -> slot1 ok -> slot2 ok.
		bookErrs: []error{
			hdu.HTTPError(404),
			nil,
			hdu.HTTPError(404),
			nil,
			nil,
			nil,
		},
		bookResps: []hdu.ActionResult{
			{OK: false, Result: "fail", Message: "超出可预约座位时间范围"},
			{OK: false, Result: "fail", Message: "请求太频繁了"},
			{OK: true, Result: "success"},
			{OK: true, Result: "success"},
		},
	}

	// 19:59:00 prelock resolves both slots with 10s pacing between lockSeats writes.
	lr := exec.LockOnce(context.Background(), fake)
	if !lr.Success || len(lr.Locks) != 2 || fake.lockCalls != 2 {
		t.Fatalf("expected 2 prelocked slots, got %+v lockCalls=%d", lr, fake.lockCalls)
	}
	if gap := fake.lockTimes[1].Sub(fake.lockTimes[0]); gap < WriteInterval {
		t.Fatalf("expected prelock writes spaced >= %v, got %v", WriteInterval, gap)
	}
	prelockFloors := fake.floorsCalls

	// Advance to 20:00:01 and run burst.
	clk.Advance(51 * time.Second)
	res := exec.RunBurst(context.Background(), fake, 10*time.Minute)
	if !res.Success {
		t.Fatalf("expected multi-slot burst to succeed, got %+v", res)
	}
	if fake.floorsCalls != prelockFloors {
		t.Fatalf("Path A with prelocked seatIds must not query Floors during RunBurst: before=%d after=%d", prelockFloors, fake.floorsCalls)
	}
	if fake.bookingsCalls != 0 {
		t.Fatalf("RunBurst must not spam myBookingList on every round or on 404/not-open-yet/throttle, got %d", fake.bookingsCalls)
	}
	if len(fake.bookTimes) != 6 {
		t.Fatalf("expected 6 BookSeat attempts, got %d", len(fake.bookTimes))
	}

	// Every consecutive write MUST strictly obey >= 10s, and the gap after "请求太频繁了" (index 3 -> 4) MUST be >= 25s.
	for i := 1; i < len(fake.bookTimes); i++ {
		gap := fake.bookTimes[i].Sub(fake.bookTimes[i-1])
		if gap < WriteInterval {
			t.Fatalf("write %d -> %d violated WriteInterval: gap=%v < %v", i-1, i, gap, WriteInterval)
		}
	}
	if throttleGap := fake.bookTimes[4].Sub(fake.bookTimes[3]); throttleGap < ThrottleCooldown {
		t.Fatalf("expected throttle backoff >= %v after 请求太频繁了, got %v", ThrottleCooldown, throttleGap)
	}
}

func TestRunBurstNoPrelock404DoesNotResetWriteGate(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 11, 29, 20, 0, 1, 0, core.Shanghai))
	_, exec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, false, clk, WriteInterval)

	// Round 1: Floors ok -> BookSeat fails (not open yet), sets WriteGate to t+10s.
	// Round 2: Floors returns 404 -> sleeps PollInterval (2s), MUST NOT reset WriteGate.
	// Round 3: Floors recovers at t+2s -> BookSeat MUST wait remaining 8s so gap == 10s.
	fake := &fakeClient{
		clock:     clk,
		floorErrs: []error{nil, hdu.HTTPError(404), nil},
		bookResps: []hdu.ActionResult{
			{OK: false, Result: "fail", Message: "未到预约时间"},
			{OK: true, Result: "success"},
		},
	}

	res := exec.RunBurst(context.Background(), fake, 2*time.Minute)
	if !res.Success || len(fake.bookTimes) != 2 {
		t.Fatalf("expected eventual success with 2 writes, got res=%+v writes=%d", res, len(fake.bookTimes))
	}
	if gap := fake.bookTimes[1].Sub(fake.bookTimes[0]); gap < WriteInterval {
		t.Fatalf("404 window must never reset WriteGate: got gap=%v < %v", gap, WriteInterval)
	}
}

func TestRunBurstTerminationAndThrottle(t *testing.T) {
	// Non-matching weekday ends immediately with 0 floors / 0 bookings / 0 writes.
	targetDate := time.Now().In(core.Shanghai).AddDate(0, 0, core.BookingDayOffset)
	otherDay := (core.ISOWeekday(targetDate) % 7) + 1
	_, idleExec := newBookingFixture(t, []int{otherDay}, false)
	idleFake := &fakeClient{}
	idleRes := idleExec.RunBurst(context.Background(), idleFake, 2*time.Second)
	if idleRes.Success || idleFake.floorsCalls != 0 || idleFake.bookingsCalls != 0 || idleFake.bookCalls != 0 {
		t.Fatalf("expected immediate stop on non-actionable weekday, got %+v", idleRes)
	}

	// Account ban stops polling immediately even on multi-slot plan, and locks WriteGate for 10m.
	clkBan := newFakeClock(time.Date(2026, 11, 29, 20, 0, 1, 0, core.Shanghai))
	_, banExec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, true, clkBan, WriteInterval)
	banFake := &fakeClient{
		clock:     clkBan,
		bookResps: []hdu.ActionResult{{OK: false, Result: "fail", Message: "请求过于频繁，请10分钟后再试"}},
	}
	banRes := banExec.RunBurst(context.Background(), banFake, 2*time.Minute)
	if banRes.Success || banFake.bookCalls != 1 {
		t.Fatalf("expected immediate stop on ban before slot 2, got %+v bookCalls=%d", banRes, banFake.bookCalls)
	}
	if rem := banExec.WriteGate().Remaining(); rem < AccountBan {
		t.Fatalf("expected global WriteGate deferred >= %v on ban, got %v", AccountBan, rem)
	}

	// Duplicate booking is terminal and stops immediately.
	_, dupExec := newBookingFixture(t, []int{1, 2, 3, 4, 5, 6, 7}, false)
	dupFake := &fakeClient{bookResps: []hdu.ActionResult{{OK: false, Result: "fail", Message: "已有预约，请勿重复预约！"}}}
	dupRes := dupExec.RunBurst(context.Background(), dupFake, 2*time.Second)
	if dupRes.Success || dupFake.bookCalls != 1 {
		t.Fatalf("expected immediate stop on duplicate, got %+v bookCalls=%d", dupRes, dupFake.bookCalls)
	}

	// Throttle keeps prelocked seatId and enforces ThrottleCooldown (25s) before retrying.
	clk := newFakeClock(time.Date(2026, 11, 29, 19, 59, 0, 0, core.Shanghai))
	_, pollExec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, false, clk, WriteInterval)
	throttleFake := &fakeClient{
		clock: clk,
		bookResps: []hdu.ActionResult{
			{OK: false, Result: "fail", Message: "请求太频繁了"},
			{OK: true, Result: "success"},
		},
	}
	_ = pollExec.LockOnce(context.Background(), throttleFake)
	clk.Advance(61 * time.Second)
	tRes := pollExec.RunBurst(context.Background(), throttleFake, 2*time.Minute)
	if !tRes.Success || throttleFake.bookCalls != 2 {
		t.Fatalf("expected prelock preserved across throttle, res=%+v calls=%d", tRes, throttleFake.bookCalls)
	}
	if gap := throttleFake.bookTimes[1].Sub(throttleFake.bookTimes[0]); gap < ThrottleCooldown {
		t.Fatalf("expected throttle retry gap >= %v, got %v", ThrottleCooldown, gap)
	}
}

func TestRunBurstReadTimeoutIsNotRecoveryAndBusyRoundsPerWindow(t *testing.T) {
	clk := newFakeClock(time.Date(2026, 11, 29, 20, 0, 1, 0, core.Shanghai))
	st, exec := newBookingFixtureWithClock(t, []int{1, 2, 3, 4, 5, 6, 7}, false, clk, WriteInterval)
	fake := &fakeClient{
		clock: clk,
		floorErrs: []error{
			hdu.HTTPError(404),
			hdu.RequestTimeout(context.DeadlineExceeded),
			nil,
			hdu.HTTPError(404),
			nil,
			nil,
		},
		bookResps: []hdu.ActionResult{
			{OK: false, Result: "fail", Message: "未到预约时间"},
			{OK: false, Result: "fail", Message: "未到预约时间"},
			{OK: false, Result: "fail", Message: "未到预约时间"},
			{OK: false, Result: "fail", Message: "未到预约时间"},
			{OK: true, Result: "success"},
		},
	}

	res := exec.RunBurst(context.Background(), fake, 5*time.Minute)
	if !res.Success {
		t.Fatalf("expected eventual success, got %+v", res)
	}

	audits, err := st.ListAudit(50)
	if err != nil {
		t.Fatal(err)
	}
	var recoveredRounds []float64
	for i := len(audits) - 1; i >= 0; i-- {
		if audits[i].Event == "booking_seat_query_recovered" {
			if r, ok := audits[i].Payload["busyRounds"].(float64); ok {
				recoveredRounds = append(recoveredRounds, r)
			}
		}
	}
	if !slices.Equal(recoveredRounds, []float64{2, 1}) {
		t.Fatalf("expected per-window busyRounds [2 1] (timeout counted as busy), got %v", recoveredRounds)
	}
}
