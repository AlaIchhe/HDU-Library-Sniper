# Changelog

All notable changes to this project will be documented in this file.

## [4.1.1] - 2026-12-25

### Changed
- **升级 TypeScript 至正式版 `7.1.2`**（替换 `7.1.1-rc`）并更新 `bun.lock`。

### Docs
- **全面修正文档与实现漂移**：
  - 统一 `docs/DEPLOYMENT.md`、`README.md` 与实际逻辑中的退出登录说明（退出登录会清空本地会话与已保存凭据）。
  - 同步 `README.md`、`docs/MACOS.md` 与 `docs/DEPLOYMENT.md` 的凭据密钥托管说明（桌面端默认使用系统原生钥匙串并自动迁移清理旧 `.secret.key`，容器/服务端与无钥匙串环境回退环境变量或 `.secret.key`）。
  - 修正 `docs/DEPLOYMENT.md` 中容器镜像工作流触发条件与 tag 说明（推送 `v*` 标签或手动触发构建 `linux/amd64` 镜像）。
  - 修正 `README.md` 与 `docs/MACOS.md` 中的 macOS 分架构产物说明（`arm64` / `amd64`）与全平台桌面能力表述。
- **优化 README 首页结构**：补充浅/深色静态界面截图、Mermaid 工作原理简图（突出 `docs/HUITU-LIMITS.md` 防风控设计）、一行 Docker 启动命令与常见问题 FAQ。

## [4.1.0] - 2026-12-17

### Added
- **防休眠与休眠唤醒 / 断网自愈**：
  - 临近 20:00 抢座窗口（提前 15 分钟）、正在执行抢座、或临近自动签到（提前 10 分钟）时，自动通过 `mygo.Power.KeepAwake` 阻止系统挂起（不影响熄屏），窗口结束后自动释放。
  - 监听系统休眠唤醒（`mygo.Power.OnResume`）与网络恢复在线（`mygo.Network.OnChanged`），立即重算抢座与签到定时器以消除休眠时钟漂移，并做 30 秒防抖的后台会话恢复与状态同步。
- **系统原生钥匙串托管凭据密钥**：
  - 桌面端通过 `mygo.Secrets`（macOS Keychain / Windows Credential Manager / Linux Secret Service）托管 AES-256-GCM 主密钥，升级后自动迁移已有 `.secret.key` 并清理旧明文密钥文件；无钥匙串环境自动回退到本地密钥文件，服务端/容器部署行为保持不变。
- **托盘、通知、角标与任务栏体验升级**：
  - 托盘悬停提示与右键菜单实时展示登录态与下一次预约/签到时间，并新增「立即同步预约与签到」快捷项。
  - 点击系统桌面通知（抢座结果、签到提醒、更新回滚提示等）可直接拉起并聚焦主窗口。
  - 登录失效或后台出现错误/告警通知时在 Dock/任务栏图标上显示角标，聚焦窗口或恢复登录后自动清除。
  - Windows 任务栏右键菜单（JumpList）新增「打开主窗口」与「打开运行日志」快捷任务。
- **自动更新稳健性与中文提示增强**：
  - 启用后台更新完成后主动提醒重启（`OfferRelaunch`），并将网络/超时/DNS/证书等更新错误转换为清晰的中文提示。
  - 接入新版 MyGo 启动健康确认（`ConfirmStart`）与异常更新自动回滚检测（`RolledBack`），发生回滚时写入 `app.log` 并弹通知提醒。

### Changed
- **适配 MyGo 框架最新版（`v1.0.0-beta.13`）**：
  - 通过 `go.mod` `tool` 指令锁定 `github.com/egoist/mygo/cmd/mygo` CLI，确保构建与更新清单签名（`signature2`）和运行时版本完全一致。
  - 重新生成 `src/web/mygo.ts`，并在前端 `StartupGate` 中接入可取消的 IPC 调用（`DesktopAPI.config.with({ signal })`）。
- **全面升级所有 Go 与前端依赖至最新版本**：
  - 升级 Vite 8、Vitest 5、`@vitejs/plugin-react` 6（配合 `@rolldown/plugin-babel` 启用 React Compiler）、`vite-plugin-pwa` 2、Motion 15、React 19.3、Base UI 1.9、TanStack Query/Router、Biome 2.6.11、TypeScript 7.1.1-rc 以及 `modernc.org/sqlite` 1.64 等全部依赖。

## [4.0.3] - 2026-11-29

### Fixed
- **修复发往馆方的请求头与 User-Agent 异常指纹**：
  - 将 `MobileUserAgent` 替换为标准真实的 Android Chrome 移动端 UA（`Mozilla/5.0 (Linux; Android 13; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.6778.200 Mobile Safari/537.36`），替换原先缺少 `(KHTML, like Gecko)` 和完整版本号的简写 UA。
  - 为馆方与认证请求统一补全 `Accept-Language: zh-CN,zh;q=0.9`。
  - 仅在非 `GET` 请求上附带 `Origin` 请求头，消除同源 `GET` 带 `Origin` 的非浏览器特征。
  - OpenID 登录（含重启恢复会话）全程固定使用微信小程 `OpenIDUserAgent`，避免拿到 Cookie 后立刻切换设备 UA。
- **加固创建方案时的目录查询防风控保护**：
  - `catalogFlights` 串行上游拉取增加 `1.5s` 最小间隔，避免快速切换房间类型时连续刷 `searchSeats`。
  - 去掉 `handleFloors` / `handleDurations` 中无条件调用 `ClearRoomMeta` 的冗余清理，减少重复 `GET /Seat/Index/searchSeats` 请求。
  - 目录查询命中限流/封禁时进入冷却快速失败（不再继续打馆方），并同步推迟全局 `WriteGate`。

## [4.0.2] - 2026-11-29

### Added
- **桌面端运行日志落盘**：`windowsgui` 等无控制台桌面端将运行日志同步写入系统日志目录 `app.log`（超过 2 MB 自动轮转为 `app.log.1`），托盘菜单新增「打开运行日志」快捷定位入口。

### Fixed
- **彻底修复 20:00 拥堵期可能击穿 10s 写入限流导致账号被封禁的缺陷**：
  - 删除 `RunBurst` 中 `seatQueryBusy` 时重置 `writeSlot = Now()` 的错误逻辑。此前当 19:59 预锁成功且 20:00 座位图出现 HTTP 404 / 超时时，每次 `BookSeat` 刚设好的 10s 冷却会被立即清零，退化成亚秒级连发（实测生产日志中曾出现 0.43s / 0.87s 间隔），多时段方案或命中 HTTP 200 业务失败时会直接触发馆方 10 分钟封禁。
  - 修复 19:59 预锁（`LockOnce`）多时段缺少限流熔断的问题：遇 `请求过于频繁`（封禁）或 `请求太频繁了`（限流警告）立即中止后续时段预锁，保护 20:00 写入额度。
  - 修复 `runAttempt` 在多时段中首个时段触发封禁后仍继续执行后续时段的问题。

### Changed
- **重构写入限流与 20:00 抢座状态机（不依赖馆方并发保护防封）**：
  - 新增全局单调不可回拨的写入闸门 `hdu.WriteGate`，统一管控预锁（`lockSeats`）、抢座（`bookSeats`）、自动签到（`checkIn`）及手动预约操作，任意两次写入严格保持 `>= 10s` 冷却（并在请求完成后同步推进冷却，避免慢响应后紧接连发）。
  - 收到 `请求太频繁了` 自动把全局写冷却推迟至 `25s`；收到封禁响应自动熔断并锁定全局写闸门 `10m`。
  - 拆分 20:00 抢座为「预锁直投」与「无预锁查图」双路径：
    - **已持有 19:59 预锁 `seatId`**：直接经 `WriteGate` 提交 `BookSeat`，不再在每轮先发 `myBookingList` 和 `Floors()`，大幅减少拥堵期无效请求并提升首枪速度；仅在座位明确不可用时丢锁切备选，仅在响应超时或结果不明时查预约列表核对。
    - **无预锁 `seatId`（或切换备选座）**：查一次 `Floors()` 按 `POI.state == "0"` 筛空座后走同一 `WriteGate` 提交；404/超时期间改为温和的 `2s` 轮询间隔（原 `300ms`）。
  - 20:00 调度锚点增加 `1s` 时钟偏差保护（`20:00:01` 发起首枪），减少因本机略快于馆方时钟导致首枪收到 `超出可预约座位时间范围` 而空耗写入额度。
  - 加固目录查询：后端 `catalogFlights` 对发往馆方的 `searchSeats` / `Category/list` 请求增加全局串行互斥锁，前端目录查询关闭自动重试（`retry: false`），避免配置多时段方案或切换房间类型时并发刷接口。

### Tests
- 在 `internal/booking/booking_test.go` 与 `internal/hdu/hdu_test.go` 中补齐基于可控假时钟与真实 `10s` 写入间隔的回归测试，覆盖多时段 404/限流/封禁、404 不重置写闸门、预锁直投与备选回退、单调写闸门与截止时间守卫。

## [4.0.1] - 2026-11-28

### Fixed
- 修复 Windows 桌面端（WebView2）因 `index.html` CSP `connect-src` 未放行 `http://127.0.0.1:*` 导致本地后台服务与 SSE 无法连接的问题。
- 桌面端跳过 Service Worker 注册，避免拦截本地 loopback API 与事件流。

## [4.0.0] - 2026-11-27

### Changed
- 架构全面重构：统一单时段/多时段预约方案模型（Plan + Slots）、强类型 HDU 协议层、持久化自动签到队列、统一前后端 API 契约与可选面板密码认证。
