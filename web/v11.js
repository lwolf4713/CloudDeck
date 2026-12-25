(() => {
  "use strict";

  const CD = () => window.__CD;

  function absStreamURL(driveId, filePath) {
    const { TOKEN } = CD();
    const q = new URLSearchParams({ driveId, path: filePath, token: TOKEN });
    return window.location.origin + "/api/stream?" + q.toString();
  }

  function launchExternalPlayer(player, driveId, filePath) {
    const url = absStreamURL(driveId, filePath);
    const schemes = {
      potplayer: "potplayer://" + url,
      mpv: "mpv://" + url,
      vlc: "vlc://" + url,
      iina: "iina://weblink?url=" + encodeURIComponent(url),
      nplayer: "nplayer-" + url,
    };
    const target = schemes[player];
    if (!target) return;
    window.location.href = target;
    CD().toast("已调用外部播放器: " + player.toUpperCase(), "success");
  }

  async function copyStreamURL(driveId, filePath) {
    const url = absStreamURL(driveId, filePath);
    try {
      await navigator.clipboard.writeText(url);
      CD().toast("已复制直链地址到剪贴板", "success");
    } catch {
      CD().toast("直链: " + url, "info");
    }
  }

  async function exportFiles(format, paths = []) {
    const { state, TOKEN, toast } = CD();
    try {
      const resp = await fetch("/api/export", {
        method: "POST",
        headers: { "Authorization": "Bearer " + TOKEN, "Content-Type": "application/json" },
        body: JSON.stringify({
          driveId: state.activeDriveId,
          path: state.currentPath,
          paths,
          format,
        }),
      });
      if (!resp.ok) throw new Error("导出失败");
      const blob = await resp.blob();
      const a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      const extMap = { m3u: "m3u", csv: "csv", md: "md", txt: "txt" };
      a.download = "clouddeck-export." + (extMap[format] || "txt");
      document.body.appendChild(a);
      a.click();
      a.remove();
      toast("已导出 ." + (extMap[format] || "txt") + " 清单", "success");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // ---------- 1. Collapsible Sidebar Folder Tree ----------
  const expandedTree = new Set(["/"]);
  const treeCache = new Map();

  async function loadFolderTree() {
    const container = document.getElementById("folder-tree");
    if (!container || !CD()) return;
    const { state, api, esc, navigateTo } = CD();
    if (!state.activeDriveId) return;

    async function fetchChildren(p) {
      const key = state.activeDriveId + ":" + p;
      if (treeCache.has(key)) return treeCache.get(key);
      try {
        const res = await api("/api/tree?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=" + encodeURIComponent(p));
        treeCache.set(key, res.folders || []);
        return res.folders || [];
      } catch { return []; }
    }

    async function renderNode(p, label) {
      const isOpen = expandedTree.has(p);
      const isActive = state.view === "files" && state.currentPath === p;
      let childrenHtml = "";
      if (isOpen) {
        const kids = await fetchChildren(p);
        if (kids.length) {
          const parts = await Promise.all(kids.map(k => renderNode(k.path, k.name)));
          childrenHtml = `<div class="tree-children">${parts.join("")}</div>`;
        }
      }
      return `<div class="tree-node">
        <div class="tree-row ${isActive ? "active" : ""}" data-tree-path="${esc(p)}">
          <span class="tree-caret" data-tree-toggle="${esc(p)}">${isOpen ? "▾" : "▸"}</span>
          <span>📁</span>
          <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">${esc(label)}</span>
        </div>
        ${childrenHtml}
      </div>`;
    }

    container.innerHTML = await renderNode("/", "根目录");
    container.querySelectorAll("[data-tree-toggle]").forEach(el => {
      el.onclick = e => {
        e.stopPropagation();
        const tp = el.dataset.treeToggle;
        if (expandedTree.has(tp)) expandedTree.delete(tp); else expandedTree.add(tp);
        loadFolderTree();
      };
    });
    container.querySelectorAll("[data-tree-path]").forEach(el => {
      el.onclick = () => {
        const tp = el.dataset.treePath;
        expandedTree.add(tp);
        navigateTo(tp);
        loadFolderTree();
      };
    });
  }

  // ---------- 2. Media Poster Wall View (115Master-inspired) ----------
  function renderPosterWall(ws) {
    const { state, esc, fmtBytes, fileIcon, thumbURL, openEntry, openPreviewModal } = CD();
    if (!state.items.length) {
      ws.innerHTML = '<div class="empty-state"><div class="ic">🎬</div><div class="title">当前目录暂无媒体文件</div></div>';
      return;
    }
    ws.innerHTML = `<div class="poster-grid">
      ${state.items.map(it => {
        const m = it.media || {};
        const title = m.cleanTitle || it.name;
        const posterUrl = m.posterPath ? thumbURL(state.activeDriveId, m.posterPath) : (it.category === "image" ? thumbURL(state.activeDriveId, it.path) : "");
        const badges = (m.badges || []).slice(0, 3).map(b => {
          const cls = b === "4K" ? "uhd" : (b === "HDR" || b === "DV" ? "hdr" : "");
          return `<span class="q-badge ${cls}">${esc(b)}</span>`;
        }).join("");
        const epBadge = m.episode ? `<span class="q-badge ep">${esc(m.episode)}</span>` : "";
        return `<div class="poster-card" data-poster-path="${esc(it.path)}">
          <div class="poster-cover">
            <div class="poster-badges">${epBadge}${badges}</div>
            ${m.rating ? `<div class="poster-rating">★ ${esc(m.rating)}</div>` : ""}
            ${posterUrl
              ? `<img src="${posterUrl}" alt="${esc(title)}" loading="lazy" />`
              : `<div class="poster-fallback"><div class="big-ic">${fileIcon(it)}</div><div class="poster-fallback-title">${esc(title)}</div>${m.year ? `<div class="poster-fallback-year">${esc(m.year)}</div>` : ""}</div>`}
            <div class="poster-hover-bar">
              <button class="btn btn-sm btn-primary" data-p-open="${esc(it.path)}">${it.isDir ? "📂 进入" : "▶ 播放"}</button>
              ${it.category === "video" ? `<button class="btn btn-sm btn-tonal" data-p-pot="${esc(it.path)}" title="用 PotPlayer 播放">📺 Pot</button>
              <button class="btn btn-sm btn-tonal" data-p-mpv="${esc(it.path)}" title="用 MPV 播放">MPV</button>` : ""}
            </div>
          </div>
          <div class="poster-info">
            <div class="poster-title" title="${esc(it.name)}">${esc(title)}</div>
            <div class="poster-sub">
              <span>${m.year ? m.year + " · " : ""}${it.isDir ? "文件夹" : fmtBytes(it.size)}</span>
              <span>${it.ext ? it.ext.toUpperCase() : "DIR"}</span>
            </div>
            ${m.plot ? `<div class="poster-plot">${esc(m.plot)}</div>` : ""}
          </div>
        </div>`;
      }).join("")}
    </div>`;

    ws.querySelectorAll(".poster-card").forEach(card => {
      const p = card.dataset.posterPath;
      const entry = state.items.find(x => x.path === p);
      if (!entry) return;
      card.onclick = () => openEntry(entry);
      const ob = card.querySelector("[data-p-open]");
      if (ob) ob.onclick = e => { e.stopPropagation(); openEntry(entry); };
      const pot = card.querySelector("[data-p-pot]");
      if (pot) pot.onclick = e => { e.stopPropagation(); launchExternalPlayer("potplayer", state.activeDriveId, entry.path); };
      const mpv = card.querySelector("[data-p-mpv]");
      if (mpv) mpv.onclick = e => { e.stopPropagation(); launchExternalPlayer("mpv", state.activeDriveId, entry.path); };
    });
  }

  // ---------- 3. Duplicate File Finder View ----------
  let dupReport = null;
  let dupSelected = new Set();

  async function renderDuplicatesView(ws) {
    const { state, api, esc, fmtBytes, fmtDate, toast, deletePaths } = CD();
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">🧹 重复文件查重与清理</div>
          <div class="panel-sub">按 SHA-256 精准哈希或「文件名+大小」快速扫描，一键智能保留并安全移入回收站</div>
        </div>
        <div style="display:flex;gap:8px;align-items:center;">
          <select id="dup-mode" class="select-pill">
            <option value="hash">精准哈希查重 (大小+SHA256)</option>
            <option value="name_size">极速查重 (文件名+大小)</option>
          </select>
          <button class="btn btn-primary" id="btn-dup-scan">🔍 开始扫描</button>
        </div>
      </div>
      <div id="dup-body">
        ${!dupReport ? '<div class="card"><div class="empty-state"><div class="ic">🧹</div><div class="title">点击右上角「开始扫描」查找网盘重复文件</div><div>安全优先：清理时默认移入回收站，可随时还原</div></div></div>' : renderDupReportHTML()}
      </div>
    `;

    document.getElementById("btn-dup-scan").onclick = async () => {
      const mode = document.getElementById("dup-mode").value;
      document.getElementById("dup-body").innerHTML = '<div class="card"><div class="empty-state"><div class="ic">⏳</div><div class="title">正在扫描并计算重复文件...</div></div></div>';
      try {
        dupReport = await api("/api/tools/duplicates?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=/&mode=" + encodeURIComponent(mode));
        dupSelected.clear();
        renderDuplicatesView(ws);
      } catch (err) { toast("查重失败: " + err.message, "error"); }
    };

    if (dupReport) bindDupEvents(ws);
  }

  function renderDupReportHTML() {
    const { esc, fmtBytes, fmtDate } = CD();
    const r = dupReport;
    if (!r.groups || !r.groups.length) {
      return `<div class="card"><div class="empty-state"><div class="ic">✅</div><div class="title">未发现重复文件</div><div>共扫描 ${r.scannedFiles} 个文件，空间非常整洁！</div></div></div>`;
    }
    return `
      <div class="stat-grid">
        <div class="stat-card"><div class="stat-label">扫描文件总数</div><div class="stat-val">${r.scannedFiles}</div></div>
        <div class="stat-card"><div class="stat-label">重复文件组</div><div class="stat-val">${r.groups.length}</div></div>
        <div class="stat-card"><div class="stat-label">多余副本数</div><div class="stat-val">${r.duplicateFiles}</div></div>
        <div class="stat-card"><div class="stat-label">预计可释放空间</div><div class="stat-val" style="color:var(--primary);">${fmtBytes(r.reclaimableBytes)}</div></div>
      </div>
      <div style="display:flex;gap:8px;margin-bottom:12px;flex-wrap:wrap;align-items:center;">
        <button class="btn btn-sm btn-tonal" id="dup-keep-newest">✨ 智能勾选（保留最新）</button>
        <button class="btn btn-sm btn-tonal" id="dup-keep-shortest">✨ 智能勾选（保留路径最短）</button>
        <button class="btn btn-sm btn-tonal" id="dup-clear">清空勾选</button>
        <button class="btn btn-sm btn-danger" id="dup-delete" style="margin-left:auto;">🗑️ 移入回收站 (已选 ${dupSelected.size})</button>
      </div>
      ${r.groups.map((g, gi) => `
        <div class="card" style="padding:12px 14px;">
          <div style="display:flex;justify-content:space-between;margin-bottom:8px;font-size:13px;">
            <strong>组 #${gi + 1} · 单文件 ${fmtBytes(g.size)} (共 ${g.items.length} 份)</strong>
            <span style="color:var(--primary);font-weight:600;">可释放 ${fmtBytes(g.reclaimable)}</span>
          </div>
          <table class="file-table compact">
            <tbody>
              ${g.items.map(it => `<tr>
                <td style="width:32px;"><input type="checkbox" class="dup-chk" data-dpath="${esc(it.path)}" ${dupSelected.has(it.path) ? "checked" : ""} /></td>
                <td><strong>${esc(it.name)}</strong> <span style="color:var(--text-3);font-size:12px;">${esc(it.path)}</span></td>
                <td style="width:150px;">${fmtDate(it.modTime)}</td>
              </tr>`).join("")}
            </tbody>
          </table>
        </div>
      `).join("")}
    `;
  }

  function bindDupEvents(ws) {
    const { state, api, toast } = CD();
    ws.querySelectorAll(".dup-chk").forEach(chk => {
      chk.onchange = () => {
        if (chk.checked) dupSelected.add(chk.dataset.dpath); else dupSelected.delete(chk.dataset.dpath);
        const btn = document.getElementById("dup-delete");
        if (btn) btn.textContent = "🗑️ 移入回收站 (已选 " + dupSelected.size + ")";
      };
    });
    const kn = document.getElementById("dup-keep-newest");
    if (kn) kn.onclick = () => {
      dupSelected.clear();
      (dupReport.groups || []).forEach(g => g.items.slice(1).forEach(it => dupSelected.add(it.path)));
      renderDuplicatesView(ws);
    };
    const ks = document.getElementById("dup-keep-shortest");
    if (ks) ks.onclick = () => {
      dupSelected.clear();
      (dupReport.groups || []).forEach(g => {
        const sorted = [...g.items].sort((a, b) => a.path.length - b.path.length);
        sorted.slice(1).forEach(it => dupSelected.add(it.path));
      });
      renderDuplicatesView(ws);
    };
    const cl = document.getElementById("dup-clear");
    if (cl) cl.onclick = () => { dupSelected.clear(); renderDuplicatesView(ws); };
    const del = document.getElementById("dup-delete");
    if (del) del.onclick = async () => {
      if (!dupSelected.size) { toast("请先勾选要清理的副本", "error"); return; }
      await api("/api/files/delete", { method: "POST", json: { driveId: state.activeDriveId, paths: Array.from(dupSelected), permanent: false } });
      toast("已将 " + dupSelected.size + " 个重复副本移入回收站", "success");
      dupReport = null;
      dupSelected.clear();
      renderDuplicatesView(ws);
    };
  }

  // ---------- 4. Storage Space Analyzer View ----------
  async function renderStorageView(ws) {
    const { state, api, esc, fmtBytes, navigateTo, toast } = CD();
    ws.innerHTML = '<div class="empty-state"><div class="ic">📊</div><div class="title">正在分析网盘空间占用...</div></div>';
    try {
      const data = await api("/api/tools/storage?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=/");
      const catNames = { video: "🎬 视频", image: "🖼️ 图片", doc: "📄 文档", archive: "📦 压缩包", audio: "🎵 音频", other: "📃 其他" };
      ws.innerHTML = `
        <div class="panel-header">
          <div>
            <div class="panel-title">📊 空间占用分析</div>
            <div class="panel-sub">一眼定位最占空间的大文件夹与文件类型分布</div>
          </div>
          <button class="btn btn-tonal" id="btn-st-rescan">↻ 重新分析</button>
        </div>
        <div class="stat-grid">
          <div class="stat-card"><div class="stat-label">总占用空间</div><div class="stat-val" style="color:var(--primary);">${fmtBytes(data.totalSize)}</div></div>
          <div class="stat-card"><div class="stat-label">文件总数</div><div class="stat-val">${data.totalFiles}</div></div>
          <div class="stat-card"><div class="stat-label">文件夹总数</div><div class="stat-val">${data.totalFolders}</div></div>
          <div class="stat-card"><div class="stat-label">最大单文件</div><div class="stat-val">${data.topFiles && data.topFiles[0] ? fmtBytes(data.topFiles[0].size) : "0 B"}</div></div>
        </div>
        <div class="card">
          <div class="card-title">按文件类型占用</div>
          ${(data.categories || []).map(c => {
            const pct = data.totalSize > 0 ? Math.max(2, Math.round((c.size / data.totalSize) * 100)) : 0;
            return `<div class="cat-bar-row">
              <span>${catNames[c.category] || c.category}</span>
              <div class="cat-bar-track"><div class="cat-bar-fill" style="width:${pct}%"></div></div>
              <span style="text-align:right;font-weight:600;">${fmtBytes(c.size)} (${c.count})</span>
            </div>`;
          }).join("")}
        </div>
        <div style="display:grid;grid-template-columns:1fr 1fr;gap:14px;">
          <div class="card">
            <div class="card-title">📁 Top 大文件夹（点击跳转）</div>
            <table class="file-table compact">
              <thead><tr><th>路径</th><th>文件数</th><th>占用</th></tr></thead>
              <tbody>
                ${(data.topFolders || []).map(f => `<tr data-jump="${esc(f.path)}">
                  <td><strong>${esc(f.path)}</strong></td><td>${f.fileCount}</td><td>${fmtBytes(f.size)}</td>
                </tr>`).join("") || '<tr><td colspan="3" style="text-align:center;color:var(--text-3);">暂无子目录</td></tr>'}
              </tbody>
            </table>
          </div>
          <div class="card">
            <div class="card-title">📄 Top 大文件</div>
            <table class="file-table compact">
              <thead><tr><th>文件名</th><th>大小</th></tr></thead>
              <tbody>
                ${(data.topFiles || []).map(f => `<tr>
                  <td title="${esc(f.path)}">${esc(f.name)}</td><td style="white-space:nowrap;">${fmtBytes(f.size)}</td>
                </tr>`).join("") || '<tr><td colspan="2" style="text-align:center;color:var(--text-3);">暂无文件</td></tr>'}
              </tbody>
            </table>
          </div>
        </div>
      `;
      document.getElementById("btn-st-rescan").onclick = () => renderStorageView(ws);
      ws.querySelectorAll("[data-jump]").forEach(tr => tr.onclick = () => navigateTo(tr.dataset.jump));
    } catch (err) { toast("空间分析失败: " + err.message, "error"); }
  }

  // ---------- 5. Organizer & Export View (Empty Cleaner, Flatten, Export List) ----------
  function renderOrganizerView(ws) {
    const { state, api, esc, toast } = CD();
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">✨ 效率整理与批量导出</div>
          <div class="panel-sub">参考 115 热门插件打造：空文件夹清理、子目录一键扁平化提取与播放列表/文件清单导出</div>
        </div>
      </div>
      <div class="card">
        <div class="card-title">🧹 空文件夹清理</div>
        <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;">
          <input id="org-empty-path" value="${esc(state.currentPath)}" style="flex:1;height:36px;border-radius:10px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);padding:0 12px;" />
          <button class="btn btn-tonal" id="btn-empty-dry">🔍 预演扫描</button>
          <button class="btn btn-danger" id="btn-empty-run">🗑️ 清理空目录</button>
        </div>
        <div id="org-empty-out" style="font-size:12.5px;color:var(--text-2);"></div>
      </div>

      <div class="card">
        <div class="card-title">📤 子目录扁平化提取（将子目录文件提取到父目录）</div>
        <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;flex-wrap:wrap;">
          <input id="org-flat-path" value="${esc(state.currentPath)}" style="flex:1;min-width:200px;height:36px;border-radius:10px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);padding:0 12px;" />
          <label style="display:flex;align-items:center;gap:5px;font-size:13px;"><input type="checkbox" id="org-flat-single" checked /> 仅提取单文件子目录</label>
          <button class="btn btn-tonal" id="btn-flat-dry">🔍 预演提取</button>
          <button class="btn btn-primary" id="btn-flat-run">▶ 执行提取</button>
        </div>
        <div id="org-flat-out" style="font-size:12.5px;color:var(--text-2);"></div>
      </div>

      <div class="card">
        <div class="card-title">📋 批量导出当前目录文件清单 / 播放列表</div>
        <div style="display:flex;gap:8px;flex-wrap:wrap;">
          <button class="btn btn-primary" data-exp="m3u">🎬 导出 .m3u 播放列表 (PotPlayer/VLC/MPV)</button>
          <button class="btn btn-tonal" data-exp="md">📝 导出 Markdown 清单</button>
          <button class="btn btn-tonal" data-exp="csv">📊 导出 CSV 表格</button>
          <button class="btn btn-tonal" data-exp="txt">📃 导出纯文本路径</button>
        </div>
      </div>
    `;

    const runEmpty = async dryRun => {
      const p = document.getElementById("org-empty-path").value.trim() || "/";
      const res = await api("/api/tools/clean-empty", { method: "POST", json: { driveId: state.activeDriveId, path: p, dryRun } });
      const out = document.getElementById("org-empty-out");
      if (!res.emptyFolders.length) out.textContent = "✅ 未发现空文件夹。";
      else out.innerHTML = (dryRun ? "发现 " + res.emptyFolders.length + " 个空目录：" : "已移入回收站 " + res.removed + " 个空目录：") + "<br/><code>" + res.emptyFolders.map(esc).join("</code>, <code>") + "</code>";
      if (!dryRun) { toast("空目录清理完成", "success"); treeCache.clear(); loadFolderTree(); }
    };
    document.getElementById("btn-empty-dry").onclick = () => runEmpty(true);
    document.getElementById("btn-empty-run").onclick = () => runEmpty(false);

    const runFlat = async dryRun => {
      const p = document.getElementById("org-flat-path").value.trim() || "/";
      const single = document.getElementById("org-flat-single").checked;
      const res = await api("/api/tools/flatten", { method: "POST", json: { driveId: state.activeDriveId, path: p, singleFileOnly: single, dryRun } });
      const out = document.getElementById("org-flat-out");
      if (!res.actions.length) out.textContent = "没有符合条件的可提取子目录。";
      else out.innerHTML = (dryRun ? "计划提取 " + res.actions.length + " 个文件：" : "已提取 " + res.moved + " 个文件并清理 " + res.removedFolders + " 个空目录：") + "<br/>" + res.actions.slice(0, 12).map(a => `<code>${esc(a.srcPath)}</code> → <code>${esc(a.dstPath)}</code>`).join("<br/>");
      if (!dryRun) { toast("扁平化提取完成", "success"); treeCache.clear(); loadFolderTree(); }
    };
    document.getElementById("btn-flat-dry").onclick = () => runFlat(true);
    document.getElementById("btn-flat-run").onclick = () => runFlat(false);

    ws.querySelectorAll("[data-exp]").forEach(b => b.onclick = () => exportFiles(b.dataset.exp));
  }

  // ---------- 6. Upgraded Regex & Episode Batch Rename Modal ----------
  function openEnhancedBatchRename(paths) {
    const { state, api, esc, openModal, closeModal, toast, loadFiles } = CD();
    openModal({
      title: `正则 / 剧集批量重命名 (${paths.length} 项)`,
      wide: true,
      body: `
        <div class="form-grid">
          <div class="form-field"><label>查找文本 / 正则表达式</label><input id="br-find" placeholder="例如：\\[.*?\\] 或 old" /></div>
          <div class="form-field"><label>替换为 (支持 $1 $2 分组)</label><input id="br-rep" placeholder="替换结果" /></div>
          <div class="form-field"><label>添加前缀</label><input id="br-pre" placeholder="例如：2026_" /></div>
          <div class="form-field"><label>添加后缀</label><input id="br-suf" placeholder="例如：_HDR" /></div>
          <div class="form-field"><label>剧集/序号模板 (覆盖查找替换)</label><input id="br-tpl" placeholder="例如：S01E{n} 或 {name}_E{n}" /></div>
          <div class="form-field"><label>起始序号 & 大小写</label>
            <div style="display:flex;gap:6px;">
              <input id="br-start" type="number" min="1" value="1" style="width:80px;" />
              <select id="br-case" style="flex:1;"><option value="">保持大小写</option><option value="lower">全部小写</option><option value="upper">全部大写</option><option value="title">首字母大写</option></select>
            </div>
          </div>
          <div class="form-field full" style="flex-direction:row;gap:18px;align-items:center;">
            <label style="display:flex;align-items:center;gap:6px;cursor:pointer;"><input type="checkbox" id="br-regex" style="width:16px;height:16px;" /> 启用正则 (Regex)</label>
            <label style="display:flex;align-items:center;gap:6px;cursor:pointer;"><input type="checkbox" id="br-ads" style="width:16px;height:16px;" /> 一键清理广告标签 ([xxx] / 域名)</label>
          </div>
        </div>
        <div id="br-preview" class="hash-box" style="margin-top:12px;max-height:180px;overflow:auto;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">取消</button>
        <button class="btn btn-primary" id="br-apply">执行重命名</button>
      `,
    });

    const payload = dryRun => ({
      driveId: state.activeDriveId,
      paths,
      find: document.getElementById("br-find").value,
      replace: document.getElementById("br-rep").value,
      prefix: document.getElementById("br-pre").value,
      suffix: document.getElementById("br-suf").value,
      template: document.getElementById("br-tpl").value,
      startNumber: parseInt(document.getElementById("br-start").value || "1", 10),
      padWidth: 2,
      useRegex: document.getElementById("br-regex").checked,
      cleanAds: document.getElementById("br-ads").checked,
      caseMode: document.getElementById("br-case").value,
      dryRun,
    });

    let tmr = null;
    const refreshDiff = () => {
      clearTimeout(tmr);
      tmr = setTimeout(async () => {
        try {
          const res = await api("/api/files/batch-rename", { method: "POST", json: payload(true) });
          document.getElementById("br-preview").innerHTML = (res.diffs || []).map(d =>
            `${esc(d.oldName)}  →  <strong style="color:var(--primary);">${esc(d.newName)}</strong>`
          ).join("<br/>");
        } catch (err) {
          document.getElementById("br-preview").textContent = "规则错误: " + err.message;
        }
      }, 140);
    };
    ["br-find", "br-rep", "br-pre", "br-suf", "br-tpl", "br-start", "br-case", "br-regex", "br-ads"].forEach(id => {
      const el = document.getElementById(id);
      if (el) { el.oninput = refreshDiff; el.onchange = refreshDiff; }
    });
    refreshDiff();

    document.getElementById("br-apply").onclick = async () => {
      try {
        await api("/api/files/batch-rename", { method: "POST", json: payload(false) });
        closeModal();
        state.selected.clear();
        toast("批量重命名完成", "success");
        loadFiles();
      } catch (err) { toast(err.message, "error"); }
    };
  }

  // ---------- 7. Preview Modal Enhancements (External Players + Auto Same-Folder Subtitles + Offset) ----------
  async function enhancePreviewModal(entry) {
    const { state, api, esc, TOKEN, toast } = CD();
    if (entry.category !== "video") return;
    const toolbar = document.querySelector(".preview-toolbar");
    if (!toolbar) return;

    const extBar = document.createElement("div");
    extBar.className = "ext-player-bar";
    extBar.innerHTML = `
      <strong>外部播放器：</strong>
      <button class="btn btn-sm btn-tonal" data-ep="potplayer">PotPlayer</button>
      <button class="btn btn-sm btn-tonal" data-ep="mpv">MPV</button>
      <button class="btn btn-sm btn-tonal" data-ep="vlc">VLC</button>
      <button class="btn btn-sm btn-tonal" data-ep="iina">IINA</button>
      <button class="btn btn-sm btn-tonal" data-ep="nplayer">nPlayer</button>
      <button class="btn btn-sm btn-tonal" id="ep-copy-url">🔗 复制直链</button>
      <span id="ep-sub-wrap" style="margin-left:auto;display:inline-flex;gap:5px;align-items:center;"></span>
    `;
    toolbar.after(extBar);

    extBar.querySelectorAll("[data-ep]").forEach(b => {
      b.onclick = () => launchExternalPlayer(b.dataset.ep, state.activeDriveId, entry.path);
    });
    document.getElementById("ep-copy-url").onclick = () => copyStreamURL(state.activeDriveId, entry.path);

    // Auto-discover same-folder .vtt/.srt/.ass/.ssa subtitles
    try {
      const res = await api("/api/subtitles?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=" + encodeURIComponent(entry.path));
      const subs = res.subtitles || [];
      if (!subs.length) return;
      let offsetMs = 0;
      const wrap = document.getElementById("ep-sub-wrap");
      wrap.innerHTML = `
        <select id="ep-sub-sel" class="select-pill sm">
          <option value="">同目录字幕 (${subs.length})</option>
          ${subs.map(s => `<option value="${esc(s.path)}">${esc(s.name)}</option>`).join("")}
        </select>
        <button class="btn btn-sm btn-tonal" id="ep-sub-minus" title="字幕提前 0.5 秒">-0.5s</button>
        <button class="btn btn-sm btn-tonal" id="ep-sub-plus" title="字幕延后 0.5 秒">+0.5s</button>
      `;
      const applySub = () => {
        const subPath = document.getElementById("ep-sub-sel").value;
        const vid = document.getElementById("pv-video");
        if (!vid || !subPath) return;
        vid.querySelectorAll("track[data-cloud-sub]").forEach(t => t.remove());
        const track = document.createElement("track");
        track.kind = "subtitles";
        track.label = subPath.split("/").pop() + (offsetMs ? " (" + (offsetMs > 0 ? "+" : "") + (offsetMs / 1000) + "s)" : "");
        track.default = true;
        track.dataset.cloudSub = "1";
        track.src = "/api/subtitle/vtt?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=" + encodeURIComponent(subPath) + "&offsetMs=" + offsetMs + "&token=" + encodeURIComponent(TOKEN);
        vid.appendChild(track);
        toast("已挂载字幕" + (offsetMs ? " (偏移 " + (offsetMs / 1000) + "s)" : ""), "success");
      };
      document.getElementById("ep-sub-sel").onchange = () => { offsetMs = 0; applySub(); };
      document.getElementById("ep-sub-minus").onclick = () => { offsetMs -= 500; applySub(); };
      document.getElementById("ep-sub-plus").onclick = () => { offsetMs += 500; applySub(); };
    } catch {}
  }

  // ---------- 8. Remote URL Download Modal ----------
  function openRemoteURLModal() {
    const { state, api, esc, openModal, closeModal, toast, pollTransfers } = CD();
    openModal({
      title: "🔗 远程 URL 直链抓取到网盘",
      body: `
        <div class="form-grid">
          <div class="form-field full"><label>公开 HTTP/HTTPS 下载链接</label><input id="ru-url" placeholder="https://example.com/file.zip" /></div>
          <div class="form-field"><label>保存到云端目录</label><input id="ru-dir" value="${esc(state.currentPath)}" /></div>
          <div class="form-field"><label>自定义文件名 (可选)</label><input id="ru-name" placeholder="留空自动识别" /></div>
        </div>
        <p style="font-size:12px;color:var(--text-3);margin-top:8px;">安全保护：自动拦截本机与内网元数据地址 (SSRF 防护)，抓取完成后将通过传输队列写入目标网盘。</p>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">取消</button>
        <button class="btn btn-primary" id="ru-go">开始抓取</button>
      `,
    });
    document.getElementById("ru-go").onclick = async () => {
      const btn = document.getElementById("ru-go");
      btn.disabled = true;
      btn.textContent = "抓取中...";
      try {
        await api("/api/transfers/remote-url", {
          method: "POST",
          json: {
            driveId: state.activeDriveId,
            targetDir: document.getElementById("ru-dir").value.trim() || "/",
            url: document.getElementById("ru-url").value.trim(),
            fileName: document.getElementById("ru-name").value.trim(),
          },
        });
        closeModal();
        toast("远程文件已加入上传队列", "success");
        pollTransfers();
      } catch (err) {
        toast("抓取失败: " + err.message, "error");
        btn.disabled = false;
        btn.textContent = "开始抓取";
      }
    };
  }

  // ---------- 9. Ctrl+K Command Palette ----------
  function openCommandPalette() {
    const { state, openModal, closeModal, loadActiveView } = CD();
    const cmds = [
      { label: "🎬 切换为影视海报墙视图", kbd: "Poster", fn: () => { state.view = "files"; state.viewMode = "poster"; document.querySelectorAll(".view-btn").forEach(b => b.classList.toggle("active", b.dataset.mode === "poster")); loadActiveView(); } },
      { label: "🧹 打开重复文件查重", kbd: "Dup", fn: () => { state.view = "duplicates"; loadActiveView(); } },
      { label: "📊 打开空间占用分析", kbd: "Stats", fn: () => { state.view = "storage"; loadActiveView(); } },
      { label: "✨ 打开空目录清理 / 扁平化 / 导出", kbd: "Tools", fn: () => { state.view = "organizer"; loadActiveView(); } },
      { label: "🔗 远程 URL 链接抓取到网盘", kbd: "URL", fn: () => openRemoteURLModal() },
      { label: "🎬 导出当前目录为 .m3u 播放列表", kbd: "M3U", fn: () => exportFiles("m3u") },
      { label: "🌓 切换深色 / 浅色主题", kbd: "Theme", fn: () => document.getElementById("btn-theme-toggle").click() },
      { label: "🔐 打开加密保险箱", kbd: "Vault", fn: () => { state.view = "vault"; loadActiveView(); } },
      { label: "⚙️ 打开系统设置", kbd: "Settings", fn: () => { state.view = "settings"; loadActiveView(); } },
    ];
    openModal({
      title: "⌘ 命令面板 (Ctrl+K)",
      body: `
        <input id="cmd-filter" placeholder="输入关键词快速直达功能..." style="width:100%;height:38px;border-radius:10px;border:1px solid var(--primary);background:var(--surface-2);color:var(--text);padding:0 12px;margin-bottom:10px;outline:none;" autofocus />
        <div id="cmd-list"></div>
      `,
      footer: "",
    });
    const renderList = q => {
      const box = document.getElementById("cmd-list");
      const filtered = cmds.filter(c => c.label.toLowerCase().includes(q.toLowerCase()));
      box.innerHTML = filtered.map((c, idx) => `<button class="cmd-item" data-cmd-idx="${idx}"><span>${c.label}</span><span class="cmd-kbd">${c.kbd}</span></button>`).join("");
      box.querySelectorAll(".cmd-item").forEach(b => {
        b.onclick = () => { closeModal(); filtered[parseInt(b.dataset.cmdIdx, 10)].fn(); };
      });
    };
    renderList("");
    document.getElementById("cmd-filter").oninput = e => renderList(e.target.value);
  }

  // ---------- 10. Context Menu, Space QuickLook, Arrow Stepping & Wiring ----------
  window.__CD_V11 = {
    async handleView(view, ws) {
      if (view === "duplicates") await renderDuplicatesView(ws);
      else if (view === "storage") await renderStorageView(ws);
      else if (view === "organizer") renderOrganizerView(ws);
    },
    renderPosterWall,
    openBatchRenameModal: openEnhancedBatchRename,
    enhancePreviewModal,
    extendContextMenu(items, entry, paths) {
      const { state } = CD();
      if (entry.category === "video") {
        items.splice(1, 0,
          { label: "📺 用 PotPlayer 播放", fn: () => launchExternalPlayer("potplayer", state.activeDriveId, entry.path) },
          { label: "🎞️ 用 MPV / VLC 播放", fn: () => launchExternalPlayer("mpv", state.activeDriveId, entry.path) },
          { label: "🔗 复制直链地址", fn: () => copyStreamURL(state.activeDriveId, entry.path) },
        );
      }
      items.push({ label: "📋 导出所选为 .m3u 播放列表", fn: () => exportFiles("m3u", paths) });
    },
  };

  document.getElementById("btn-remote-url")?.addEventListener("click", openRemoteURLModal);
  document.getElementById("btn-cmd-palette")?.addEventListener("click", openCommandPalette);
  document.getElementById("btn-tree-refresh")?.addEventListener("click", () => { treeCache.clear(); loadFolderTree(); });

  document.addEventListener("keydown", e => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
      e.preventDefault();
      openCommandPalette();
      return;
    }
    if (["INPUT", "TEXTAREA", "SELECT"].includes(document.activeElement?.tagName)) return;
    const cd = CD();
    if (!cd) return;
    const modalOpen = !document.getElementById("modal-backdrop").classList.contains("hidden");
    // Space QuickLook
    if (e.code === "Space" && cd.state.view === "files") {
      e.preventDefault();
      if (modalOpen) { cd.closeModal(); return; }
      const firstPath = Array.from(cd.state.selected)[0];
      const entry = cd.state.items.find(x => x.path === firstPath);
      if (entry && !entry.isDir) cd.openPreviewModal(entry, false);
    }
    // Left/Right arrow stepping inside Preview Modal
    if (modalOpen && (e.key === "ArrowLeft" || e.key === "ArrowRight") && cd.state.view === "files") {
      const filesOnly = cd.state.items.filter(x => !x.isDir);
      const curPath = Array.from(cd.state.selected)[0];
      const idx = filesOnly.findIndex(x => x.path === curPath);
      if (idx >= 0 && filesOnly.length > 1) {
        const nextIdx = (idx + (e.key === "ArrowRight" ? 1 : -1) + filesOnly.length) % filesOnly.length;
        const next = filesOnly[nextIdx];
        cd.state.selected.clear();
        cd.state.selected.add(next.path);
        cd.openPreviewModal(next, false);
      }
    }
  });

  // Initial folder tree load after bootstrap settles
  setTimeout(loadFolderTree, 700);
})();
