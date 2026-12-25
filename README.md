<div align="center">
  <img src="docs/images/icon.png" alt="CloudDeck 云匣" width="96" height="96" />
  <h1>CloudDeck（云匣）v1.8</h1>
  <p><strong>隐私优先的智能化个人云存储管理与自动化运维桌面端</strong></p>
  <p>
    接入 115 官方开放平台 API · WebDAV / OpenList · S3 / R2 / MinIO · 本地存储<br/>
    纯 Go 单二进制（零外部重依赖）· Material Design 3 深浅双色 · 严格 CSP 与数据安全基座
  </p>
  <p>
    <a href="https://github.com/lwolf4713/CloudDeck/releases/latest"><strong>下载最新版 v1.8</strong></a> ·
    <a href="CHANGELOG.md">完整版本历史</a> ·
    <a href="#使用指南">操作与使用说明</a> ·
    <a href="#联系与反馈">联系作者</a>
  </p>
</div>

---

## 当前版本亮点：v1.8（智能化管理与自动化运维）

> 历史版本（v1.0 – v1.7）的演进记录统一收录在 [CHANGELOG.md](CHANGELOG.md)。

- **总览仪表盘 & 实时系统资源监控**：一屏掌控所有网盘在线状态与容量、实时 **CPU / 内存 / 磁盘 / 网络与传输吞吐**（纯 Go 跨平台无 CGO 采集），以及备份健康与告警摘要。
- **跨网盘管理（全局搜索 / 转存 / 统一媒体中心）**：并行检索全部已挂载网盘，支持跨网盘复制与移动（**移动强制先上传并校验目标大小一致后才删源**）、智能文件分类统计与跨网盘图片/影视统一媒体库。
- **真正的自动化规则引擎**：后台事件 + 定时调度，支持「新文件上传后自动分类」「文件达到大小阈值自动转存」「定时执行」「任务/备份失败后自动重试」；每条规则均提供 **Dry-Run 预演、暂停/启用、立即执行与执行记录一键撤销回滚**。
- **跨网盘自动同步中心（含删除保护）**：支持网盘 A ↔ 网盘 B 的双向同步、单向同步与镜像同步；内置 **删除保护阈值（默认 20 个文件或 >30%）** 与扫描异常中止机制，阻止误删扩散并立即发出严重告警。
- **智能文件归档与定时校验备份**：按文件类型（图片/视频/PDF/Excel/办公文档/压缩包/音频/代码）或年月一键预演归档并支持撤销；支持每天/每周/每月定时备份并在复制后回读校验 **SHA-256 完整性**，生成结构化备份健康报告。
- **数据安全基础架构**：覆盖前自动保存**文件历史版本快照**并支持一键恢复；可自定义回收站与版本保留天数；跨网盘 SHA-256 查重删除前强制**二次确认**并安全移入回收站；所有告警与审计日志均通过 `RedactSecrets` 自动脱敏密钥凭据，支持导出 CSV / JSON。
- **115 网页插件级效率工具**：影视海报墙与 `.nfo` 解析、PotPlayer/MPV/VLC/IINA/nPlayer 一键调用、GBK/GB18030/Big5/UTF-16 字幕自动转码、目录树、空间分析、正则批量重命名与加密保险箱（Windows DPAPI 主密钥保护）。

---

## 界面实拍（v1.8）

<table>
  <tr>
    <td><img src="docs/images/v18-dashboard-light.png" alt="总览仪表盘与系统监控" /><br/><sub>总览仪表盘 · 实时 CPU/内存/磁盘/吞吐监控与安全概览（浅色）</sub></td>
    <td><img src="docs/images/v18-global-search-light.png" alt="全局跨网盘搜索" /><br/><sub>全局跨网盘并行搜索与一键转存（浅色）</sub></td>
  </tr>
  <tr>
    <td><img src="docs/images/v18-automation-rules-light.png" alt="自动化规则引擎" /><br/><sub>自动化规则引擎 · 预演 / 暂停 / 立即执行 / 一键撤销（浅色）</sub></td>
    <td><img src="docs/images/v18-backups-dark.png" alt="定时备份与 SHA-256 校验报告" /><br/><sub>定时备份与 SHA-256 完整性健康报告（深色）</sub></td>
  </tr>
  <tr>
    <td><img src="docs/images/v18-crossdup-light.png" alt="跨网盘 SHA-256 查重" /><br/><sub>跨网盘 SHA-256 精确查重与二次确认清理（浅色）</sub></td>
    <td><img src="docs/images/v18-audit-dark.png" alt="告警与脱敏审计日志" /><br/><sub>异常告警与脱敏审计运行日志中心（深色）</sub></td>
  </tr>
</table>

---

## 安装与卸载

前往 [GitHub Releases](https://github.com/lwolf4713/CloudDeck/releases/latest) 下载对应版本：

- **Windows 安装包（推荐）**：下载 `CloudDeck-win64-setup.exe`，支持自定义安装目录、默认创建桌面快捷方式，覆盖升级时会自动关闭运行中的旧实例。
- **Windows 便携版**：下载 `CloudDeck-win64.exe`，免安装双击即用（内置 WebView2 → Edge/Chrome 独立窗体 → 默认浏览器 4 级回退与 5 级可写数据目录探测）。
- **彻底卸载**：通过 Windows「设置 → 应用 → CloudDeck 云匣 → 卸载」即可干净移除程序与快捷方式；如需同时清除本地配置与历史版本快照，手动删除 `%LOCALAPPDATA%\CloudDeck` 即可。

---

## 使用指南

1. **挂载网盘**：点击左侧「我的网盘」旁的 `＋`，按需添加本地目录、WebDAV / OpenList、S3 兼容存储或 115 开放平台网盘。
2. **总览与监控**：点击左侧「总览仪表盘」实时查看各网盘在线状态、容量进度条、系统 CPU/内存/磁盘/吞吐以及备份与告警健康度。
3. **跨网盘搜索与转存**：进入「全局搜索与媒体」即可一次搜索所有网盘，或右键任意文件/文件夹选择「跨网盘复制 / 移动...」。
4. **配置自动化与备份**：进入「自动化与备份」，在四个页签中分别配置自动化规则（先点「预演」确认无误再执行）、网盘 A ↔ B 同步、智能归档与每日/每周/每月 SHA-256 校验备份。
5. **版本恢复与告警审计**：进入「版本与数据安全」一键恢复覆盖前的历史版本、调整回收站保留天数或执行跨网盘查重；在「告警与日志」中查看异常提醒并导出脱敏审计日志（CSV / JSON）。

> **已知能力边界说明**：115 开放平台直连驱动受官方分片上传权限限制，暂不支持直连上传（建议通过 OpenList WebDAV 挂载以获得完整读写能力）；S3 协议本身不提供通用桶配额接口，总览页会正常检测连通性并将容量显示为不可用。

---

## 从源码构建

```bash
# 运行全部测试（含竞态检测与前端测试）
go vet ./...
go test -race ./...
node --test tests/frontend.test.mjs

# 交叉编译 Windows 64 位桌面版（纯 Go，无需 CGO）
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -ldflags="-s -w -H windowsgui" -o CloudDeck-win64.exe .
```

---

## 联系与反馈

- **问题反馈 / 功能建议**：[GitHub Issues](https://github.com/lwolf4713/CloudDeck/issues)
- **联系邮箱**：[wolff@muse.ai](mailto:wolff@muse.ai)
- **开源协议**：[MIT License](LICENSE)
