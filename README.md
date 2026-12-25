<p align="center">
  <img src="resources/icon.png" width="96" alt="HDU Library Sniper">
</p>

<h1 align="center">HDU Library Sniper</h1>

<p align="center">
  杭州电子科技大学图书馆预约与自动签到工具。选好座位和时间，保存并启用方案，剩下的交给后台。
</p>

<p align="center">
  <a href="https://github.com/AlaIchhe/HDU-Library-Sniper/releases/latest">
    <img src="https://img.shields.io/badge/下载-Windows%20x64-2ea44f?style=for-the-badge&logo=windows&logoColor=white" alt="下载 Windows x64">
  </a>
  <a href="https://github.com/AlaIchhe/HDU-Library-Sniper/releases/latest">
    <img src="https://img.shields.io/badge/下载-macOS%20arm64%20%2F%20x64-000000?style=for-the-badge&logo=apple&logoColor=white" alt="下载 macOS arm64 / x64">
  </a>
  <a href="docs/DEPLOYMENT.md">
    <img src="https://img.shields.io/badge/部署-Linux%20%2F%20容器-2496ed?style=for-the-badge&logo=docker&logoColor=white" alt="Linux / 容器部署">
  </a>
</p>

<p align="center">
  <a href="https://github.com/AlaIchhe/HDU-Library-Sniper/releases/latest"><img src="https://img.shields.io/github/v/release/AlaIchhe/HDU-Library-Sniper?label=release&style=flat-square" alt="Release"></a>
  <a href="https://github.com/AlaIchhe/HDU-Library-Sniper/releases"><img src="https://img.shields.io/github/downloads/AlaIchhe/HDU-Library-Sniper/total?style=flat-square" alt="Downloads"></a>
  <a href="https://github.com/AlaIchhe/HDU-Library-Sniper/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/AlaIchhe/HDU-Library-Sniper/ci.yml?branch=main&label=CI&style=flat-square" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/AlaIchhe/HDU-Library-Sniper?style=flat-square" alt="License"></a>
</p>

<p align="center">
  <sub>支持 Windows、macOS（Apple Silicon / Intel）、Linux 桌面端及容器部署。macOS 版默认未公证，首次打开需要按
  <a href="docs/MACOS.md">macOS 说明</a>放行一次。</sub>
</p>

---

## 界面与演示

<a href="docs/media/hdu-sniper-demo.mp4"><img src="docs/media/hdu-sniper-demo.gif" alt="HDU Library Sniper 介绍视频（点击查看 1080p60 MP4）"></a>

<sub>整段画面由代码逐帧渲染，源文件在 <a href="scripts/promo">scripts/promo</a>。</sub>

<table>
  <tr>
    <td width="50%">
      <img src="docs/media/screenshot-plans-light.png" alt="预约方案（浅色主题）">
      <p align="center"><sub>预约方案管理（浅色主题）</sub></p>
    </td>
    <td width="50%">
      <img src="docs/media/screenshot-bookings-dark.png" alt="当前预约（深色主题）">
      <p align="center"><sub>当前预约与自动签到（深色主题）</sub></p>
    </td>
  </tr>
</table>

## 能做什么

<table>
  <tr>
    <td width="50%" valign="top">
      <strong>自动抢座</strong><br>
      每天 19:59 预锁、20:00 自动提交预约，支持主座位与多个备选座位回退。
    </td>
    <td width="50%" valign="top">
      <strong>灵活安排</strong><br>
      自由组合多个时段，选择房间、楼层、座位与重复日期，统一管理多套方案。
    </td>
  </tr>
  <tr>
    <td width="50%" valign="top">
      <strong>自动签到</strong><br>
      预约开始时自动提交签到，不必卡在截止前，也保留开始前取消的自由；没有待签到预约时后台不发任何请求。
    </td>
    <td width="50%" valign="top">
      <strong>全平台常驻与提醒</strong><br>
      支持 Windows / macOS / Linux 系统通知与图标角标、应用内自动更新；临近任务自动防休眠，休眠唤醒或断网恢复后自动自愈重算调度。
    </td>
  </tr>
</table>

## 工作原理与防风控设计

```mermaid
flowchart LR
  UI["桌面端 WebView / 容器 WebUI"] <-->|"HTTP + SSE"| Core["Go 调度器与认证引擎<br/>(SQLite + 系统钥匙串)"]
  Core -->|"19:59 预锁 / 20:00 读写解耦提交 / 自动签到"| Gate["全局单调写闸门 WriteGate<br/>(>= 10s 冷却 · 限流 25s · 封禁熔断)"]
  Gate -->|"标准移动端会话"| HDU["馆方预约系统<br/>(hdu.huitu.zhishulib.com)"]
```

本项目并非暴力并发刷接口，而是基于 **真实账号压测与 15 晚连续实战复盘** 设计的防风控状态机（详见 [**馆方限制实测（docs/HUITU-LIMITS.md）**](docs/HUITU-LIMITS.md)）：

- **读写分离限流治理**：馆方读接口仅受瞬时并发保护（高峰 `HTTP 404` 不累积封号），写接口受累积额度控制（高频写入直接封禁 10 分钟）；程序通过全局单调不可回拨的 `WriteGate` 统一约束所有写操作严格间隔 `>= 10s`。
- **预锁直投 + 备选回退**：19:59 提前解析并预锁座位 ID，20:00 高峰即使座位图接口拥堵 404，也能直接经写闸门提交预约，仅在主座不可用时温和查图切换备选座。

## 开始使用

1. 安装后打开应用，用学号和数字杭电密码（或钉钉扫码 / 微信 OpenID）登录。
2. 在“预约方案”中创建方案，选择房间、楼层、座位和时间。
3. 保存并启用方案，在“当前预约”中查看结果。

如需 24 小时免开机托管，可直接用预构建容器镜像部署（详见 [容器部署](docs/DEPLOYMENT.md)）：

```bash
docker run -d --name hdu-library-sniper --restart=always \
  -p 8000:8000 -v hdu-sniper-data:/var/lib/hdu-sniper \
  ghcr.io/alaichhe/hdu-library-sniper:latest
```

> [!NOTE]
> 可在系统托盘菜单中开关开机自启（通过 MyGo 系统集成实现）。关闭窗口会隐藏到系统托盘，后台继续运行；从托盘菜单退出才会停止任务。临近 20:00 抢座或自动签到窗口时应用会自动阻止系统休眠，但关机或合盖断网仍会导致任务无法执行，请保持电脑开机联网，或改用服务器容器部署。

> [!TIP]
> 桌面端运行日志写在 `%APPDATA%\HDU Library Sniper\logs\app.log`（macOS 为 `~/Library/Logs/HDU Library Sniper/app.log`），超过 2 MB 自动轮转为 `app.log.1`，托盘菜单「打开运行日志」可直接定位；数据与审计记录在 `%APPDATA%\HDU Library Sniper\data\sniper.db`。

> [!IMPORTANT]
> 账号凭据（学号密码或微信 openid）使用 AES-256-GCM 加密后保存在本机 SQLite，绝不降级明文、也不上传到任何第三方服务器。桌面端默认通过系统原生钥匙串（Windows Credential Manager / macOS Keychain / Linux Secret Service）托管主密钥（首次升级会自动迁移并清理旧的 `.secret.key`）；未配置钥匙串或容器/服务端部署时取自 `HDU_SNIPER_SECRET_KEY` 或数据目录下 `0600` 权限的 `.secret.key`。退出登录会清空本地会话与凭据，Cookie 失效时会用已保存的凭据在后台自动重新登录。容器/Web 部署可通过 `HDU_PANEL_PASSWORD` 启用独立的面板访问密码保护。请在可信设备上使用，并遵守学校图书馆服务规则。

## 常见问题

<details>
<summary><strong>电脑关机或合盖了还能自动抢座/签到吗？</strong></summary>

不能。桌面端临近抢座（提前 15 分钟）和签到（提前 10 分钟）时会自动阻止系统空闲休眠，但**关机、强制合盖挂起或断网**期间程序无法运行。若希望电脑关机也能稳定执行，推荐在云服务器或 NAS 上按 [部署说明](docs/DEPLOYMENT.md) 运行容器版。
</details>

<details>
<summary><strong>使用这个工具会被图书馆系统封号吗？</strong></summary>

不会高频刷写接口。核心写路径由全局单调 `WriteGate` 控制，任意两次写入严格保持 `>= 10s` 冷却，命中“请求太频繁了”自动退避至 `25s`，遇封禁提示立即熔断停手，详见 [馆方限制实测](docs/HUITU-LIMITS.md)。请勿同时运行多个抢座脚本共用同一账号，以免互相叠加写入频率。
</details>

<details>
<summary><strong>macOS / Windows 安装或打开时提示“无法验证开发者 / 已保护你的电脑”怎么办？</strong></summary>

个人开源项目未购买商业代码签名证书与 Apple Developer 会员，系统拦截属于预期行为：
- **macOS**：按 [macOS 版说明](docs/MACOS.md) 在系统设置中放行或执行 `xattr -dr com.apple.quarantine`；
- **Windows**：在 SmartScreen 弹窗中点击「更多信息」→「仍要运行」；
- 所有安装包均由 GitHub Actions 自动构建并在 Release 中附带 `SHA256SUMS`，可自行校验完整性。
</details>

<details>
<summary><strong>账号密码安全吗？会上传到外部服务器吗？</strong></summary>

应用仅在本机（或你自建的容器）运行，网络请求只直连学校数字杭电 SSO 与馆方系统（及可选的 GitHub Release 检查更新），不会向任何第三方服务器上传凭据。本地凭据经 AES-256-GCM 加密，主密钥优先由操作系统原生钥匙串托管。
</details>

---

<p align="center">
  <a href="docs/DEPLOYMENT.md">容器部署</a> ·
  <a href="docs/DEVELOPMENT.md">开发与发布</a> ·
  <a href="docs/HUITU-LIMITS.md">馆方限制实测</a> ·
  <a href="docs/MACOS.md">macOS 版说明</a> ·
  <a href="LICENSE">License</a>
</p>

<p align="center">
  <sub>星光不问赶路人，时光不负有心人。<br>愿所有努力，都不被辜负。</sub>
</p>