# Changelog

## [v1.9] - 2026-12-25

本版本合并了轻量工作区、可靠递归传输、SQLite/FTS5 数据索引、自动化引擎、可选隔离远程门户、完整中英文双语与本地媒体/FFmpeg 集成，并统一按两位版本号 `v1.9` 发布：

### 新增与优化
- **轻量工作区与性能**：精简侧边栏导航与可折叠高级功能，点击左上角 `v1.9` 进入「更新与关于」；启动 `bootstrap` 不等待远程网盘容量查询，大目录 120 项分页，闲置自动降频轮询。
- **可靠传输与恢复**：支持整文件夹（含空目录）递归跨盘复制/移动与整目录下载（上限 5000 项 / 64 层）、跨盘任务持久化重启恢复、本地驱动上传 SHA-256 前缀字节续传、安全无覆盖新建写入（Local/WebDAV/S3），以及传输历史定位与 Windows 目录打开。
- **SQLite/FTS5 数据管理与自动化**：持久化全文/路径索引与按需增量差异刷新、智能虚拟文件夹、可导入声明式 JSON 搜索扩展；跨盘同步、智能归档、SHA-256 查重、增量备份快照与恢复。
- **可选隔离远程门户与双语**：默认关闭的独立 TLS 远程入口（`-platform-addr` / `-platform-host`）、令牌账户与网盘级授权、设备登记、Linux 服务模式与容器部署参考；独立中英文静态界面资源（`locales/en.tsv`）。
- **本地媒体与更新检测**：视频/音乐/图片外部应用偏好（VLC、MPV、PotPlayer、qView、自定义程序），可选本地 FFmpeg 管道转码预览；GitHub Releases 与自定义 HTTPS 镜像更新检测（不自动覆盖执行）。

### 审查修复
- **两位版本号更新检测兼容**（`update_check.go`）：`versionParts()` 兼容两位（如 `v1.9`）与三位（如 `v1.9.1`）稳定版本号比较。
- **设置校验状态码与限流参数裁剪**（`api.go` / `store.go`）：非法更新镜像地址或相对可执行路径返回 HTTP `400 Bad Request` 而非 `500`，并将裁剪后的 `MaxConcurrent` / `SpeedLimitKBps` / `AutoLockMinutes` 同步到传输器与保险箱。
- **外部媒体组件检测**（`media_integration.go`）：`/api/media/status` 检测时支持读取用户在设置中为 VLC / MPV / PotPlayer / qView 填写的自定义可执行文件路径。
- **恢复 v1.8 数据安全能力**：恢复 `RedactSecrets` 脱敏并扩展到 Cookie、非 Bearer 的 Authorization 头与签名链接参数，应用于接口错误响应、传输失败记录、同步日志与启动日志；恢复 `/api/alerts`、`/api/alerts/resolve`、`/api/audit/logs`（支持搜索与 CSV / JSON 导出，CSV 防公式注入）、`/api/versions`（同步覆盖前与恢复前自动快照、恢复、删除）、`/api/recycle/policy`（保留天数、每文件版本数、显式立即清理，仅清理本地回收站）；本机修改类 API 调用自动写入审计日志，失败时生成告警。数据管理中心新增「覆盖前版本」与「告警与审计」标签页。


### 分阶段开发记录（均已包含在 v1.9 中）

#### 轻量工作区、递归传输与本地媒体

- 精简导航和性能优化，版本号、更新检测、关于页与自定义播放器。
- 递归文件夹传输、下载、持久任务恢复和本地上传字节续传。
- 增量索引及声明式扩展；VLC/qView/FFmpeg 可选集成；无 AI 功能。

#### 交互、传输与本地化

- 完成记录定位、Windows 桌面下载目录打开、稳定轮询与文件夹双击。
- 批次结果、上传安全新建、托管暂存清理与新版本上传恢复、远程抓取长度检查。
- 主要页面完整中英静态资源与系统消息，语言配置持久化。

#### 平台化核心（可选隔离远程门户）

- 隔离的可选 TLS 远程门户、令牌账户与网盘级授权、规则执行隔离。
- 设备登记、内置扩展启停、任务通知与平台事件。
- Linux 服务模式及容器部署参考。

#### 高级数据管理

- SQLite/FTS5 持久化索引、按需增量内容读取、筛选和智能虚拟文件夹。
- 数据治理统计、历史备份版本搜索、健康校验与清单导出。
- 挂载指纹隔离与内容索引显式授权。

---

## [v1.8] — 2026-12-25

- 自动化规则、预演、定时调度、持久化任务记录、异常告警。
- 跨盘递归单/双向同步、智能归档、跨盘查重、确认回收、增量备份快照及恢复。
- S3 安全写入磁盘暂存与目录分页；原有数据格式继续使用。

## [v1.7] — 2026-12-25

- 新增全网盘搜索与跨盘图片/视频媒体中心。
- 新增文件级跨盘复制与受保护的本地源跨盘移动；目标写入拒绝同名覆盖并校验 SHA-256。
- 下载断点和待处理记录跨重启保存，续传后完整性验证与安全发布。
- 总览增加 Windows/Linux CPU、内存、网卡速率监控。
- 修复 S3 搜索分页、115 搜索路径缓存串位风险、WebDAV 搜索吞掉连接错误，以及本地回收站元数据失败保护。
- 更新版本、测试和后续 v1.8 自动化设计；限制和适配见 docs/V1.7-AUDIT.md。

## [v1.6] — 2026-12-25

- 新增总览仪表盘，统一展示网盘在线状态、容量信息和传输活动。
- 网盘健康检查采用最多 4 个并发 worker，每个驱动检查设置 5 秒超时；单点故障不会阻断其他网盘结果。
- 新增 `/api/dashboard` 受认证保护的只读汇总接口，返回在线/离线数量、任务数和实时传输速率。
- 增加仪表盘刷新、空状态引导、传输中心跳转和窄屏布局。
- 保持现有驱动接口、数据格式和用户配置兼容。

## [v1.5] — 2026-12-25

### Transfer engine
- Added coordinated transfer-manager shutdown; queued and running work is canceled during application exit.
- Added context-aware concurrency-slot acquisition so shutdown cannot strand the dispatcher while waiting for capacity.
- Completed transfers are moved to history and removed from the active queue.
- Completed tasks can no longer be retried from the active-task API.
- Pause state is preserved when a queued task is picked up, and rate-limit waits periodically observe pause/cancel requests.
- Download staging files now use unique temporary names, and download-directory creation errors are returned instead of ignored.
- Transfer actions now return actionable errors for invalid state transitions.

### UI / UX
- Redesigned the transfer center with summary metrics, clearer status chips, accessible progress semantics, compact task details, and responsive task rows.
- Improved action feedback when pause/resume/cancel/retry requests fail.

### Validation
- Added regression tests for shutdown rejection and completed-task queue cleanup.
- Go runtime tests require the declared Go 1.27.3 toolchain; this environment cannot download toolchains.

---


本文件记录 CloudDeck（云匣）的版本演进。GitHub 项目首页只展示当前最新版本，历史变更统一收录在这里。

版本号采用两位编号（如 `v1.1`），不再追加末尾的 `.0`。

## [v1.4] - 2026-12-25

### 网络请求与稳定性
- **前端 API 请求生命周期（`web/app.js`）**：默认增加 60 秒请求超时；支持调用方 `AbortSignal` 取消；在成功、失败和取消路径统一清理定时器与事件监听。
- **错误响应解析**：兼容 JSON 与非 JSON 响应，截断异常响应正文，避免反向代理或服务异常返回 HTML 时丢失错误信息。
- **超时提示**：将请求超时转换为可操作的中文提示，便于用户判断网络或网盘服务状态。

### UI / UX
- **响应式布局（`web/styles.css`）**：新增 1180px、760px、520px 三档适配，调整侧栏、工具栏、文件网格、统计卡片与批量操作栏。
- **可访问性**：新增 `:focus-visible` 键盘焦点样式、禁用控件状态和 `prefers-reduced-motion` 支持。
- **视口适配**：启用 `viewport-fit=cover` 与主题色元信息。

### 兼容性原则
- 保留 v1.3 数据结构、驱动接口、加密保险箱格式与同步策略；本次不执行破坏性数据迁移。
- Go 后端源码未作未经验证的结构性重写；正式 Windows 发布仍需 CI 完成 Go vet、Go race tests、Windows 构建与安装包验证。

## [v1.3] - 2026-12-25

### 细节与界面优化
- **115 重命名缓存迁移（`drivers/open115.go`）**：重命名成功后同步迁移 `pathToID`、`pathToPick`、`pathToSHA1` 中的旧路径及其子路径，避免随后播放、下载或再次重命名命中旧路径；接口失败时不改缓存。同名前缀的兄弟目录（如 `/Movies2`）不会被误迁移。
- **海报墙片名（`tools_v11.go`）**：`ParseMediaFilename` 复用 `cleanAdBrackets`，保留 `(Director's Cut)`、`(Remastered)` 等版本括号；按年份截断时去掉残留的 `(`，例如 `Dune.Part.Two.(2024)` 显示为 `Dune Part Two`。
- **缩略图（`thumb.go` / `api.go`）**：改为双线性缩放。不透明图片编码为 JPEG（质量 82），含半透明像素时保留 PNG；缓存改为原子写入。`/api/thumb` 用 `http.DetectContentType` 返回与实际字节一致的 `image/jpeg` 或 `image/png`，不再固定写成 `image/png`。旧版已缓存的 PNG 缩略图仍可继续使用。
- **搜索框（`web/index.html` / `web/i18n.js` / `web/styles.css`）**：中文占位文字改为「搜索文件 / 后缀...」，搜索框默认宽度 210px，聚焦时扩展到 240px，避免窄窗口截断。
- **网格与侧栏（`web/styles.css`）**：网格文件名最多两行并保持卡片高度一致；侧栏导航更紧凑，给目录树留出更多可见行。
- **海报墙无封面样式（`web/v11.js` / `web/styles.css`）**：无封面时居中显示大字片名和年份，不再使用内联样式，严格 CSP（`script-src 'self'`）保持干净。

## [v1.2] - 2026-12-25

### 安全与数据可靠性修复（P0）
- **文件夹同步防误删（`sync.go`）**：`mirror` 模式下本地或远端目录扫描出现任何错误时立即中止删除阶段，杜绝网络抖动或权限异常导致的远端文件误删；远端遍历新增环路检测、深度上限（32 层）与 `ctx` 取消检查。
- **加密保险箱加固（`vault.go` / `masterkey_windows.go`）**：
  - 修复损坏或截断的 `index.enc` 返回空列表导致静默覆盖的缺陷，改为明确返回 `ErrVaultCorrupted`。
  - 取消 256 MiB 静默截断，超限文件明确返回 `413` 超限错误。
  - Windows 主密钥 `master.key` 升级为 **DPAPI（`CryptProtectData` / `CryptUnprotectData`）** 加密落盘，并平滑兼容迁移旧版明文密钥。
  - 密文块绑定 itemID **AAD** 防篡改互换，新保险箱 PBKDF2 迭代提升至 600,000 次（向后兼容旧版 200,000 次），所有随机数生成严格检查 `crypto/rand` 错误。
- **本地 API 安全边界（`api.go`）**：
  - `checkAuth` 空令牌改为 **Fail-Closed**（默认拒绝）。
  - 新增本地 `Host` 白名单（`127.0.0.1` / `localhost` / `::1`，防御 DNS Rebinding）与写操作 `Origin` / `Sec-Fetch-Site` 校验。
  - 新增严格 **CSP**（`script-src 'self'`）并完成前端内联事件处理器全量委托化改造；对 HTML / SVG / XML 等风险内联文件强制 `Content-Security-Policy: sandbox` 与 `attachment` 下载头。
- **配置持久化防覆盖（`store.go`）**：`NewStore` / `load` 不再吞掉 `state.json` 或 `vault.enc` 的读取、解析或解密错误，避免损坏时被默认空配置覆盖。
- **115 开放平台驱动完善（`drivers/open115.go`）**：补齐 `List` / `Search` / `ListTrash` 循环分页；修复搜索结果 `pathToID` / `pathToPick` 映射以便直接重命名与下载；`Hash()` 优先复用 115 返回的 `sha1` 避免全量下载；明确区分移入回收站与永久删除语义，并对不支持的上传 / 远程抓取给出清晰提示。

### 并发稳定性与体验优化（P1 / P2）
- **传输中心（`transfer.go`）**：`Retry` 增加终态校验防止并发重入；`UpdateLimits` 改用 `sync.Mutex + sync.Cond` 动态信号量；`runDownload` 校验 `f.Close()` 并在重命名失败时自动清理 `.part` 临时文件。
- **同步引擎（`sync.go`）**：`Stop()` 改用 `sync.Once + context.WithCancel + sync.WaitGroup`；任务结束仅定向更新运行状态，不再用旧快照覆盖并发修改或复活已删除任务；`keep_both` 冲突后缀加入随机串防同秒覆盖。
- **原子落盘（`store.go`）**：统一封装 `atomicWriteFile`（唯一临时文件 + 权限 + `fsync` + 原子重命名 + 失败清理），所有写入先落盘再提交内存（失败自动回滚），`SetFileTags` 深拷贝切片。
- **API 健壮性（`api.go`）**：全部写/删/导出接口严格限定 HTTP Method；`?token=` 仅限只读媒体流接口；`.m3u` 导出改用服务端绑定地址与 24 小时只读短效流令牌（不泄露主令牌）；修复空驱动列表 `[0]` 越界、上传临时文件泄漏与 multipart 清理；支持 `bytes=-N` 后缀 Range；拒绝重命名为 `.` / `..`；保险箱错误码按类型精准返回 `400/401/404/413/423/500`。
- **字幕中文编码自动转换（`tools_v11.go`）**：自动检测并转换 **GBK / GB18030 / Big5 / UTF-16 LE/BE** 字幕为 UTF-8 WebVTT。
- **效率工具与 Windows 启动器（`tools_v11.go` / `gui_windows.go`）**：`cleanAds` 保留 `(2024)` / `(1999)` 年份与 `(Director's Cut)` 等版本词；批量重命名改为逐项汇总成功与失败；海报墙子目录探测增加并发上限（4）与 30 秒短缓存；修复单实例互斥锁句柄泄漏、日志 URL 脱敏、用户独立临时目录与 `ShellExecuteW` Scheme 校验。
- **安装包优化**：`CloudDeck.iss` 升级为 `x64compatible`（消除 Inno Setup 6.7+ 架构弃用警告），README 明确当前支持范围说明。

## [v1.1] - 2026-12-25

### 修复
- **Windows 无法打开**：旧版在 WebView2 初始化失败后可能留下无窗口后台进程，并一直占用单实例锁，导致再次双击时静默退出。现改为四级回退：原生 WebView2 → Microsoft Edge 独立应用窗口 → Chrome 独立应用窗口 → 系统默认浏览器；并写入 `%LOCALAPPDATA%\CloudDeck\startup.log`，启动失败时弹出中文错误提示。单实例检查仅在确实唤醒了可见旧窗口时才退出。
- **数据目录权限拒绝**：`C:\Users\...\AppData\Roaming\CloudDeck` 被系统拒绝访问（Access is denied）时，初始化会失败。现对候选目录做真实写入探测，并按顺序回退：`%LOCALAPPDATA%\CloudDeck\Data` → 程序同级 `CloudDeck-data` → `%APPDATA%\CloudDeck` → 用户目录 `.clouddeck` → `%TEMP%\CloudDeck-data`。

### 新增
- **影视海报墙**：自动提取片名、年份、画质徽标（4K / 1080P / HDR / DV / HEVC / REMUX / 蓝光 / 中字）与集数，读取同目录海报与 `.nfo` 评分、简介。
- **外部播放器**：支持 PotPlayer、MPV、VLC、IINA、nPlayer，可复制直链并导出 `.m3u` 播放列表。
- **重复文件查重**：支持「大小 + SHA-256」与「文件名 + 大小」两种扫描，可智能勾选后移入回收站。
- **目录树与空间分析**：左侧可展开目录树，空间分析展示分类占比、大文件夹与大文件。
- **整理与导出**：空文件夹清理、子目录扁平化（先预演再执行），以及 `.m3u` / Markdown / CSV / 纯文本清单导出。
- **批量重命名**：正则捕获组、剧集模板、清理广告标签、大小写转换与实时预览。
- **空格快看与命令面板**：选中文件按 Space 预览，`Ctrl+K` 打开命令面板。
- **字幕与远程抓取**：自动挂载同目录字幕并支持时间轴微调；可将公网 HTTP/HTTPS 直链下载到当前网盘。

### 安装
- 提供 Windows 便携版 `CloudDeck-win64.exe` 与 Inno Setup 安装包 `CloudDeck-win64-setup.exe`（可选安装目录、默认创建桌面快捷方式、运行中自动退出后覆盖安装、卸载时可选择是否删除本地数据）。

## [v1.0] - 2026-12-25

- 首个 Windows 版本：接入 115 官方开放平台、WebDAV / OpenList / NAS、S3 兼容存储与本地磁盘。
- 文件管理（网格 / 列表）、云相册时间线、媒体预览、传输中心、文件夹同步、加密保险箱与回收站。
