# macOS 版（未公证发行）

[返回项目首页](../README.md) · [开发与发布](DEVELOPMENT.md)

项目默认没有 Apple Developer Program 会员（99 美元/年），所以 macOS 版走的是 **ad-hoc 签名（`-`）+ 不公证** 的发行路线。

## 用户怎么装

1. 从 Release 下载对应架构的 `.dmg`（Apple Silicon 选 `arm64.dmg`，Intel 选 `amd64.dmg`），打开后把 `HDU Library Sniper.app` 拖进「应用程序」。
2. 双击打开，如果系统提示「无法打开，因为无法验证开发者」，打开 **系统设置 → 隐私与安全性**，在「安全性」区域点 **仍要打开**。
3. 也可以在终端一次性去掉隔离属性：

```bash
xattr -dr com.apple.quarantine "/Applications/HDU Library Sniper.app"
```

## 平台集成机制

- **后端与数据库**：全程纯 Go（`CGO_ENABLED=0`），与 Windows/Linux/容器端共用同一套代码与 `modernc.org/sqlite`。
- **凭据加密**：统一使用 AES-256-GCM 加密后写入本地 SQLite；若配置了 `HDU_SNIPER_SECRET_KEY` 则优先使用环境变量，否则桌面端优先通过 `mygo.Secrets` 将主密钥托管至 macOS 钥匙串（首次升级会自动迁移并清理旧 `.secret.key`），钥匙串不可用时自动回退到应用数据目录下 `0600` 权限的 `.secret.key`（不降级明文）。
- **开机自启、系统托盘、通知与防休眠**：通过 MyGo 原生桌面能力集成；在托盘菜单可直接切换「开机自启动」，临近抢座与签到窗口时自动阻止系统休眠，支持系统通知点击唤起窗口与 Dock 图标角标提醒。
- **构建与发布**：由 [`.github/workflows/release.yml`](../.github/workflows/release.yml) 在 `macos-latest` 上通过 `bun run build -- -platform "darwin/arm64,darwin/amd64"` 分别构建 `arm64` 与 `amd64` 发行包。若配置 Apple Developer 签名与公证环境变量，可切换为正式签名发布。
