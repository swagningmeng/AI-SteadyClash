# AI-SteadyClash · Windows 桌面版

面向个人 AI 会话的 Windows x64 客户端。Go 主程序用原生 Win32 窗口和托盘，管理独立的官方 Mihomo 进程。网页控制台按需开启。无需 Electron、WebView2、模型 API Key 或付费模型请求。

![代理页，使用示例数据的原生窗口离屏预览](docs/proxies.png)

## 从 Windows 压缩包启动

1. 将整个 ZIP 解压到独立的本地目录，保留 `AI-SteadyClash.exe` 与 `mihomo.exe` 在同一目录。双击 `AI-SteadyClash.exe` 进入桌面窗口。要只启动托盘，可使用 `-tray`。
2. 在「订阅」中选择本地 YAML 文件，或粘贴 HTTPS 订阅，点击「保存并应用」。仅支持含 `proxies` 列表的 Clash YAML，最多 4 MiB、2048 个节点。纯 URI 列表或只有 `proxy-providers` 的配置不能直接导入。设置已保存时，地址留空即沿用原来源。
3. 在「设置」中修改允许地区与顺序，例如 `US, SG, JP, TW`。锁定框填 `JP` 即仅允许日本，留空为自动。客户端拒绝 HK、MO、CN、RU。可追加以逗号分隔的 exe 文件名，已包含 Antigravity.exe。
4. 等「首页」出现已锁定的国家码和节点。默认只提供 `127.0.0.1:7890` HTTP/SOCKS 混合代理。可在应用中单独指定此代理，也可主动开启「系统代理」或「安全 TUN」。两者互斥，每次启动均默认关闭。若端口冲突，请在「订阅」调整混合端口。
5. 点右上角 × 关闭窗口，仍可从托盘打开。右键托盘可换地区、换同区节点、切换接管模式或退出。再次启动程序会唤起已有实例的窗口。

### 各页面

| 页面 | 操作 |
|---|---|
| 首页 | 查看出口和锁定时间，设置地区、换同区下一条、检测当前路线、控制系统代理和 TUN |
| 代理 | 按名称、协议、地区搜索，按全部、合规、当前地区筛选。滚轮或翻页浏览，点节点卡片会先复测。蓝色选中卡表示实际锁定节点 |
| 订阅 | 选择本地文件、更新 HTTPS 订阅、改端口或设置自动刷新，0 表示关闭 |
| 连接 | 查看本机内核的连接、路由链与累计流量。侧栏上下行速率由相邻快照估算，可能遗漏瞬间结束的短连接 |
| 规则 | 查看本地生成的规则顺序和追加进程。内核保持规则模式，避免全局或直连绕过锁区 |
| 日志 | 最近 80 条应用事件，仅在内存中保留。不会将内核原始日志写到磁盘 |
| 测试 | 分别查看 OpenAI 和 Google 网关检测结果、耗时、冷却期限和检测时间 |
| 设置 | 编辑地区优先级、锁定、进程名和日常组自动测速。默认关闭日常组自动测速，普通流量使用该组的默认节点 |

代理卡片上的国家码来自 trace，UDP 标签仅表示订阅声明支持。耗时是完整业务探测的毫秒数。点击其他节点会重新验证其完整配置指纹、实际出口和双探针，只有合规且通过时才切换。在自动模式下，明确点选可以换到其他允许地区。仅调整优先级不会抢走已健康且仍合规的节点。

### 网络保护与恢复

- 冷启动和无可用节点时，AI 组选择 REJECT。AI 组为 select，独立于日常组。回环和 localhost 优先 DIRECT。TUN 使用 mixed，排除 127.0.0.0/8 和 ::1/128。DNS 使用 DoH 和 Fake-IP，豁免本地地址和域名。
- ChatGPT、OpenAI、oaistatic、Google、Google APIs 和 gstatic 的 UDP 443 在进程匹配前拒绝。Antigravity、追加进程以及 OpenAI、Claude、Gemini 等域名进入 AI 组。只有实际进入内核且能识别域名的报文才能匹配这些规则，客户端是否回退到 TCP 取决于应用。
- 系统代理仅接管当前用户默认 WinINet LAN 代理，绕过本机回环和本地主机名。已有 PAC 或机器级冲突时会拒绝接管。部分程序忽略系统代理，可在确认没有其他 TUN 或 VPN 冲突后，以管理员身份运行客户端再打开安全 TUN。
- 请用托盘「退出」正常还原代理。进程被强制结束后，如有遗留代理，可以在程序目录运行 `.\AI-SteadyClash.exe -restore-proxy`。若原来指定了 `-dir`，恢复时使用同一目录。检测到外部设置已变时保留外部改动。
- 默认状态目录为 `%LOCALAPPDATA%\AI-SteadyClash`。订阅地址和设置文件用当前 Windows 用户的 DPAPI 加密。内核需要读取明文 `runtime-config.yaml`，该文件限制为当前用户访问，含节点密钥和临时控制凭据。请勿分享状态目录。请只导入可信来源。
- `127.0.0.1:19090` 为独立控制器，`19100–19104` 为五条带认证的探测通道。网页控制台仅在选择「网页控制台」或传入 `-console` 后监听 `http://127.0.0.1:17890/`，退出客户端后停止。它检查 Host、Origin 和随机请求令牌。只在可信本机使用，其他本机进程仍可能访问回环服务。

## 调度与边界

- 启动、地区变更和故障替补时，按需使用最多五条探测通道。每个节点共享 4 秒预算，读取 ChatGPT `/cdn-cgi/trace` 的 loc，并检查 favicon 响应头，资源缺失时检查首页响应头。再对 Google Generative Language 根路径发匿名 HTTPS 请求。对 403、明显的拦截、验证挑战或无效出口码判失败。trace 和 Google 正文分别限制为 1024 和 512 字节，不含 TLS 与 HTTP 头。
- 冷启动初筛最多 20 秒，首选地区已验证出五个健康节点可提前结束。未测节点可通过代理页点选复核。空闲时仅保留本机日志订阅，活动 AI 连接才开启连接跟踪及 120 秒存活确认。桌面窗口显示时另有每秒一次本机流量快照，最小化或关闭后暂停。可见网页也会读取状态。可选订阅刷新和日常测速独立运行。
- 10 秒内两次相关错误，或有上行请求且 45 秒没有后续下行，会触发复核。并发验证当前路线和最多四个同区备选。健康节点不因延迟排名变化而切换。没有同区合格替补时阻断新 AI 连接，等待新请求或手动处理。
- 「换同区下一条」成功后将旧节点冷却 30 分钟。切换前后只清理连续无下载进展、属于旧 AI 链且 ID 仍匹配的连接。手动选择不关闭健康流。切换影响新建连接，SSE、WebSocket 和 gRPC 的重连由应用完成。固定节点无法阻止服务商轮换 NAT 出口。公网握手无法证明特定账号或产品的地区资格，切换延时也受网络影响。
- 侧栏内存为客户端工作集，独立 Mihomo 进程另计。后台启动完成或关闭窗口时会请求 Windows 回收闲置工作集，未设置定时清理。Go 内存目标和工作集回收都无法保证所有负载低于 15 MB。

## 从源码编译

在 Windows 10/11 x64 上使用 Go 1.25+ 和 PowerShell。将 [官方 Mihomo v1.19.36](https://github.com/MetaCubeX/mihomo/releases/tag/v1.19.36) 的 Windows amd64 v1 内核解压到 `dist\mihomo.exe`。

```powershell
.\build.ps1 -Core .\dist\mihomo.exe
```

脚本校验依赖、生成 PE 图标、执行 go vet 与测试，构建无控制台窗口的 `dist\AI-SteadyClash.exe` 和可选命令行工具 `dist\steadyctl.exe`。图标工具使用固定版本 `github.com/akavel/rsrc@v0.10.2`，首次构建需下载。没有内核时真实联测跳过。手动复测可执行以下命令。

```powershell
$env:MIHOMO_EXE = (Resolve-Path .\dist\mihomo.exe).Path
go test -count=1 -v ./...
# 交互式 Windows 会话中的可选托盘生命周期测试
$env:AI_STEADY_TRAY_TEST = '1'
go test -count=1 ./internal/tray
# 可选的公网双探针测试，只访问公开 HTTPS 地址
$env:AI_STEADY_PUBLIC_TEST = '1'
go test -count=1 -v ./internal/scheduler -run '^TestPublicProbeViaMihomo$'
```

`examples/local.yaml` 仅含不可用的本机示例节点，适合观察阻断行为。命令行工具 `steadyctl.exe -help` 列出校验、调度和恢复参数。默认联测使用真实内核与受控本机代理，不改系统代理，不开启真实 TUN。

### 源码导航

| 目录 | 职责 |
|---|---|
| `cmd/ai-steadyclash`、`cmd/steadyctl` | 桌面入口、托盘调度、按需网页服务与命令行入口 |
| `internal/nativeui`、`internal/tray`、`internal/webui` | Win32 原生窗口、托盘与内嵌 HTML/CSS/JS |
| `internal/desktop`、`internal/prefs` | 共享控制接口、流量快照、事件、配置校验与持久化 |
| `internal/configgen`、`internal/mihomo`、`internal/sidecar` | 订阅编译、控制器、子进程托管、探测通道、更新回滚 |
| `internal/engine`、`internal/prober`、`internal/scheduler` | 接口、双探针、锁区、异常检测和故障恢复 |
| `internal/sysproxy` | WinINet 租用与异常退出恢复 |

发行包中的第三方许可、官方内核对应源码归档位于 `third-party`。构建主程序无需将 Mihomo 链接进 Go 二进制。
