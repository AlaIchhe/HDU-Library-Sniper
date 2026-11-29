package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"hdu-library-sniper/internal/core"
	"hdu-library-sniper/internal/hdu"
)

const (
	qrTTL = 90 * time.Second
	// SSO 的 /api/protected/qrlogin/scan 是长轮询：没有新状态时它会把连接挂住
	// 约 30s，然后回 {"code":408,"data":"wait"}。普通 HTTP 客户端的 15s 超时
	// 会在拿到这个 "wait" 之前就把整轮打断，所以扫码轮询必须单独给足超时。
	qrScanHold           = 30 * time.Second
	qrScanHoldSlack      = 5 * time.Second
	qrScanWaitData       = "wait"
	defaultQrStreamGrace = 5 * time.Second
	defaultQrPollTick    = 1200 * time.Millisecond
)

// errQrScanRejected 表示 SSO 明确拒绝了这次扫码会话（而非暂时没有状态）。
var errQrScanRejected = errors.New("扫码会话已失效，请刷新二维码")

type qrSession struct {
	createdAt     time.Time
	lastPolledAt  time.Time
	watchers      int
	watcherLeftAt time.Time
	status        core.QrLoginStatus
	cancel        context.CancelFunc
	// flowkey 是取码那次页面加载的 CAS 流程令牌（execution）。
	// 完成扫码登录时必须原样带回，否则 CAS 认不出这是同一次流程。
	flowkey string
}

var (
	reCsrfKey   = []*regexp.Regexp{regexp.MustCompile(`Csrf-Key['"]?\s*[:=,]\s*['"]([^'"]+)['"]`)}
	reCsrfValue = []*regexp.Regexp{regexp.MustCompile(`Csrf-Value['"]?\s*[:=,]\s*['"]([^'"]+)['"]`)}
	// CAS 每次页面加载都会生成新的流程令牌，登录 POST 必须带回同一次的 execution，
	// 否则服务端认不出这是同一次登录流程，会把它原样退回登录页。
	reLoginFlowkey = []*regexp.Regexp{
		regexp.MustCompile(`id=["']login-page-flowkey["'][^>]*>([^<]+)<`),
		regexp.MustCompile(`id=["']login-page-flowkey["'][^>]*value=["']([^"']+)["']`),
		regexp.MustCompile(`name=["']execution["'][^>]*value=["']([^"']+)["']`),
	}
)

func (s *Service) ssoCSRFHeaders(ctx context.Context) (http.Header, string, string, error) {
	client := s.newHTTPClient(s.Client.Jar())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Endpoints.SSOLoginPage, nil)
	if err != nil {
		return nil, "", "", err
	}
	req.Header.Set("User-Agent", hdu.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", "", err
	}
	referer := resp.Request.URL.String()
	pageBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	// execution 与这次页面加载绑定，必须连同后面的扫码/登录请求一起带回。
	flowkey := firstMatch(string(pageBytes), reLoginFlowkey)

	reqJS, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Endpoints.SSOCsrfScript, nil)
	if err != nil {
		return nil, "", "", err
	}
	reqJS.Header.Set("User-Agent", hdu.UserAgent)
	reqJS.Header.Set("Referer", referer)
	respJS, err := client.Do(reqJS)
	if err != nil {
		return nil, "", "", err
	}
	defer respJS.Body.Close()
	jsBytes, _ := io.ReadAll(respJS.Body)
	script := string(jsBytes)

	h := http.Header{}
	h.Set("Origin", s.Endpoints.SSO)
	h.Set("Referer", referer)
	if k := firstMatch(script, reCsrfKey); k != "" {
		h.Set("Csrf-Key", k)
	}
	if v := firstMatch(script, reCsrfValue); v != "" {
		h.Set("Csrf-Value", v)
	}
	return h, referer, flowkey, nil
}

func (s *Service) CreateQrLogin(ctx context.Context) (*core.QrLoginStart, error) {
	select {
	case s.qrSem <- struct{}{}:
	default:
		return nil, errors.New("当前扫码请求过多，请稍后再试")
	}
	releaseOnErr := true
	defer func() {
		if releaseOnErr {
			<-s.qrSem
		}
	}()

	headers, _, flowkey, err := s.ssoCSRFHeaders(ctx)
	if err != nil {
		return nil, err
	}
	client := s.newHTTPClient(s.Client.Jar())
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	reqID, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Endpoints.SSO+"/api/protected/qrlogin/loginid?"+ts, nil)
	if err != nil {
		return nil, err
	}
	reqID.Header = headers.Clone()
	reqID.Header.Set("User-Agent", hdu.UserAgent)
	respID, err := client.Do(reqID)
	if err != nil {
		return nil, err
	}
	defer respID.Body.Close()
	var idBody struct {
		Data hdu.FlexString `json:"data"`
	}
	if err := json.NewDecoder(respID.Body).Decode(&idBody); err != nil {
		return nil, errors.New("获取扫码登录会话失败")
	}
	uuid := strings.TrimSpace(idBody.Data.String())
	if uuid == "" {
		return nil, errors.New("获取扫码登录 uuid 失败")
	}

	imgURL := fmt.Sprintf("%s/api/public/qrlogin/qrgen/%s/dingDingQr?t=%s", s.Endpoints.SSO, url.PathEscape(uuid), ts)
	reqImg, err := http.NewRequestWithContext(ctx, http.MethodGet, imgURL, nil)
	if err != nil {
		return nil, err
	}
	reqImg.Header.Set("User-Agent", hdu.UserAgent)
	reqImg.Header.Set("Referer", s.Endpoints.SSOLoginPage)
	respImg, err := client.Do(reqImg)
	if err != nil {
		return nil, err
	}
	defer respImg.Body.Close()
	if respImg.StatusCode >= 400 {
		return nil, fmt.Errorf("获取二维码图片失败（HTTP %d）", respImg.StatusCode)
	}
	pngBytes, err := io.ReadAll(respImg.Body)
	if err != nil {
		return nil, err
	}
	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	loopCtx, cancel := context.WithCancel(context.Background())
	now := time.Now()
	s.mu.Lock()
	s.pruneQrSessionsLocked(now)
	s.qrSessions[uuid] = &qrSession{
		createdAt:    now,
		lastPolledAt: now,
		status:       core.QrLoginStatus{Status: "pending"},
		cancel:       cancel,
		flowkey:      flowkey,
	}
	s.mu.Unlock()

	releaseOnErr = false
	s.qrWg.Add(1)
	go s.runQrScanLoop(loopCtx, cancel, uuid)

	return &core.QrLoginStart{
		UUID:       uuid,
		Image:      dataURL,
		TTLSeconds: int64(qrTTL.Seconds()),
	}, nil
}

// QrStatus returns the current snapshot of a QR login session without modifying watcher state.
func (s *Service) QrStatus(uuid string) core.QrLoginStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	qs, ok := s.qrSessions[uuid]
	if !ok {
		return core.QrLoginStatus{Status: "error", Message: "扫码会话不存在或已取消"}
	}
	return qs.status
}

func (s *Service) PollQrLogin(uuid string) core.QrLoginStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	qs, ok := s.qrSessions[uuid]
	if !ok {
		return core.QrLoginStatus{Status: "error", Message: "扫码会话不存在或已取消"}
	}
	qs.lastPolledAt = time.Now()
	return qs.status
}

// BeginQrWatch tracks an active SSE subscriber for uuid so disconnected browser tabs free the QR slot.
func (s *Service) BeginQrWatch(uuid string) func() {
	s.mu.Lock()
	if qs, ok := s.qrSessions[uuid]; ok {
		qs.watchers++
		qs.watcherLeftAt = time.Time{}
	}
	s.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			if qs, ok := s.qrSessions[uuid]; ok {
				if qs.watchers > 0 {
					qs.watchers--
				}
				if qs.watchers == 0 {
					qs.watcherLeftAt = time.Now()
				}
			}
			s.mu.Unlock()
		})
	}
}

func (s *Service) CancelQrLogin(uuid string) bool {
	s.mu.Lock()
	qs, ok := s.qrSessions[uuid]
	var notify bool
	if ok {
		notify = qs.status.Status == "pending"
		delete(s.qrSessions, uuid)
	}
	s.mu.Unlock()
	if ok {
		if qs.cancel != nil {
			qs.cancel()
		}
		if notify {
			s.notifyQr(uuid, core.QrLoginStatus{Status: "error", Message: "扫码会话已取消"})
		}
	}
	return ok
}

// pruneQrSessionsLocked 清掉已经没用的扫码会话，把并发槽位让出来。
//
// 二维码本身只有 qrTTL（90s）的生命周期，扫描循环到点就会自行结束并释放槽位；
// 但浏览器端可能已经换过好几张码（自动换码 / 手动刷新），留在 map 里的旧会话
// 会继续占着 qrSessions，并让 /api/session 之类依赖会话表的路径看不到真实状态。
// 这里用两档阈值：过了 TTL 且没有 watcher 的立即清；其余按 5 分钟兜底。
func (s *Service) pruneQrSessionsLocked(now time.Time) {
	for id, qs := range s.qrSessions {
		expired := now.Sub(qs.createdAt) > qrTTL
		stale := now.Sub(qs.createdAt) > 5*time.Minute
		if !stale && !(expired && qs.watchers == 0) {
			continue
		}
		if qs.cancel != nil {
			qs.cancel()
		}
		delete(s.qrSessions, id)
	}
}

func (s *Service) runQrScanLoop(ctx context.Context, cancel context.CancelFunc, uuid string) {
	defer func() {
		if cancel != nil {
			cancel()
		}
		<-s.qrSem
		s.qrWg.Done()
	}()
	streamGrace := s.qrStreamGrace
	if streamGrace <= 0 {
		streamGrace = defaultQrStreamGrace
	}
	pollTick := s.qrPollTick
	if pollTick <= 0 {
		pollTick = defaultQrPollTick
	}
	deadline := time.Now().Add(qrTTL)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		qs, ok := s.qrSessions[uuid]
		var abandoned bool
		var qsFlowkey string
		if ok {
			qsFlowkey = qs.flowkey
			if qs.watchers == 0 && !qs.watcherLeftAt.IsZero() && time.Since(qs.watcherLeftAt) > streamGrace {
				abandoned = true
				delete(s.qrSessions, uuid)
			}
		}
		s.mu.Unlock()
		// 会话被取消 / 清理掉时必须立即退出，把并发槽位让出来；
		// 否则它会一直占着 qrSem 跑满整个 TTL，让新码撞上 429。
		if !ok || abandoned {
			return
		}

		token, err := s.pollQrRoundForToken(ctx, uuid)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if errors.Is(err, errQrScanRejected) {
				s.setQrStatus(uuid, core.QrLoginStatus{Status: "error", Message: err.Error()})
				return
			}
			// 单轮超时/网络抖动不该让整张码作废：SSO 的长轮询本来就会挂住几十秒，
			// 一轮没拿到状态就继续挂下一轮，直到 qrTTL 到期。
			select {
			case <-ctx.Done():
				return
			case <-time.After(pollTick):
			}
			continue
		}
		if token != "" {
			if err := s.completeQrLogin(ctx, token, qsFlowkey); err != nil {
				s.noteQrFailure(err)
				s.setQrStatus(uuid, core.QrLoginStatus{Status: "error", Message: err.Error()})
			} else {
				sess := s.Status()
				s.setQrStatus(uuid, core.QrLoginStatus{Status: "success", Session: &sess})
			}
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(pollTick):
		}
	}
	s.setQrStatus(uuid, core.QrLoginStatus{Status: "expired", Message: "二维码已过期"})
}

// noteQrFailure 把扫码失败的细节留在会话状态里，便于在 /api/session 上直接看到
// 究竟是票据被拒、落点不对，还是图书馆会话没建起来。
func (s *Service) noteQrFailure(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	s.authenticated = false
	s.lastError = err.Error()
	s.mu.Unlock()
	s.notifySession()
}

func (s *Service) setQrStatus(uuid string, st core.QrLoginStatus) {
	s.mu.Lock()
	qs, ok := s.qrSessions[uuid]
	if ok {
		qs.status = st
	}
	s.mu.Unlock()
	if ok {
		s.notifyQr(uuid, st)
	}
}

func (s *Service) pollQrRoundForToken(ctx context.Context, uuid string) (string, error) {
	// 每一轮都刷新 CSRF，和 SSO 前端的做法一致；用父 ctx 做页面的取用。
	headers, _, _, err := s.ssoCSRFHeaders(ctx)
	if err != nil {
		return "", err
	}

	// 长轮询单独计时：普通客户端 15s 超时会在 SSO 回 "wait" 之前把它掐断。
	roundCtx, cancel := context.WithTimeout(ctx, qrScanHold+qrScanHoldSlack)
	defer cancel()

	client := s.newHTTPClientWithTimeout(s.Client.Jar(), qrScanHold+qrScanHoldSlack)
	ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
	scanURL := fmt.Sprintf("%s/api/protected/qrlogin/scan/%s?%s", s.Endpoints.SSO, url.PathEscape(uuid), ts)
	req, err := http.NewRequestWithContext(roundCtx, http.MethodGet, scanURL, nil)
	if err != nil {
		return "", err
	}
	req.Header = headers
	req.Header.Set("User-Agent", hdu.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusRequestTimeout {
		return "", errQrScanRejected
	}
	var body qrScanRoundBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", err
	}
	return classifyQrScanRound(body)
}

type qrScanRoundBody struct {
	Code hdu.FlexInt64  `json:"code"`
	Data hdu.FlexString `json:"data"`
}

// classifyQrScanRound 解释一轮长轮询的返回：拿到 token 就是成功，SSO 回
// "wait"（码还没被扫）或 408 表示这一轮没有新状态，需要继续挂下一轮；
// 401/403 一类才是真失败。空白 data 也按“还没结果”处理，不能当成失败。
func classifyQrScanRound(body qrScanRoundBody) (string, error) {
	data := strings.TrimSpace(body.Data.String())
	if data == qrScanWaitData {
		return "", nil
	}
	if data != "" {
		return data, nil
	}
	if code := int64(body.Code); code == http.StatusUnauthorized || code == http.StatusForbidden {
		return "", errQrScanRejected
	}
	return "", nil
}

// qrLandingRejected 判断 CAS 完成后是否真的回到了图书馆：停在 CAS 登录入口，
// 或最终落在图书馆域之外，都说明票据没被接受。真实环境里 SSO 与图书馆不同域，
// 但测试常常共用一个 host，所以只以图书馆域为准。
func qrLandingRejected(finalURL string, ep Endpoints) bool {
	if strings.Contains(finalURL, hdu.LoginEntry) {
		return true
	}
	landing, err := url.Parse(finalURL)
	if err != nil {
		return true
	}
	lib, err := url.Parse(ep.Library)
	if err != nil {
		return true
	}
	return !strings.EqualFold(landing.Host, lib.Host)
}

// validateAfterQr 在 CAS 回跳图书馆后做几次短重试：图书馆侧建立会话有一小段
// 延迟，一次失败就判定登录失败会误伤刚扫码成功的用户。
func (s *Service) validateAfterQr(ctx context.Context) bool {
	delays := []time.Duration{0, 250 * time.Millisecond, 600 * time.Millisecond, 1200 * time.Millisecond}
	for _, d := range delays {
		if d > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
			}
		}
		if s.Client.ValidateOnce(ctx) {
			return true
		}
	}
	return false
}

// redactURL 只保留 scheme+host+path，避免把 ticket/查询串写进日志或界面。
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "无效地址"
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func (s *Service) completeQrLogin(ctx context.Context, token, flowkey string) error {
	s.loginGate.Lock()
	defer s.loginGate.Unlock()

	// CAS 的扫码确认表单（浏览器里实测）有五个字段，缺一个都会被退回登录页：
	//   _eventId=submit
	//   type=dingDingQr          <- 声明这是扫码流程
	//   execution=<flowkey>      <- 取码那次页面加载的流程令牌，每次加载都不同
	//   geolocation=
	//   username=<scan 返回的 data>
	// 之前只提交了 username，CAS 认不出是扫码确认，于是原样退回 /login。
	form := url.Values{}
	form.Set("_eventId", "submit")
	form.Set("type", "dingDingQr")
	form.Set("geolocation", "")
	form.Set("username", token)
	if flowkey != "" {
		form.Set("execution", flowkey)
	}
	client := s.newHTTPClient(s.Client.Jar())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Endpoints.SSOLoginPage, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", hdu.UserAgent)
	req.Header.Set("Accept-Language", hdu.AcceptLanguage)
	req.Header.Set("Origin", s.Endpoints.SSO)
	req.Header.Set("Referer", s.Endpoints.SSOLoginPage)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("提交扫码票据失败: %w", err)
	}
	finalURL := resp.Request.URL.String()
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	// CAS 完成后必须真的回到图书馆域：停在 SSO 或停在 CAS 入口都说明票据没被接受。
	// 这里给出可诊断的原因，而不是笼统的“会话校验失败”。
	if qrLandingRejected(finalURL, s.Endpoints) {
		return fmt.Errorf("扫码票据未被接受（CAS 最终停在 %s）", redactURL(finalURL))
	}

	s.Client.SetUserAgent(hdu.MobileUserAgent)
	// CAS 回跳后图书馆侧建会话有一小段延迟，给几次短重试再判定失败。
	if !s.validateAfterQr(ctx) {
		return errors.New("扫码登录成功但图书馆会话校验失败")
	}
	s.mu.Lock()
	s.authenticated = true
	s.refreshing = false
	s.lastError = ""
	s.creds = &Credentials{}
	s.mu.Unlock()
	if err := s.persistSession(); err != nil {
		return err
	}
	s.notifySession()
	return nil
}
