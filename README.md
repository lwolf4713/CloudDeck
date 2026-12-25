<div align="center">

<img src="docs/images/icon.png" width="84" height="84" alt="CloudDeck Logo" />

# 云匣 · CloudDeck

**全能网盘桌面客户端 · 115 开放 API / WebDAV / OpenList / S3 / 本地**

![Version](https://img.shields.io/badge/version-v1.9-2563EB?style=flat-square)
![Platform](https://img.shields.io/badge/platform-Windows%2064--bit-0F766E?style=flat-square)
![License](https://img.shields.io/badge/license-MIT-6D56A6?style=flat-square)
![Language](https://img.shields.io/badge/UI-简体中文-C8760C?style=flat-square)

</div>

---

## v1.9：轻量工作区、可靠传输、智能索引与平台化升级

- 全新精简导航、可折叠高级功能、点击左上版本号进入更新与关于页。
- 启动不等待远程网盘容量查询，后台按需加载、空闲降频轮询，大目录分页。
- 跨盘递归传输、整目录下载、持久化跨盘队列和本地驱动上传字节续传。
- 可选自动增量索引、可导入声明式 JSON 搜索扩展（无脚本执行）。
- 保存视频、音乐和图片的默认应用；支持 VLC、MPV、PotPlayer、qView、自定义程序，内置预览兜底。
- 可选本地 FFmpeg 转码预览；无需 AI 或云端内容识别。
- GitHub Releases 更新检测、用户自定义镜像、后台自动检测；不会自动执行更新安装包。
- [详细说明与测试范围](docs/V1.9-WORKSPACE-AUDIT.md)。

## v1.9 更新重点：交互、传输与本地化

- 传输完成记录打开目标目录、定位文件和复制路径；修复文件夹双击与错误目录导航。
- 批量真实反馈、同名保护、上传暂存清理、恢复任务及远程抓取完整性检查。
- 完整英文静态界面资源与已知系统消息翻译，用户文件名不变。
- 查看 [v1.9 交互修复与验证](docs/V1.9-INTERACTION-AUDIT.md)。

## v1.9 更新重点：平台化核心

- 独立远程门户、令牌用户、网盘级授权、查看者与操作员角色，默认关闭远程监听。
- 远程索引搜索、任务摘要、预演与运行已有安全自动化规则、设备心跳。
- 内置任务通知与设备监控扩展、平台审计；支持 Linux 无界面服务模式。
- 使用方法与边界：[v1.9 平台部署与安全说明](docs/V1.9-PLATFORM-AUDIT.md)。

## v1.9 更新重点：高级数据管理

- SQLite 持久化索引、FTS5 文件名/路径与可选 UTF-8 文本检索，支持类型、容量、时间与网盘筛选。
- 智能虚拟文件夹、空间治理、备份历史版本、健康校验和恢复入口。
- 内容索引默认关闭；明确确认后才保存明文文本缓存。参见 [v1.9 说明](docs/V1.9-AUDIT.md)。

## v1.8 更新重点：智能自动化

- 自动化中心：跨盘同步、类别归档、SHA-256 查重和增量备份、预演、定时执行与异常日志。
- 同步只新增或保留冲突副本；不传播删除。备份支持内容寻址的历史快照、健康检查与无覆盖恢复。
- S3 安全新建写入使用磁盘暂存，上限 5 GiB（非分片上传）。
- 参见 [v1.8 实现与限制](docs/V1.8-AUDIT.md)。v1.7 原限制说明中的 128 MiB 已由此版本替代。

## v1.7 更新重点：跨网盘管理

- 全网盘搜索：并发查询各挂载，支持关键词、类型和网盘范围；单盘失败不影响其他盘，每盘最多显示 300 个匹配结果，底层驱动仍有扫描上限。
- 跨盘媒体中心：图片缩略图、视频卡片、媒体预览、定位到网盘目录。
- 跨盘复制/移动：现有文件多选（最多 100 项），目标网盘和目录可选，提交到传输中心。写入禁止覆盖，校验 SHA-256；跨盘移动仅支持本地源（最终进入源回收站），其他来源使用复制。
- 下载恢复：断点及待处理下载记录跨重启保存；点击重新尝试恢复，校验续传后完整内容，远端不支持 Range 时回退从头下载。
- 仪表盘系统资源：Windows/Linux CPU 与物理内存、Go 运行时内存；网络为非回环网卡统计（同时保留 CloudDeck 任务速率），磁盘见本地网盘容量。
- 详细适配范围、限制和后续架构见 [V1.7 实现与验证](docs/V1.7-AUDIT.md)。

## v1.6 保留能力

- 新增存储总览仪表盘：并发检查网盘在线状态，汇总容量、活动传输、上传/下载速度与异常任务。
- 单个网盘离线或响应超时仅显示该网盘异常，不阻塞其他网盘状态；S3 等不提供容量接口的存储会明确显示容量不可用。
- 增加仪表盘刷新、无网盘引导和传输中心快捷入口。

- 传输管理器支持应用退出时统一取消任务，避免后台传输 goroutine 遗留。
- 修复已完成任务仍留在活动队列、取消后快速重试造成旧队列项重复执行等生命周期问题。
- 限速等待阶段可及时响应暂停与取消；下载采用唯一临时文件，并拒绝覆盖已有本地文件。
- 传输中心升级为统计卡片、清晰状态、可访问进度条和窄屏适配布局。
- 保留 API 请求默认 60 秒超时、调用方取消透传和超时清理。
- 非 JSON 错误响应也会转换为可读错误信息，减少服务端代理错误时的空白报错。
- 主界面补充 1180px / 760px / 520px 响应式布局、键盘焦点可见样式与减少动态效果支持。
- 保留原有网盘驱动、数据格式、加密保险箱和同步语义；本版本不主动迁移或重写用户数据。

## 核心特性（v1.9）

| 模块 | 能力说明 |
| --- | --- |
| **多网盘接入** | 接入 115 官方开放平台（OAuth2，支持列表/搜索/回收站全量分页与 SHA-1 哈希直用）、WebDAV（OpenList / Alist / 群晖 / 绿联等 NAS）、S3 兼容对象存储（Cloudflare R2 / MinIO 等）以及本地磁盘，在同一窗口里切换与浏览。 |
| **文件管理** | 网格 / 列表 / 紧凑视图，前进、后退、上级目录，搜索、排序、新建文件夹、上传与拖拽上传；左侧提供可展开的目录树。网格文件名最多显示两行，搜索框加宽，避免长文件名和提示文字被截断。 |
| **云相册与预览** | 缩略图使用双线性缩放，不透明图片输出 JPEG、带透明通道的图片保留 PNG，`/api/thumb` 按实际格式返回 Content-Type。图片按时间线浏览；支持图片、视频、音频、PDF、Markdown、代码与 `.nfo` 预览。选中文件按 **Space** 快看，`←` / `→` 切换。 |
| **影视海报墙** | 自动识别片名、年份、`S01E01` 集数，以及 `4K` / `1080P` / `HDR` / `DV` / `HEVC` / `REMUX` / 蓝光 / 中字等画质徽标；读取同目录海报和 `.nfo` 的评分、简介。片名会保留 `(Director's Cut)`、`(Remastered)` 等版本信息；没有封面时显示居中的大字片名和年份。 |
| **外部播放器与字幕** | 一键调用 PotPlayer、MPV、VLC、IINA、nPlayer，支持复制直链与导出 `.m3u` 播放列表（独立短效只读流令牌，不暴露主鉴权令牌）；同目录 `.srt` / `.ass` / `.vtt` 字幕自动识别 **GBK / GB18030 / Big5 / UTF-16** 转 UTF-8 并微调时间轴。 |
| **查重与空间分析** | 按「大小 + SHA-256」或「文件名 + 大小」查找重复文件，智能勾选后移入回收站；空间分析展示分类占比、大文件夹与大文件。 |
| **整理与批量重命名** | 空文件夹清理、子目录扁平化（先预演再执行）；正则捕获组、剧集模板、清理广告标签与实时重命名预览。 |
| **传输、同步与保险箱** | 传输中心支持动态并发与限速；文件夹同步（mirror 模式遇扫描错误自动中止删除防误删）；本地加密保险箱（AES-256-GCM + AAD + PBKDF2 60万次 + Windows DPAPI 主密钥保护）；回收站可恢复或彻底删除。 |
| **效率入口** | `Ctrl+K` 打开命令面板；顶栏「抓取」可将公网 HTTP/HTTPS 直链下载到当前目录；可导出 `.m3u`、Markdown、CSV 或纯文本清单。 |
| **Windows 启动可靠性** | WebView2 不可用时依次回退到 Edge / Chrome 独立窗口或默认浏览器；数据目录遇权限拒绝时自动改用可写位置；诊断日志位于 `%LOCALAPPDATA%\CloudDeck\startup.log`。 |

---

## 界面预览

v1.7 测试数据实拍（全网盘搜索、总览仪表盘）：

<p align="center">
  <img src="docs/images/v17-global-search.png" width="49%" alt="全网盘搜索" />
  <img src="docs/images/v17-dashboard.png" width="49%" alt="系统资源总览" />
</p>

以下为保留的原版本界面示意：

<p align="center">
  <img src="docs/images/main-tree-light.png" width="49%" alt="文件管理与目录树" />
  <img src="docs/images/poster-wall-light.png" width="49%" alt="影视海报墙" />
</p>
<p align="center">
  <img src="docs/images/duplicates.png" width="49%" alt="重复文件查重" />
  <img src="docs/images/storage.png" width="49%" alt="空间占用分析" />
</p>
<p align="center">
  <img src="docs/images/poster-wall-dark.png" width="49%" alt="深色影视海报墙" />
  <img src="docs/images/organizer.png" width="49%" alt="整理与导出" />
</p>

---

## 下载与快速开始

前往 [**GitHub Releases**](https://github.com/lwolf4713/CloudDeck/releases) 查看已正式发布的 Windows 版本（附带 `SHA256SUMS.txt`）：

| 形式 | 文件 | 说明 |
| --- | --- | --- |
| **安装包（推荐）** | **`CloudDeck-win64-setup.exe`** | Inno Setup 图形化安装向导：可自选安装目录，默认勾选桌面快捷方式；若程序正在运行，会先退出再覆盖安装。 |
| **便携版** | **`CloudDeck-win64.exe`** | 免安装，下载后直接双击运行。无需管理员权限。 |

校验下载文件（PowerShell）：

```powershell
Get-FileHash .\CloudDeck-win64.exe -Algorithm SHA256
Get-FileHash .\CloudDeck-win64-setup.exe -Algorithm SHA256
```

将输出与 Release 中的 `SHA256SUMS.txt` 对照即可。

## 操作说明

1. **添加网盘**：打开左侧「我的网盘」旁的添加按钮，选择 **115 开放平台**、**WebDAV**、**S3** 或 **本地目录**，按提示填写授权或地址、账号信息后保存。添加成功后，点击对应网盘即可浏览文件。
2. **浏览与整理文件**：使用顶部的前进 / 后退 / 上级、搜索和排序；在网格、列表、紧凑和海报墙之间切换。左侧「目录树」可展开文件夹并跳转。右键或底部批量栏可复制、移动、重命名、删除和下载。
3. **预览与播放**：选中文件后按 **Space** 快看，用方向键切换。视频可在预览中选择外部播放器，或复制直链。同目录存在 `.srt` / `.ass` / `.vtt` 字幕时会自动挂载。
4. **查重、空间与整理**：左侧「效率工具」进入 **重复文件查重**、**空间占用分析**、**整理与导出**。清理空文件夹或扁平化子目录前会先给出预演结果；删除的重复文件进入回收站，可再恢复。
5. **批量重命名**：在文件列表中多选后打开批量重命名，可使用正则替换、剧集编号模板，并在执行前查看新旧文件名对照。
6. **命令面板与远程抓取**：按 `Ctrl+K` 搜索并执行常用操作。顶栏「抓取」粘贴公网直链，即可下载到当前目录。
7. **同步、保险箱与回收站**：在「文件夹同步」配置本地与网盘目录的同步；「加密保险箱」用于存放需要加密的文件；误删文件可在「回收站」恢复。

## Windows 安装与卸载说明

### 安装

- **便携版**：下载 `CloudDeck-win64.exe`，放到任意目录后双击运行。不需要管理员权限。
- **安装包**：运行 `CloudDeck-win64-setup.exe`。
  - 可在向导中**选择安装位置**，默认安装到当前用户目录 `%LOCALAPPDATA%\Programs\CloudDeck`，无需管理员权限。
  - **桌面快捷方式默认勾选**，安装完成后自动创建。
  - 若 CloudDeck 正在运行，安装程序会先结束该进程，再**覆盖安装**，已有配置会保留。
  - 安装结束可选择立即启动。

### 卸载

- 在「设置 → 应用 → 已安装的应用」中卸载 **CloudDeck 云匣**，或从开始菜单运行卸载项。
- 卸载会先退出正在运行的程序，并移除安装目录、开始菜单项、桌面快捷方式和开机自启动项。
- 随后会询问是否同时删除本地配置、缓存与加密保险箱数据。选择「否」（默认）会保留数据，便于以后重新安装；选择「是」会删除 `%APPDATA%\CloudDeck` 与 `%LOCALAPPDATA%\CloudDeck`。
- 便携版没有卸载程序：退出 CloudDeck 后直接删除 `CloudDeck-win64.exe` 即可。若还要清除数据，再删除上述数据目录，以及程序旁边可能生成的 `CloudDeck-data` 文件夹。

### 打不开时

若双击后没有窗口，请查看启动诊断日志：

```text
%LOCALAPPDATA%\CloudDeck\startup.log
```

把该文件内容发到 [GitHub Issues](https://github.com/lwolf4713/CloudDeck/issues) 或邮件反馈。程序在数据目录不可写时会自动尝试其他可写位置，启动失败时也会弹出错误说明。

### 从源码构建

需要 Go 1.27 或更高版本：

```bash
go vet ./...
go test -race -count=1 ./...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags="-s -w -H windowsgui" -o release/CloudDeck-win64.exe .
```

Windows 安装包使用 Inno Setup 6 编译 `packaging/windows/CloudDeck.iss`（需先生成上面的便携版）。

---

## v1.8 更新说明与支持范围

> 当前 v1.8 源码已通过 Go 1.27.3 测试，并生成 Windows amd64 便携版（交叉编译）；仍需在真实 Windows + WebView2 环境运行验证。Inno Setup 安装包需另行构建。

- **暂不支持**：115 云端离线下载、磁力链接 / BT 种子下载，以及在线字幕 / 影视信息自动刮削（海报墙与字幕基于本地/网盘同目录封面、`.nfo` 与字幕文件）。
- **115 开放平台上传限制**：当前 115 开放平台直连驱动暂不支持向 115 上传文件或远程抓取到 115（官方 OSS 分片上传需要额外申请开发者 `upload_token` 权限）；如需上传，可通过 **OpenList WebDAV** 挂载或使用 115 官方客户端。

---

## 隐私说明

- 网盘账号、令牌与配置保存在本机数据目录，不会上传到 CloudDeck 自己的服务器。本项目不包含广告或统计埋点。
- 连接 115、WebDAV、S3 时，请求直接发往你配置的服务。请只添加你信任的网盘与地址。

---

## 联系作者

- **开发者邮箱**：[WOLFF@muse.ai](mailto:WOLFF@muse.ai)
- **问题反馈与建议**：[GitHub Issues](https://github.com/lwolf4713/CloudDeck/issues)
- **开源协议**：[MIT License](LICENSE)

---

> 仅展示当前最新版本 **v1.9**；完整历史版本演进与详细变更记录请参阅 [**CHANGELOG.md**](CHANGELOG.md)。
