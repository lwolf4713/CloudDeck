(() => {
  "use strict";

  const CD = () => window.__CD;
  const subTabs = {
    global: "search",
    automation: "rules",
    versions: "history",
    alerts: "alerts",
  };

  function driveOptionsHtml(selectedId, includeAll) {
    const { state, esc } = CD();
    let html = includeAll ? '<option value="">全部网盘</option>' : "";
    for (const d of state.drives || []) {
      const sel = d.id === selectedId ? " selected" : "";
      html += '<option value="' + esc(d.id) + '"' + sel + '>' + esc(d.name) + " (" + esc(d.type) + ")</option>";
    }
    return html;
  }

  function driveNameById(id) {
    const { state } = CD();
    const d = (state.drives || []).find(x => x.id === id);
    return d ? d.name : (id || "--");
  }

  function setBarWidth(el, pct) {
    if (!el) return;
    const clamped = Math.max(0, Math.min(100, Number(pct) || 0));
    el.style.width = clamped.toFixed(1) + "%";
  }

  function renderTabs(container, items, activeKey, onSelect) {
    const { esc } = CD();
    const nav = document.createElement("div");
    nav.className = "v18-tabs";
    nav.innerHTML = items.map(it =>
      '<button class="v18-tab' + (it.key === activeKey ? " active" : "") + '" data-tab="' + esc(it.key) + '">' + esc(it.label) + "</button>"
    ).join("");
    nav.querySelectorAll(".v18-tab").forEach(btn => {
      btn.addEventListener("click", () => onSelect(btn.dataset.tab));
    });
    container.appendChild(nav);
  }

  // ---------- 1. Overview Dashboard Enhancement (System Monitor + v1.8 Safety Pills) ----------
  async function enhanceDashboard(ws) {
    if (!ws || !CD()) return;
    const { api, esc, fmtBytes, state } = CD();
    let host = ws.querySelector("#v18-dashboard-extra");
    if (!host) {
      host = document.createElement("section");
      host.id = "v18-dashboard-extra";
      host.className = "v18-dash-section";
      const kpi = ws.querySelector(".dashboard-kpis");
      if (kpi && kpi.parentElement) {
        kpi.insertAdjacentElement("afterend", host);
      } else {
        ws.appendChild(host);
      }
    }

    const sum = state.dashboard?.summary || {};
    const healthLabel = { healthy: "健康", warning: "有警告", failed: "异常", none: "暂无记录" }[sum.backupHealth || "none"] || "暂无记录";
    const healthCls = sum.backupHealth === "failed" ? "pill-critical" : (sum.backupHealth === "warning" ? "pill-warning" : "pill-ok");
    const alertCls = (sum.criticalAlerts || 0) > 0 ? "pill-critical" : ((sum.unresolvedAlerts || 0) > 0 ? "pill-warning" : "pill-ok");

    host.innerHTML =
      '<div class="v18-section-head">' +
        '<div><h3>系统资源监控 &amp; 自动化运维状态</h3><p class="v18-sub">实时 CPU / 内存 / 磁盘 / 吞吐监控与数据安全概览</p></div>' +
        '<div class="v18-head-actions">' +
          '<button class="btn btn-sm btn-tonal" id="v18-go-auto">自动化中心</button>' +
          '<button class="btn btn-sm btn-tonal" id="v18-go-alerts">告警与日志</button>' +
          '<button class="btn btn-sm btn-primary" id="v18-sysmon-refresh">刷新监控</button>' +
        '</div>' +
      '</div>' +
      '<div class="v18-pills-row">' +
        '<span class="v18-pill ' + alertCls + '">未处理告警: ' + esc(sum.unresolvedAlerts ?? 0) + ' (严重 ' + esc(sum.criticalAlerts ?? 0) + ')</span>' +
        '<span class="v18-pill ' + healthCls + '">备份健康: ' + esc(healthLabel) + ' (' + esc(sum.backupPlans ?? 0) + ' 个计划)</span>' +
        '<span class="v18-pill pill-neutral">自动化规则: ' + esc(sum.automationRules ?? 0) + ' 条</span>' +
        '<span class="v18-pill pill-neutral">历史版本快照: ' + esc(sum.versionSnapshots ?? 0) + ' 份</span>' +
      '</div>' +
      '<div class="sysmon-grid" id="v18-sysmon-grid"><div class="v18-muted">正在采集系统监控指标...</div></div>';

    host.querySelector("#v18-go-auto")?.addEventListener("click", () => switchToView("automation"));
    host.querySelector("#v18-go-alerts")?.addEventListener("click", () => switchToView("alerts"));
    host.querySelector("#v18-sysmon-refresh")?.addEventListener("click", () => loadSysmon(host));
    await loadSysmon(host);
    updateAlertBadge(sum.unresolvedAlerts || 0);
  }

  async function loadSysmon(host) {
    const { api, esc, fmtBytes } = CD();
    const grid = host.querySelector("#v18-sysmon-grid");
    if (!grid) return;
    try {
      const m = await api("/api/system/metrics");
      grid.innerHTML =
        '<div class="sysmon-card"><div class="sysmon-top"><span>CPU 使用率</span><strong>' + esc((m.cpuPercent || 0).toFixed(1)) + '%</strong></div><div class="sysmon-bar"><div class="sysmon-fill" id="sm-cpu"></div></div><div class="sysmon-meta">' + esc(m.os + "/" + m.arch) + ' · 协程 ' + esc(m.goroutines) + '</div></div>' +
        '<div class="sysmon-card"><div class="sysmon-top"><span>内存占用</span><strong>' + esc((m.memPercent || 0).toFixed(1)) + '%</strong></div><div class="sysmon-bar"><div class="sysmon-fill" id="sm-mem"></div></div><div class="sysmon-meta">' + esc(fmtBytes(m.memUsedBytes)) + ' / ' + esc(fmtBytes(m.memTotalBytes)) + '</div></div>' +
        '<div class="sysmon-card"><div class="sysmon-top"><span>数据磁盘</span><strong>' + esc((m.diskPercent || 0).toFixed(1)) + '%</strong></div><div class="sysmon-bar"><div class="sysmon-fill" id="sm-disk"></div></div><div class="sysmon-meta">' + esc(fmtBytes(m.diskUsedBytes)) + ' / ' + esc(fmtBytes(m.diskTotalBytes)) + '</div></div>' +
        '<div class="sysmon-card"><div class="sysmon-top"><span>网络与传输吞吐</span><strong>↓ ' + esc(fmtBytes(m.netRxBps)) + '/s</strong></div><div class="sysmon-meta">↑ ' + esc(fmtBytes(m.netTxBps)) + '/s · Go堆 ' + esc(fmtBytes(m.goAllocBytes)) + '</div><div class="sysmon-meta">运行时间 ' + esc(Math.floor((m.uptimeSec || 0) / 60)) + ' 分钟</div></div>';
      setBarWidth(grid.querySelector("#sm-cpu"), m.cpuPercent);
      setBarWidth(grid.querySelector("#sm-mem"), m.memPercent);
      setBarWidth(grid.querySelector("#sm-disk"), m.diskPercent);
    } catch (err) {
      grid.innerHTML = '<div class="v18-muted">监控获取失败: ' + esc(err.message) + "</div>";
    }
  }

  function updateAlertBadge(count) {
    const badge = document.getElementById("alert-badge");
    if (!badge) return;
    if (count > 0) {
      badge.textContent = String(count);
      badge.classList.remove("hidden");
    } else {
      badge.classList.add("hidden");
    }
  }

  function switchToView(view) {
    const btn = document.querySelector('.nav-item[data-view="' + view + '"]');
    if (btn) btn.click();
  }

  // ---------- 2. Cross-Drive Copy / Move Modal ----------
  function openCrossTransferModal(srcDriveId, paths, defaultMode) {
    const { state, api, esc, openModal, closeModal, toast, pollTransfers } = CD();
    const otherDrives = (state.drives || []).filter(d => d.id !== srcDriveId);
    const dstOptions = (otherDrives.length ? otherDrives : state.drives || [])
      .map(d => '<option value="' + esc(d.id) + '">' + esc(d.name) + " (" + esc(d.type) + ")</option>").join("");

    openModal({
      title: "跨网盘复制 / 移动 (" + paths.length + " 项)",
      body:
        '<div class="form-field"><label>操作模式</label>' +
          '<select id="ct-mode"><option value="copy"' + (defaultMode !== "move" ? " selected" : "") + '>跨网盘复制（保留源文件）</option><option value="move"' + (defaultMode === "move" ? " selected" : "") + '>跨网盘移动（目标校验通过后才删源）</option></select>' +
        '</div>' +
        '<div class="form-field"><label>目标网盘</label><select id="ct-dst-drive">' + dstOptions + "</select></div>" +
        '<div class="form-field"><label>目标目录路径</label><input id="ct-dst-dir" value="/" placeholder="/Transfer" /></div>' +
        '<div class="form-field"><label>同名冲突策略</label>' +
          '<select id="ct-conflict"><option value="rename">自动重命名保留双方</option><option value="skip">跳过已存在文件</option><option value="overwrite">覆盖（覆盖前自动保存历史版本快照）</option></select>' +
        '</div>' +
        '<p class="v18-safety-note">🛡️ 数据安全保护：跨网盘移动会在目标上传并校验文件大小一致后才删除源文件；如选择覆盖，将自动创建历史版本快照。</p>',
      footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="ct-submit">加入传输队列</button>',
    });
    document.getElementById("ct-submit")?.addEventListener("click", async () => {
      try {
        const res = await api("/api/files/cross-transfer", {
          method: "POST",
          json: {
            srcDriveId,
            dstDriveId: document.getElementById("ct-dst-drive").value,
            dstDir: document.getElementById("ct-dst-dir").value.trim() || "/",
            mode: document.getElementById("ct-mode").value,
            conflictRule: document.getElementById("ct-conflict").value,
            paths,
          },
        });
        closeModal();
        toast("已加入 " + (res.count || paths.length) + " 个跨网盘传输任务", "success");
        pollTransfers();
      } catch (err) {
        toast(err.message, "error");
      }
    });
  }

  // ---------- 3. Global Search, Smart Categories & Unified Media Center ----------
  async function renderGlobalView(ws) {
    ws.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "v18-page";
    ws.appendChild(wrap);

    const head = document.createElement("div");
    head.className = "v18-section-head";
    head.innerHTML = '<div><h2>全局搜索与统一媒体中心</h2><p class="v18-sub">一次并行搜索全部已挂载网盘，按智能分类或统一相册/影视库浏览与跨网盘转存</p></div>';
    wrap.appendChild(head);

    renderTabs(wrap, [
      { key: "search", label: "🔍 全局跨网盘搜索" },
      { key: "categories", label: "🗂️ 智能文件分类" },
      { key: "media", label: "🎬 统一媒体中心" },
    ], subTabs.global, (k) => { subTabs.global = k; renderGlobalView(ws); });

    const body = document.createElement("div");
    body.className = "v18-panel";
    wrap.appendChild(body);

    if (subTabs.global === "search") await renderGlobalSearchTab(body);
    else if (subTabs.global === "categories") await renderCategoriesTab(body);
    else await renderUnifiedMediaTab(body);
  }

  async function renderGlobalSearchTab(body) {
    const { api, esc, fmtBytes, fmtDate } = CD();
    body.innerHTML =
      '<div class="v18-toolbar">' +
        '<input id="gs-q" class="v18-input grow" placeholder="输入关键词搜索所有网盘（留空可按分类浏览全部）..." />' +
        '<select id="gs-cat" class="select-pill">' +
          '<option value="all">全部分类</option><option value="image">图片</option><option value="video">视频</option><option value="audio">音频</option><option value="doc">文档</option><option value="archive">压缩包</option><option value="code">代码与配置</option>' +
        '</select>' +
        '<select id="gs-drive" class="select-pill">' + driveOptionsHtml("", true) + "</select>" +
        '<button class="btn btn-primary" id="gs-run">搜索全部网盘</button>' +
      '</div>' +
      '<div id="gs-results" class="v18-results"></div>';

    const runSearch = async () => {
      const q = document.getElementById("gs-q").value.trim();
      const cat = document.getElementById("gs-cat").value;
      const drv = document.getElementById("gs-drive").value;
      const out = document.getElementById("gs-results");
      out.innerHTML = '<div class="v18-muted">正在并行检索网盘...</div>';
      try {
        const params = new URLSearchParams({ q, category: cat });
        if (drv) params.set("driveIds", drv);
        const res = await api("/api/search/global?" + params.toString());
        const items = res.items || [];
        if (!items.length) {
          out.innerHTML = '<div class="v18-empty">未找到匹配文件</div>';
          return;
        }
        out.innerHTML =
          '<div class="v18-summary-line">共找到 <strong>' + esc(res.total) + '</strong> 条跨网盘结果</div>' +
          '<table class="v18-table"><thead><tr><th>文件名</th><th>所属网盘</th><th>分类</th><th>大小</th><th>修改时间</th><th>操作</th></tr></thead><tbody>' +
          items.map((it, idx) =>
            '<tr><td><div class="v18-cell-main">' + esc(it.name) + '</div><div class="v18-cell-sub">' + esc(it.path) + '</div></td>' +
            '<td><span class="v18-pill pill-neutral">' + esc(it.driveName) + '</span></td>' +
            '<td>' + esc(it.category) + '</td>' +
            '<td>' + esc(fmtBytes(it.size)) + '</td>' +
            '<td>' + esc(fmtDate(it.modTime)) + '</td>' +
            '<td><button class="btn btn-sm btn-tonal gs-xfer" data-idx="' + idx + '">跨网盘转存</button></td></tr>'
          ).join("") + "</tbody></table>";
        out.querySelectorAll(".gs-xfer").forEach(btn => {
          btn.addEventListener("click", () => {
            const it = items[Number(btn.dataset.idx)];
            if (it) openCrossTransferModal(it.driveId, [it.path], "copy");
          });
        });
      } catch (err) {
        out.innerHTML = '<div class="v18-empty">搜索失败: ' + esc(err.message) + "</div>";
      }
    };
    body.querySelector("#gs-run")?.addEventListener("click", runSearch);
    body.querySelector("#gs-q")?.addEventListener("keydown", e => { if (e.key === "Enter") runSearch(); });
    await runSearch();
  }

  async function renderCategoriesTab(body) {
    const { api, esc, fmtBytes } = CD();
    body.innerHTML = '<div class="v18-muted">正在汇总跨网盘智能分类...</div>';
    try {
      const res = await api("/api/categories/summary");
      const cats = res.categories || [];
      body.innerHTML =
        '<div class="v18-summary-line">已扫描 <strong>' + esc(res.totalFiles) + '</strong> 个文件，总容量 <strong>' + esc(fmtBytes(res.totalBytes)) + '</strong></div>' +
        '<div class="v18-grid">' +
        cats.map(c =>
          '<div class="v18-card">' +
            '<div class="v18-card-top"><h4>' + esc(c.label) + '</h4><span class="v18-pill pill-neutral">' + esc(c.count) + ' 个</span></div>' +
            '<div class="v18-metric">' + esc(fmtBytes(c.bytes)) + '</div>' +
            '<div class="v18-sample-list">' + (c.samples || []).slice(0, 3).map(s => '<div class="v18-cell-sub">[' + esc(s.driveName) + '] ' + esc(s.name) + '</div>').join("") + '</div>' +
          '</div>'
        ).join("") + "</div>";
    } catch (err) {
      body.innerHTML = '<div class="v18-empty">加载失败: ' + esc(err.message) + "</div>";
    }
  }

  async function renderUnifiedMediaTab(body) {
    const { api, esc, fmtBytes, thumbURL } = CD();
    body.innerHTML = '<div class="v18-muted">正在聚合全网盘图片与视频...</div>';
    try {
      const res = await api("/api/media/all?type=all");
      const photos = res.photos || [];
      const videos = res.videos || [];
      body.innerHTML =
        '<div class="v18-summary-line">跨网盘图片 <strong>' + esc(res.totalPhotos) + '</strong> 张 · 视频 <strong>' + esc(res.totalVideos) + '</strong> 部</div>' +
        '<h4 class="v18-subhead">🎬 跨网盘影视库</h4>' +
        (videos.length
          ? '<div class="v18-grid">' + videos.slice(0, 24).map(v =>
              '<div class="v18-card"><div class="v18-card-top"><strong>' + esc(v.media?.title || v.name) + '</strong><span class="v18-pill pill-neutral">' + esc(v.driveName) + '</span></div>' +
              '<div class="v18-cell-sub">' + esc(v.path) + ' · ' + esc(fmtBytes(v.size)) + '</div>' +
              '<div class="v18-pills-row">' + ((v.media?.badges || []).map(b => '<span class="v18-pill pill-ok">' + esc(b) + '</span>').join("")) + '</div></div>'
            ).join("") + "</div>"
          : '<div class="v18-muted">暂无视频文件</div>') +
        '<h4 class="v18-subhead">🖼️ 跨网盘图片墙</h4>' +
        (photos.length
          ? '<div class="v18-photo-grid">' + photos.slice(0, 30).map(p =>
              '<div class="v18-photo-tile"><img src="' + esc(thumbURL(p.driveId, p.path)) + '" alt="' + esc(p.name) + '" loading="lazy" /><div class="v18-photo-cap">' + esc(p.driveName) + ": " + esc(p.name) + "</div></div>"
            ).join("") + "</div>"
          : '<div class="v18-muted">暂无图片文件</div>');
    } catch (err) {
      body.innerHTML = '<div class="v18-empty">加载媒体中心失败: ' + esc(err.message) + "</div>";
    }
  }

  // ---------- 4. Automation Center (Rules | Cross-Sync | Smart Organize | Backups) ----------
  async function renderAutomationView(ws) {
    ws.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "v18-page";
    ws.appendChild(wrap);

    const head = document.createElement("div");
    head.className = "v18-section-head";
    head.innerHTML = '<div><h2>自动化与运维中心 (v1.8)</h2><p class="v18-sub">配置一次规则即可长期自动整理、跨网盘同步与定时校验备份，所有操作均支持预演、暂停与撤销</p></div>';
    wrap.appendChild(head);

    renderTabs(wrap, [
      { key: "rules", label: "⚡ 自动化规则引擎" },
      { key: "sync", label: "🔄 跨网盘自动同步" },
      { key: "organize", label: "✨ 智能文件归档" },
      { key: "backup", label: "🛡️ 定时备份与健康报告" },
    ], subTabs.automation, (k) => { subTabs.automation = k; renderAutomationView(ws); });

    const body = document.createElement("div");
    body.className = "v18-panel";
    wrap.appendChild(body);

    if (subTabs.automation === "rules") await renderAutomationRulesTab(body);
    else if (subTabs.automation === "sync") await renderCrossSyncTab(body);
    else if (subTabs.automation === "organize") await renderSmartOrganizeTab(body);
    else await renderBackupsTab(body);
  }

  async function renderAutomationRulesTab(body) {
    const { api, esc, fmtDate, toast, openModal, closeModal } = CD();
    const data = await api("/api/automation/rules");
    const rules = data.rules || [];
    const runs = data.runs || [];

    body.innerHTML =
      '<div class="v18-toolbar"><button class="btn btn-primary" id="ar-new">＋ 新建自动化规则</button></div>' +
      '<div class="v18-grid" id="ar-list">' +
      (rules.length ? rules.map(r =>
        '<div class="v18-card">' +
          '<div class="v18-card-top"><h4>' + esc(r.name) + '</h4><span class="v18-pill ' + (r.enabled ? "pill-ok" : "pill-neutral") + '">' + (r.enabled ? "运行中" : "已暂停") + '</span></div>' +
          '<div class="v18-cell-sub">触发: ' + esc(r.triggerType) + ' → 动作: ' + esc(r.actionType) + '</div>' +
          '<div class="v18-cell-sub">源: ' + esc(driveNameById(r.triggerDriveId)) + ':' + esc(r.triggerPath || "/") + ' → 目标: ' + esc(driveNameById(r.targetDriveId)) + ':' + esc(r.targetPath || "/") + '</div>' +
          '<div class="v18-cell-sub">上次结果: ' + esc(r.lastSummary || "尚未执行") + '</div>' +
          '<div class="v18-card-actions">' +
            '<button class="btn btn-sm btn-tonal ar-preview" data-id="' + esc(r.id) + '">预演</button>' +
            '<button class="btn btn-sm btn-primary ar-run" data-id="' + esc(r.id) + '">立即执行</button>' +
            '<button class="btn btn-sm btn-tonal ar-toggle" data-id="' + esc(r.id) + '" data-en="' + (r.enabled ? "0" : "1") + '">' + (r.enabled ? "暂停" : "启用") + '</button>' +
            '<button class="btn btn-sm btn-danger ar-del" data-id="' + esc(r.id) + '">删除</button>' +
          '</div>' +
        '</div>'
      ).join("") : '<div class="v18-empty">暂无自动化规则，点击左上角「新建自动化规则」开始配置</div>') +
      '</div>' +
      '<h4 class="v18-subhead">最近执行记录（支持一键撤销回滚）</h4>' +
      (runs.length ? '<table class="v18-table"><thead><tr><th>时间</th><th>规则</th><th>触发方式</th><th>状态</th><th>摘要</th><th>操作</th></tr></thead><tbody>' +
        runs.slice(0, 15).map(run =>
          '<tr><td>' + esc(fmtDate(run.startedAt)) + '</td><td>' + esc(run.ruleName) + '</td><td>' + esc(run.trigger) + '</td>' +
          '<td><span class="v18-pill ' + (run.status === "ok" ? "pill-ok" : "pill-warning") + '">' + esc(run.status) + '</span></td>' +
          '<td>' + esc(run.summary) + '</td>' +
          '<td>' + (run.undone ? '<span class="v18-muted">已撤销</span>' : '<button class="btn btn-sm btn-tonal ar-undo" data-id="' + esc(run.id) + '">撤销回滚</button>') + '</td></tr>'
        ).join("") + '</tbody></table>' : '<div class="v18-muted">暂无执行记录</div>');

    body.querySelector("#ar-new")?.addEventListener("click", () => {
      openModal({
        title: "新建自动化规则",
        body:
          '<div class="form-field"><label>规则名称</label><input id="nr-name" placeholder="例如：上传后自动按类型归档" /></div>' +
          '<div class="form-field"><label>触发条件</label><select id="nr-trig"><option value="on_upload">新文件上传后自动触发</option><option value="on_size_threshold">文件达到指定大小阈值</option><option value="schedule">定时触发</option><option value="on_failure">任务/备份失败后自动重试</option></select></div>' +
          '<div class="form-field"><label>执行动作</label><select id="nr-act"><option value="auto_classify">智能分类归档</option><option value="cross_copy">跨网盘复制转存</option><option value="cross_move">跨网盘移动转存</option><option value="run_backup">执行定时备份</option><option value="retry_failed">重试失败任务</option></select></div>' +
          '<div class="form-field"><label>监听源网盘</label><select id="nr-sdrv">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>监听目录</label><input id="nr-spath" value="/" /></div>' +
          '<div class="form-field"><label>目标网盘</label><select id="nr-tdrv">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>目标目录</label><input id="nr-tpath" value="/AutoArchive" /></div>' +
          '<div class="form-field"><label>大小阈值 (MB，仅大小触发生效)</label><input id="nr-mb" type="number" value="50" /></div>' +
          '<div class="form-field"><label>定时间隔 (分钟，仅定时触发生效)</label><input id="nr-iv" type="number" value="60" /></div>',
        footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="nr-save">保存规则</button>',
      });
      document.getElementById("nr-save")?.addEventListener("click", async () => {
        try {
          await api("/api/automation/rules", {
            method: "POST",
            json: {
              name: document.getElementById("nr-name").value.trim(),
              enabled: true,
              triggerType: document.getElementById("nr-trig").value,
              actionType: document.getElementById("nr-act").value,
              triggerDriveId: document.getElementById("nr-sdrv").value,
              triggerPath: document.getElementById("nr-spath").value.trim() || "/",
              targetDriveId: document.getElementById("nr-tdrv").value,
              targetPath: document.getElementById("nr-tpath").value.trim() || "/AutoArchive",
              sizeThresholdMB: Number(document.getElementById("nr-mb").value) || 0,
              scheduleIntervalMin: Number(document.getElementById("nr-iv").value) || 60,
            },
          });
          closeModal();
          toast("自动化规则已保存", "success");
          renderAutomationRulesTab(body);
        } catch (err) { toast(err.message, "error"); }
      });
    });

    body.querySelectorAll(".ar-preview").forEach(btn => btn.addEventListener("click", async () => {
      try {
        const res = await api("/api/automation/rules/" + encodeURIComponent(btn.dataset.id) + "/preview", { method: "POST" });
        openModal({
          title: "规则预演结果（零改动）",
          body: '<p>' + esc(res.summary) + '</p>' +
            '<div class="v18-log-box">' + ((res.actions || []).map(a => esc((a.srcPath || a.detail) + " → " + (a.dstPath || a.status))).join("<br/>") || "当前无匹配文件") + '</div>',
          footer: '<button class="btn btn-primary" data-close-modal="1">知道了</button>',
        });
      } catch (err) { toast(err.message, "error"); }
    }));
    body.querySelectorAll(".ar-run").forEach(btn => btn.addEventListener("click", async () => {
      try {
        const res = await api("/api/automation/rules/" + encodeURIComponent(btn.dataset.id) + "/run", { method: "POST" });
        toast(res.summary || "执行完成", "success");
        renderAutomationRulesTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
    body.querySelectorAll(".ar-toggle").forEach(btn => btn.addEventListener("click", async () => {
      try {
        await api("/api/automation/rules/" + encodeURIComponent(btn.dataset.id) + "/toggle", { method: "POST", json: { enabled: btn.dataset.en === "1" } });
        renderAutomationRulesTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
    body.querySelectorAll(".ar-del").forEach(btn => btn.addEventListener("click", async () => {
      await api("/api/automation/rules/" + encodeURIComponent(btn.dataset.id), { method: "DELETE" });
      toast("规则已删除", "success");
      renderAutomationRulesTab(body);
    }));
    body.querySelectorAll(".ar-undo").forEach(btn => btn.addEventListener("click", async () => {
      try {
        await api("/api/automation/runs/" + encodeURIComponent(btn.dataset.id) + "/undo", { method: "POST" });
        toast("已撤销回滚该次自动化操作", "success");
        renderAutomationRulesTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
  }

  async function renderCrossSyncTab(body) {
    const { api, esc, toast, openModal, closeModal } = CD();
    const res = await api("/api/sync/tasks");
    const tasks = res.tasks || [];

    body.innerHTML =
      '<div class="v18-toolbar"><button class="btn btn-primary" id="cs-new">＋ 新建跨网盘自动同步任务</button></div>' +
      '<p class="v18-safety-note">🛡️ 删除保护已启用：单次同步计划删除超过阈值（默认 20 个文件或 >30%）将自动拦截并向告警中心发出严重提醒。</p>' +
      '<div class="v18-grid">' +
      (tasks.length ? tasks.map(t =>
        '<div class="v18-card">' +
          '<div class="v18-card-top"><h4>' + esc(t.name) + '</h4><span class="v18-pill pill-neutral">' + esc(t.mode) + '</span></div>' +
          '<div class="v18-cell-sub">源: ' + esc(t.sourceDriveId ? (driveNameById(t.sourceDriveId) + ":" + (t.sourceDir || "/")) : t.localDir) + '</div>' +
          '<div class="v18-cell-sub">目标: ' + esc(driveNameById(t.driveId) + ":" + (t.remoteDir || "/")) + '</div>' +
          '<div class="v18-cell-sub">冲突: ' + esc(t.conflictRule || "keep_newer") + ' · 间隔: ' + esc(t.intervalMinutes || 0) + ' 分钟</div>' +
          '<div class="v18-cell-sub">上次状态: ' + esc(t.lastSummary || "未执行") + '</div>' +
          '<div class="v18-card-actions">' +
            '<button class="btn btn-sm btn-tonal cs-dry" data-id="' + esc(t.id) + '">预演</button>' +
            '<button class="btn btn-sm btn-primary cs-run" data-id="' + esc(t.id) + '">立即同步</button>' +
            '<button class="btn btn-sm btn-danger cs-del" data-id="' + esc(t.id) + '">删除</button>' +
          '</div>' +
        '</div>'
      ).join("") : '<div class="v18-empty">暂无同步任务，点击上方新建网盘 A ↔ 网盘 B 自动同步</div>') + "</div>";

    body.querySelector("#cs-new")?.addEventListener("click", () => {
      openModal({
        title: "新建跨网盘同步任务",
        body:
          '<div class="form-field"><label>任务名称</label><input id="cs-name" placeholder="例如：工作文档双向同步" /></div>' +
          '<div class="form-field"><label>网盘 A (源)</label><select id="cs-drva">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>网盘 A 目录</label><input id="cs-dira" value="/" /></div>' +
          '<div class="form-field"><label>网盘 B (目标)</label><select id="cs-drvb">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>网盘 B 目录</label><input id="cs-dirb" value="/SyncTarget" /></div>' +
          '<div class="form-field"><label>同步模式</label><select id="cs-mode"><option value="bidirectional">双向同步 (A ↔ B)</option><option value="one_way_a_to_b">单向同步 (A → B)</option><option value="one_way_b_to_a">单向同步 (B → A)</option><option value="mirror">镜像同步 (含删除保护)</option></select></div>' +
          '<div class="form-field"><label>冲突处理</label><select id="cs-conf"><option value="keep_newer">保留最新修改</option><option value="keep_both">双方保留副本</option><option value="skip">跳过冲突</option></select></div>' +
          '<div class="form-field"><label>定时间隔 (分钟，0=仅手动)</label><input id="cs-iv" type="number" value="60" /></div>',
        footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="cs-save">保存任务</button>',
      });
      document.getElementById("cs-save")?.addEventListener("click", async () => {
        try {
          await api("/api/sync/tasks", {
            method: "POST",
            json: {
              name: document.getElementById("cs-name").value.trim(),
              sourceDriveId: document.getElementById("cs-drva").value,
              sourceDir: document.getElementById("cs-dira").value.trim() || "/",
              driveId: document.getElementById("cs-drvb").value,
              remoteDir: document.getElementById("cs-dirb").value.trim() || "/",
              mode: document.getElementById("cs-mode").value,
              conflictRule: document.getElementById("cs-conf").value,
              intervalMinutes: Number(document.getElementById("cs-iv").value) || 0,
              deleteProtectMax: 20,
              deleteProtectPercent: 30,
              enabled: true,
            },
          });
          closeModal();
          toast("跨网盘同步任务已保存", "success");
          renderCrossSyncTab(body);
        } catch (err) { toast(err.message, "error"); }
      });
    });

    const runSync = async (id, dryRun) => {
      try {
        const res = await api("/api/sync/tasks/" + encodeURIComponent(id) + "/run", { method: "POST", json: { dryRun } });
        toast((dryRun ? "预演：" : "同步完成：") + "同步 " + res.uploaded + "，删除 " + res.deleted + (res.deleteProtected ? "（触发删除保护已拦截）" : ""), res.deleteProtected ? "error" : "success");
        renderCrossSyncTab(body);
      } catch (err) { toast(err.message, "error"); }
    };
    body.querySelectorAll(".cs-dry").forEach(b => b.addEventListener("click", () => runSync(b.dataset.id, true)));
    body.querySelectorAll(".cs-run").forEach(b => b.addEventListener("click", () => runSync(b.dataset.id, false)));
    body.querySelectorAll(".cs-del").forEach(b => b.addEventListener("click", async () => {
      await api("/api/sync/tasks/" + encodeURIComponent(b.dataset.id), { method: "DELETE" });
      toast("已删除同步任务", "success");
      renderCrossSyncTab(body);
    }));
  }

  async function renderSmartOrganizeTab(body) {
    const { api, esc, fmtDate, toast, state } = CD();
    const runsRes = await api("/api/organizer/runs");
    const runs = runsRes.runs || [];

    body.innerHTML =
      '<div class="v18-form-grid">' +
        '<div class="form-field"><label>目标网盘</label><select id="so-drv">' + driveOptionsHtml(state.activeDriveId, false) + '</select></div>' +
        '<div class="form-field"><label>源目录</label><input id="so-src" value="/" /></div>' +
        '<div class="form-field"><label>归档目标目录</label><input id="so-dst" value="/智能归档" /></div>' +
        '<div class="form-field"><label>归档策略</label><select id="so-strat"><option value="type">按文件类型（图片/视频/PDF/Excel/压缩包等）</option><option value="date">按年月 (YYYY/MM)</option><option value="type_and_date">类型 + 年月</option><option value="size">按文件大小分层</option></select></div>' +
      '</div>' +
      '<div class="v18-toolbar"><button class="btn btn-tonal" id="so-preview">预演归档计划</button><button class="btn btn-primary" id="so-exec">执行智能归档</button></div>' +
      '<div id="so-plan-out"></div>' +
      '<h4 class="v18-subhead">历史归档批次（支持一键撤销恢复原路径）</h4>' +
      (runs.length ? '<table class="v18-table"><thead><tr><th>时间</th><th>网盘</th><th>策略</th><th>已归档</th><th>操作</th></tr></thead><tbody>' +
        runs.slice(0, 15).map(r =>
          '<tr><td>' + esc(fmtDate(r.createdAt)) + '</td><td>' + esc(driveNameById(r.driveId)) + '</td><td>' + esc(r.strategy) + '</td><td>' + esc(r.movedCount) + ' 个</td>' +
          '<td>' + (r.undone ? '<span class="v18-muted">已撤销</span>' : '<button class="btn btn-sm btn-tonal so-undo" data-id="' + esc(r.id) + '">撤销归档</button>') + '</td></tr>'
        ).join("") + '</tbody></table>' : '<div class="v18-muted">暂无归档记录</div>');

    const execOrg = async (dryRun) => {
      try {
        const res = await api("/api/organizer/smart", {
          method: "POST",
          json: {
            driveId: document.getElementById("so-drv").value,
            sourceDir: document.getElementById("so-src").value.trim() || "/",
            targetDir: document.getElementById("so-dst").value.trim() || "/智能归档",
            strategy: document.getElementById("so-strat").value,
            dryRun,
          },
        });
        const out = document.getElementById("so-plan-out");
        const moves = res.moves || [];
        out.innerHTML = '<div class="v18-log-box">' + (moves.length ? moves.map(m => esc(m.from + " → " + m.to + " [" + m.status + "]")).join("<br/>") : "当前目录没有可归档的文件") + "</div>";
        if (!dryRun) {
          toast("智能归档完成：" + res.movedCount + " 个文件", "success");
          renderSmartOrganizeTab(body);
        }
      } catch (err) { toast(err.message, "error"); }
    };
    body.querySelector("#so-preview")?.addEventListener("click", () => execOrg(true));
    body.querySelector("#so-exec")?.addEventListener("click", () => execOrg(false));
    body.querySelectorAll(".so-undo").forEach(btn => btn.addEventListener("click", async () => {
      try {
        await api("/api/organizer/undo", { method: "POST", json: { runId: btn.dataset.id } });
        toast("已撤销归档并恢复原路径", "success");
        renderSmartOrganizeTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
  }

  async function renderBackupsTab(body) {
    const { api, esc, fmtDate, fmtBytes, toast, openModal, closeModal } = CD();
    const res = await api("/api/backups/plans");
    const plans = res.plans || [];
    const reports = res.reports || [];

    body.innerHTML =
      '<div class="v18-toolbar"><button class="btn btn-primary" id="bk-new">＋ 新建定时备份计划</button></div>' +
      '<div class="v18-grid">' +
      (plans.length ? plans.map(p =>
        '<div class="v18-card">' +
          '<div class="v18-card-top"><h4>' + esc(p.name) + '</h4><span class="v18-pill ' + (p.lastStatus === "failed" ? "pill-critical" : "pill-ok") + '">' + esc(p.schedule) + '</span></div>' +
          '<div class="v18-cell-sub">' + esc(driveNameById(p.srcDriveId)) + ':' + esc(p.srcPath) + ' → ' + esc(driveNameById(p.dstDriveId)) + ':' + esc(p.dstPath) + '</div>' +
          '<div class="v18-cell-sub">保留份数: ' + esc(p.retentionCount) + ' · 最近健康: ' + esc(p.lastStatus || "待执行") + '</div>' +
          '<div class="v18-card-actions">' +
            '<button class="btn btn-sm btn-primary bk-run" data-id="' + esc(p.id) + '">立即备份并校验 SHA-256</button>' +
            '<button class="btn btn-sm btn-danger bk-del" data-id="' + esc(p.id) + '">删除</button>' +
          '</div>' +
        '</div>'
      ).join("") : '<div class="v18-empty">暂无备份计划，点击上方创建每日/每周/每月自动备份</div>') + '</div>' +
      '<h4 class="v18-subhead">备份健康报告（含 SHA-256 完整性校验）</h4>' +
      (reports.length ? '<table class="v18-table"><thead><tr><th>时间</th><th>计划</th><th>健康状态</th><th>校验通过</th><th>不一致</th><th>总容量</th><th>耗时</th></tr></thead><tbody>' +
        reports.slice(0, 15).map(r =>
          '<tr><td>' + esc(fmtDate(r.startedAt)) + '</td><td>' + esc(r.planName) + '</td>' +
          '<td><span class="v18-pill ' + (r.health === "healthy" ? "pill-ok" : (r.health === "warning" ? "pill-warning" : "pill-critical")) + '">' + esc(r.health) + '</span></td>' +
          '<td>' + esc(r.filesVerified) + ' / ' + esc(r.filesScanned) + '</td>' +
          '<td>' + esc(r.checksumMismatches) + '</td>' +
          '<td>' + esc(fmtBytes(r.totalBytes)) + '</td>' +
          '<td>' + esc(r.durationMs) + ' ms</td></tr>'
        ).join("") + '</tbody></table>' : '<div class="v18-muted">暂无备份报告</div>');

    body.querySelector("#bk-new")?.addEventListener("click", () => {
      openModal({
        title: "新建定时备份计划",
        body:
          '<div class="form-field"><label>计划名称</label><input id="nb-name" placeholder="例如：重要资料每日备份" /></div>' +
          '<div class="form-field"><label>源网盘</label><select id="nb-sdrv">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>源目录</label><input id="nb-spath" value="/" /></div>' +
          '<div class="form-field"><label>目标网盘</label><select id="nb-tdrv">' + driveOptionsHtml("", false) + '</select></div>' +
          '<div class="form-field"><label>备份存放目录</label><input id="nb-tpath" value="/Backups" /></div>' +
          '<div class="form-field"><label>定时频率</label><select id="nb-sched"><option value="daily">每天备份</option><option value="weekly">每周备份</option><option value="monthly">每月备份</option><option value="manual">仅手动</option></select></div>' +
          '<div class="form-field"><label>保留最近备份份数</label><input id="nb-ret" type="number" value="5" /></div>',
        footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="nb-save">保存计划</button>',
      });
      document.getElementById("nb-save")?.addEventListener("click", async () => {
        try {
          await api("/api/backups/plans", {
            method: "POST",
            json: {
              name: document.getElementById("nb-name").value.trim(),
              srcDriveId: document.getElementById("nb-sdrv").value,
              srcPath: document.getElementById("nb-spath").value.trim() || "/",
              dstDriveId: document.getElementById("nb-tdrv").value,
              dstPath: document.getElementById("nb-tpath").value.trim() || "/Backups",
              schedule: document.getElementById("nb-sched").value,
              retentionCount: Number(document.getElementById("nb-ret").value) || 5,
              enabled: true,
              autoRetry: true,
            },
          });
          closeModal();
          toast("定时备份计划已保存", "success");
          renderBackupsTab(body);
        } catch (err) { toast(err.message, "error"); }
      });
    });

    body.querySelectorAll(".bk-run").forEach(btn => btn.addEventListener("click", async () => {
      try {
        const res = await api("/api/backups/plans/" + encodeURIComponent(btn.dataset.id) + "/run", { method: "POST" });
        const rep = res.report || {};
        toast("备份完成(" + rep.health + ")：SHA-256 校验通过 " + rep.filesVerified + "/" + rep.filesScanned, rep.health === "healthy" ? "success" : "error");
        renderBackupsTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
    body.querySelectorAll(".bk-del").forEach(btn => btn.addEventListener("click", async () => {
      await api("/api/backups/plans/" + encodeURIComponent(btn.dataset.id), { method: "DELETE" });
      toast("备份计划已删除", "success");
      renderBackupsTab(body);
    }));
  }

  // ---------- 5. File Versions, Recycle Retention & Cross-Drive Duplicates ----------
  async function renderVersionsView(ws) {
    ws.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "v18-page";
    ws.appendChild(wrap);

    const head = document.createElement("div");
    head.className = "v18-section-head";
    head.innerHTML = '<div><h2>文件版本与数据安全中心</h2><p class="v18-sub">覆盖前自动保留历史版本、回收站保留期限策略，以及带二次确认的跨网盘重复文件清理</p></div>';
    wrap.appendChild(head);

    renderTabs(wrap, [
      { key: "history", label: "🕰️ 文件历史版本" },
      { key: "policy", label: "🗑️ 回收站与保留策略" },
      { key: "crossdup", label: "🧹 跨网盘查重(二次确认)" },
    ], subTabs.versions, (k) => { subTabs.versions = k; renderVersionsView(ws); });

    const body = document.createElement("div");
    body.className = "v18-panel";
    wrap.appendChild(body);

    if (subTabs.versions === "history") await renderVersionsListTab(body);
    else if (subTabs.versions === "policy") await renderRecyclePolicyTab(body);
    else await renderCrossDuplicatesTab(body);
  }

  async function renderVersionsListTab(body) {
    const { api, esc, fmtBytes, fmtDate, toast } = CD();
    const res = await api("/api/versions");
    const versions = res.versions || [];

    body.innerHTML =
      '<div class="v18-summary-line">当前保存 <strong>' + esc(versions.length) + '</strong> 份历史版本快照（每文件最多保留 ' + esc(res.maxVersionsPerFile || 5) + ' 个版本）</div>' +
      (versions.length ? '<table class="v18-table"><thead><tr><th>文件</th><th>网盘</th><th>大小</th><th>原因</th><th>快照时间</th><th>操作</th></tr></thead><tbody>' +
        versions.map(v =>
          '<tr><td><div class="v18-cell-main">' + esc(v.fileName) + '</div><div class="v18-cell-sub">' + esc(v.originalPath) + '</div></td>' +
          '<td>' + esc(driveNameById(v.driveId)) + '</td><td>' + esc(fmtBytes(v.size)) + '</td><td>' + esc(v.reason) + '</td><td>' + esc(fmtDate(v.createdAt)) + '</td>' +
          '<td><button class="btn btn-sm btn-primary ver-restore" data-id="' + esc(v.id) + '">一键恢复</button> <button class="btn btn-sm btn-danger ver-del" data-id="' + esc(v.id) + '">删除</button></td></tr>'
        ).join("") + '</tbody></table>' : '<div class="v18-empty">暂无历史版本快照（覆盖上传、同步覆盖或跨网盘覆盖时会自动生成）</div>');

    body.querySelectorAll(".ver-restore").forEach(btn => btn.addEventListener("click", async () => {
      try {
        await api("/api/versions/restore", { method: "POST", json: { id: btn.dataset.id } });
        toast("已恢复该历史版本（恢复前已自动快照当前文件）", "success");
        renderVersionsListTab(body);
      } catch (err) { toast(err.message, "error"); }
    }));
    body.querySelectorAll(".ver-del").forEach(btn => btn.addEventListener("click", async () => {
      await api("/api/versions/" + encodeURIComponent(btn.dataset.id), { method: "DELETE" });
      toast("已删除版本快照", "success");
      renderVersionsListTab(body);
    }));
  }

  async function renderRecyclePolicyTab(body) {
    const { api, esc, toast } = CD();
    const cur = await api("/api/recycle/policy");
    body.innerHTML =
      '<div class="v18-form-grid">' +
        '<div class="form-field"><label>回收站与版本保留天数</label><input id="rp-days" type="number" min="1" max="3650" value="' + esc(cur.recycleRetentionDays || 30) + '" /></div>' +
        '<div class="form-field"><label>单个文件最大保留历史版本数</label><input id="rp-maxv" type="number" min="1" max="50" value="' + esc(cur.maxVersionsPerFile || 5) + '" /></div>' +
      '</div>' +
      '<div class="v18-toolbar">' +
        '<button class="btn btn-primary" id="rp-save">保存保留策略</button>' +
        '<button class="btn btn-tonal" id="rp-prune">保存并立即清理过期项</button>' +
        '<button class="btn btn-tonal" id="rp-open-trash">打开回收站视图</button>' +
      '</div>';

    const savePolicy = async (pruneNow) => {
      try {
        const res = await api("/api/recycle/policy", {
          method: "POST",
          json: {
            recycleRetentionDays: Number(document.getElementById("rp-days").value) || 30,
            maxVersionsPerFile: Number(document.getElementById("rp-maxv").value) || 5,
            pruneNow,
          },
        });
        toast(pruneNow ? ("策略已保存，清理过期版本 " + res.prunedVersions + " 份、回收站 " + res.prunedTrash + " 项") : "保留策略已保存", "success");
      } catch (err) { toast(err.message, "error"); }
    };
    body.querySelector("#rp-save")?.addEventListener("click", () => savePolicy(false));
    body.querySelector("#rp-prune")?.addEventListener("click", () => savePolicy(true));
    body.querySelector("#rp-open-trash")?.addEventListener("click", () => switchToView("trash"));
  }

  async function renderCrossDuplicatesTab(body) {
    const { api, esc, fmtBytes, toast, openModal, closeModal } = CD();
    body.innerHTML =
      '<div class="v18-toolbar"><button class="btn btn-primary" id="cd-scan">开始跨网盘 SHA-256 查重</button></div>' +
      '<div id="cd-out" class="v18-muted">点击上方按钮扫描全部网盘的精确 SHA-256 重复文件（删除前强制二次确认，安全移入回收站）</div>';

    body.querySelector("#cd-scan")?.addEventListener("click", async () => {
      const out = document.getElementById("cd-out");
      out.innerHTML = '<div class="v18-muted">正在计算跨网盘 SHA-256 哈希...</div>';
      try {
        const res = await api("/api/tools/duplicates/cross");
        const groups = res.groups || [];
        if (!groups.length) {
          out.innerHTML = '<div class="v18-empty">太棒了！扫描 ' + esc(res.scanned) + ' 个文件，未发现重复项</div>';
          return;
        }
        out.innerHTML =
          '<div class="v18-toolbar"><span>发现 <strong>' + esc(res.groupCount) + '</strong> 组重复，预计可释放 <strong>' + esc(fmtBytes(res.reclaimableBytes)) + '</strong></span>' +
          '<button class="btn btn-danger" id="cd-clean-selected">清理勾选的重复文件（二次确认）</button></div>' +
          groups.map((g, gi) =>
            '<div class="v18-card"><div class="v18-card-top"><strong>哈希 ' + esc(g.hash) + ' · 单文件 ' + esc(fmtBytes(g.size)) + '</strong><span class="v18-pill pill-warning">可释放 ' + esc(fmtBytes(g.reclaimable)) + '</span></div>' +
            g.files.map((f, fi) =>
              '<label class="v18-dup-row"><input type="checkbox" class="cd-chk" data-drive="' + esc(f.driveId) + '" data-path="' + esc(f.path) + '" data-size="' + esc(f.size) + '"' + (fi > 0 ? " checked" : "") + ' />' +
              '<span class="v18-pill pill-neutral">' + esc(f.driveName) + '</span><span>' + esc(f.path) + '</span>' + (fi === 0 ? '<span class="v18-pill pill-ok">保留最新</span>' : "") + '</label>'
            ).join("") + '</div>'
          ).join("");

        out.querySelector("#cd-clean-selected")?.addEventListener("click", () => {
          const checked = Array.from(out.querySelectorAll(".cd-chk:checked")).map(el => ({
            driveId: el.dataset.drive,
            path: el.dataset.path,
            size: Number(el.dataset.size) || 0,
          }));
          if (!checked.length) { toast("请至少勾选一个重复文件", "error"); return; }
          const totalBytes = checked.reduce((a, x) => a + x.size, 0);
          openModal({
            title: "二次确认：清理重复文件",
            body:
              '<p>您即将把 <strong>' + esc(checked.length) + '</strong> 个重复文件（共 <strong>' + esc(fmtBytes(totalBytes)) + '</strong>）移入各网盘回收站。</p>' +
              '<p class="v18-safety-note">🛡️ 安全保障：移入回收站后仍可在保留期内一键恢复，不会直接永久销毁。</p>',
            footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-danger" id="cd-confirm-del">确认移入回收站</button>',
          });
          document.getElementById("cd-confirm-del")?.addEventListener("click", async () => {
            const byDrive = {};
            for (const item of checked) {
              (byDrive[item.driveId] = byDrive[item.driveId] || []).push(item.path);
            }
            for (const [driveId, paths] of Object.entries(byDrive)) {
              await api("/api/files/delete", { method: "POST", json: { driveId, paths, permanent: false } });
            }
            closeModal();
            toast("已安全移入回收站 " + checked.length + " 个重复文件", "success");
            body.querySelector("#cd-scan").click();
          });
        });
      } catch (err) {
        out.innerHTML = '<div class="v18-empty">查重失败: ' + esc(err.message) + "</div>";
      }
    });
  }

  // ---------- 6. Alerts & Audit Log Center ----------
  async function renderAlertsView(ws) {
    ws.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "v18-page";
    ws.appendChild(wrap);

    const head = document.createElement("div");
    head.className = "v18-section-head";
    head.innerHTML = '<div><h2>异常告警与审计日志中心</h2><p class="v18-sub">集中监控网盘失联、删除保护、备份异常与空间告警，所有日志均自动脱敏凭证密钥</p></div>';
    wrap.appendChild(head);

    renderTabs(wrap, [
      { key: "alerts", label: "🚨 异常告警" },
      { key: "audit", label: "📋 审计运行日志" },
    ], subTabs.alerts, (k) => { subTabs.alerts = k; renderAlertsView(ws); });

    const body = document.createElement("div");
    body.className = "v18-panel";
    wrap.appendChild(body);

    if (subTabs.alerts === "alerts") await renderAlertsTab(body);
    else await renderAuditTab(body);
  }

  async function renderAlertsTab(body) {
    const { api, esc, fmtDate, toast } = CD();
    const res = await api("/api/alerts");
    const alerts = res.alerts || [];
    updateAlertBadge(res.summary?.unresolved || 0);

    body.innerHTML =
      '<div class="v18-toolbar">' +
        '<span>未处理: <strong>' + esc(res.summary?.unresolved || 0) + '</strong> · 严重: <strong>' + esc(res.summary?.critical || 0) + '</strong></span>' +
        '<button class="btn btn-sm btn-tonal" id="al-resolve-all">全部标记已处理</button>' +
      '</div>' +
      (alerts.length ? '<div class="v18-alert-list">' + alerts.map(a =>
        '<div class="v18-card">' +
          '<div class="v18-card-top"><div><span class="v18-pill ' + (a.severity === "critical" ? "pill-critical" : (a.severity === "warning" ? "pill-warning" : "pill-neutral")) + '">' + esc(a.severity) + '</span> <strong>' + esc(a.title) + '</strong></div>' +
          '<span class="v18-muted">' + esc(fmtDate(a.createdAt)) + '</span></div>' +
          '<div class="v18-cell-sub">' + esc(a.message) + '</div>' +
          '<div class="v18-card-actions">' + (a.resolved ? '<span class="v18-pill pill-ok">已处理</span>' : '<button class="btn btn-sm btn-tonal al-res" data-id="' + esc(a.id) + '">标记已处理</button>') + '</div>' +
        '</div>'
      ).join("") + '</div>' : '<div class="v18-empty">当前系统运行健康，暂无异常告警</div>');

    body.querySelector("#al-resolve-all")?.addEventListener("click", async () => {
      await api("/api/alerts/resolve", { method: "POST", json: { all: true } });
      toast("已全部标记为已处理", "success");
      renderAlertsTab(body);
    });
    body.querySelectorAll(".al-res").forEach(btn => btn.addEventListener("click", async () => {
      await api("/api/alerts/resolve", { method: "POST", json: { id: btn.dataset.id } });
      renderAlertsTab(body);
    }));
  }

  async function renderAuditTab(body) {
    const { api, esc, fmtDate, TOKEN, toast } = CD();
    body.innerHTML =
      '<div class="v18-toolbar">' +
        '<input id="au-q" class="v18-input grow" placeholder="搜索操作记录、目标或摘要..." />' +
        '<button class="btn btn-primary" id="au-search">筛选</button>' +
        '<button class="btn btn-tonal" id="au-csv">导出 CSV</button>' +
        '<button class="btn btn-tonal" id="au-json">导出 JSON</button>' +
      '</div><div id="au-out"></div>';

    const loadAudit = async () => {
      const q = document.getElementById("au-q").value.trim();
      const res = await api("/api/audit/logs?q=" + encodeURIComponent(q));
      const logs = res.logs || [];
      const out = document.getElementById("au-out");
      out.innerHTML = logs.length
        ? '<table class="v18-table"><thead><tr><th>时间</th><th>动作</th><th>目标</th><th>状态</th><th>摘要</th></tr></thead><tbody>' +
          logs.map(l => '<tr><td>' + esc(fmtDate(l.createdAt)) + '</td><td>' + esc(l.action) + '</td><td>' + esc(l.target) + '</td><td><span class="v18-pill ' + (l.status === "ok" ? "pill-ok" : "pill-warning") + '">' + esc(l.status) + '</span></td><td>' + esc(l.summary) + '</td></tr>').join("") +
          '</tbody></table>'
        : '<div class="v18-empty">暂无审计记录</div>';
    };

    const exportAudit = async (fmt) => {
      try {
        const resp = await fetch("/api/audit/logs?format=" + fmt, { headers: { Authorization: "Bearer " + TOKEN } });
        if (!resp.ok) throw new Error("导出失败");
        const blob = await resp.blob();
        const a = document.createElement("a");
        a.href = URL.createObjectURL(blob);
        a.download = "clouddeck-audit." + fmt;
        document.body.appendChild(a);
        a.click();
        a.remove();
        toast("已导出审计日志 ." + fmt, "success");
      } catch (err) { toast(err.message, "error"); }
    };

    body.querySelector("#au-search")?.addEventListener("click", loadAudit);
    body.querySelector("#au-csv")?.addEventListener("click", () => exportAudit("csv"));
    body.querySelector("#au-json")?.addEventListener("click", () => exportAudit("json"));
    await loadAudit();
  }

  window.__CD_V18 = {
    enhanceDashboard,
    openCrossTransferModal,
    extendContextMenu(items, entry, paths) {
      const { state } = CD();
      if ((state.drives || []).length > 0 && paths && paths.length > 0) {
        items.push({ label: "⇄ 跨网盘复制 / 移动...", action: () => openCrossTransferModal(state.activeDriveId, paths, "copy") });
      }
    },
    async handleView(view, ws) {
      if (view === "global-search") { await renderGlobalView(ws); return true; }
      if (view === "automation") { await renderAutomationView(ws); return true; }
      if (view === "versions") { await renderVersionsView(ws); return true; }
      if (view === "alerts") { await renderAlertsView(ws); return true; }
      return false;
    },
  };
})();
