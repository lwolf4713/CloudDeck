(() => {
  "use strict";

  const CD = () => window.__CD;

  async function launchExternalPlayer(player, driveId, filePath) {
    try{await CD().api("/api/player/open",{method:"POST",json:{player,driveId,path:filePath}});CD().toast("External application launched","success");}
    catch(e){CD().toast(e.message,"error");}
  }

  async function copyStreamURL(driveId, filePath) {
    let url="";
    try {
      url=(await CD().api("/api/media/link",{method:"POST",json:{driveId,path:filePath}})).url;
      await navigator.clipboard.writeText(url);
      CD().toast("Direct link copied to clipboard", "success");
    } catch {
      CD().toast(url?"Direct URL: " + url:"Could not create media link", "info");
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
      if (!resp.ok) throw new Error("Export failed");
      const blob = await resp.blob();
      const a = document.createElement("a");
      a.href = URL.createObjectURL(blob);
      const extMap = { m3u: "m3u", csv: "csv", md: "md", txt: "txt" };
      a.download = "clouddeck-export." + (extMap[format] || "txt");
      document.body.appendChild(a);
      a.click();
      a.remove();
      toast("Exported ." + (extMap[format] || "txt") + " List", "success");
    } catch (err) {
      toast(err.message, "error");
    }
  }

  // ---------- 1. Collapsible Sidebar Folder Tree ----------
  const treeExpansions=new Map();
  const treeCache = new Map();
  let treeSeq=0;

  async function loadFolderTree() {
    const container = document.getElementById("folder-tree");
    if (!container || !CD()) return;
    const { state, api, esc, navigateTo } = CD();
    if (!state.activeDriveId) return;
    const driveId=state.activeDriveId,seq=++treeSeq;
    if(!treeExpansions.has(driveId))treeExpansions.set(driveId,new Set(["/"]));
    const expandedTree=treeExpansions.get(driveId);
    async function fetchChildren(p) {
      const key = driveId + ":" + p;
      const cache=treeCache.get(key);
      if(cache&&Date.now()-cache.at<15000)return cache.items;
      try {
        const res = await api("/api/tree?driveId=" + encodeURIComponent(driveId) + "&path=" + encodeURIComponent(p));
        treeCache.set(key, {at:Date.now(),items:res.folders||[]});
        return res.folders || [];
      } catch { return []; }
    }

    async function renderNode(p, label) {
      const isOpen = expandedTree.has(p);
      const isActive = state.activeDriveId===driveId && state.view === "files" && state.currentPath === p;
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

    const html=await renderNode("/", "Root");
    if(seq!==treeSeq||state.activeDriveId!==driveId)return;
    container.innerHTML=html;
    container.querySelectorAll("[data-tree-toggle]").forEach(el => {
      el.onclick = e => {
        e.stopPropagation();
        if(state.activeDriveId!==driveId)return;
        const tp = el.dataset.treeToggle;
        if (expandedTree.has(tp)) expandedTree.delete(tp); else expandedTree.add(tp);
        loadFolderTree();
      };
    });
    container.querySelectorAll("[data-tree-path]").forEach(el => {
      el.onclick = () => {
        if(state.activeDriveId!==driveId)return;
        const tp = el.dataset.treePath;
        expandedTree.add(tp);
        navigateTo(tp);
        loadFolderTree();
      };
    });
  }

  // ---------- 2. Media Poster Wall View (115Master-inspired) ----------
  function renderPosterWall(ws,visible) {
    const { state, esc, fmtBytes, fileIcon, thumbURL, openEntry, openPreviewModal } = CD();
    if (!state.items.length) {
      ws.innerHTML = '<div class="empty-state"><div class="ic">🎬</div><div class="title">No media in this folder</div></div>';
      return;
    }
    ws.innerHTML = `<div class="poster-grid">
      ${(visible||state.items).map(it => {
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
              <button class="btn btn-sm btn-primary" data-p-open="${esc(it.path)}">${it.isDir ? "📂 Open" : "▶ Play"}</button>
              ${it.category === "video" ? `<button class="btn btn-sm btn-tonal" data-p-pot="${esc(it.path)}" title="with PotPlayer Play">📺 Pot</button>
              <button class="btn btn-sm btn-tonal" data-p-mpv="${esc(it.path)}" title="with MPV Play">MPV</button>` : ""}
            </div>
          </div>
          <div class="poster-info">
            <div class="poster-title" title="${esc(it.name)}">${esc(title)}</div>
            <div class="poster-sub">
              <span>${m.year ? m.year + " · " : ""}${it.isDir ? "Folder" : fmtBytes(it.size)}</span>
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
          <div class="panel-title">🧹 Find and clean duplicates</div>
          <div class="panel-sub">By SHA-256 exact hash or“Filename+Size”quick scan, Keep selected copies and recycle the rest</div>
        </div>
        <div style="display:flex;gap:8px;align-items:center;">
          <select id="dup-mode" class="select-pill">
            <option value="hash">Exact hash (Size+SHA256)</option>
            <option value="name_size">Quick match (Filename+Size)</option>
          </select>
          <button class="btn btn-primary" id="btn-dup-scan">🔍 Start scan</button>
        </div>
      </div>
      <div id="dup-body">
        ${!dupReport ? '<div class="card"><div class="empty-state"><div class="ic">🧹</div><div class="title">Click the top-right“Start scan”to find duplicate files</div><div>Safety first: Cleanup uses the recycle bin where supported, with recovery available</div></div></div>' : renderDupReportHTML()}
      </div>
    `;

    document.getElementById("btn-dup-scan").onclick = async () => {
      const mode = document.getElementById("dup-mode").value;
      document.getElementById("dup-body").innerHTML = '<div class="card"><div class="empty-state"><div class="ic">⏳</div><div class="title">Scanning and comparing duplicate files...</div></div></div>';
      try {
        dupReport = await api("/api/tools/duplicates?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=/&mode=" + encodeURIComponent(mode));
        dupSelected.clear();
        renderDuplicatesView(ws);
      } catch (err) { toast("Duplicate scan failed: " + err.message, "error"); }
    };

    if (dupReport) bindDupEvents(ws);
  }

  function renderDupReportHTML() {
    const { esc, fmtBytes, fmtDate } = CD();
    const r = dupReport;
    if (!r.groups || !r.groups.length) {
      return `<div class="card"><div class="empty-state"><div class="ic">✅</div><div class="title">No duplicate files found</div><div>Scanned ${r.scannedFiles} files per batch, No duplicate matches!</div></div></div>`;
    }
    return `
      <div class="stat-grid">
        <div class="stat-card"><div class="stat-label">Scanned files</div><div class="stat-val">${r.scannedFiles}</div></div>
        <div class="stat-card"><div class="stat-label">Duplicate groups</div><div class="stat-val">${r.groups.length}</div></div>
        <div class="stat-card"><div class="stat-label">Extra copies</div><div class="stat-val">${r.duplicateFiles}</div></div>
        <div class="stat-card"><div class="stat-label">Potential space savings</div><div class="stat-val" style="color:var(--primary);">${fmtBytes(r.reclaimableBytes)}</div></div>
      </div>
      <div style="display:flex;gap:8px;margin-bottom:12px;flex-wrap:wrap;align-items:center;">
        <button class="btn btn-sm btn-tonal" id="dup-keep-newest">✨ Smart select (Keep newest)</button>
        <button class="btn btn-sm btn-tonal" id="dup-keep-shortest">✨ Smart select (Keep shortest path)</button>
        <button class="btn btn-sm btn-tonal" id="dup-clear">Clear selection</button>
        <button class="btn btn-sm btn-danger" id="dup-delete" style="margin-left:auto;">🗑️ Move to recycle bin (Selected ${dupSelected.size})</button>
      </div>
      ${r.groups.map((g, gi) => `
        <div class="card" style="padding:12px 14px;">
          <div style="display:flex;justify-content:space-between;margin-bottom:8px;font-size:13px;">
            <strong>groups #${gi + 1} · Single file ${fmtBytes(g.size)} (total ${g.items.length} copies)</strong>
            <span style="color:var(--primary);font-weight:600;">Reclaimable ${fmtBytes(g.reclaimable)}</span>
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
        if (btn) btn.textContent = "🗑️ Move to recycle bin (Selected " + dupSelected.size + ")";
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
      if (!dupSelected.size) { toast("Select the copies to remove first", "error"); return; }
      await api("/api/files/delete", { method: "POST", json: { driveId: state.activeDriveId, paths: Array.from(dupSelected), permanent: false } });
      toast("Recycled " + dupSelected.size + " duplicate copies to the recycle bin", "success");
      dupReport = null;
      dupSelected.clear();
      renderDuplicatesView(ws);
    };
  }

  // ---------- 4. Storage Space Analyzer View ----------
  async function renderStorageView(ws) {
    const { state, api, esc, fmtBytes, navigateTo, toast } = CD();
    ws.innerHTML = '<div class="empty-state"><div class="ic">📊</div><div class="title">Analyzing drive storage...</div></div>';
    try {
      const data = await api("/api/tools/storage?driveId=" + encodeURIComponent(state.activeDriveId) + "&path=/");
      const catNames = { video: "🎬 Videos", image: "🖼️ Images", doc: "📄 Documents", archive: "📦 Archives", audio: "🎵 Audio", other: "📃 Other" };
      ws.innerHTML = `
        <div class="panel-header">
          <div>
            <div class="panel-title">📊 Storage analyzer</div>
            <div class="panel-sub">Find large folders and storage by file type</div>
          </div>
          <button class="btn btn-tonal" id="btn-st-rescan">↻ Analyze again</button>
        </div>
        <div class="stat-grid">
          <div class="stat-card"><div class="stat-label">Total occupied space</div><div class="stat-val" style="color:var(--primary);">${fmtBytes(data.totalSize)}</div></div>
          <div class="stat-card"><div class="stat-label">Total files</div><div class="stat-val">${data.totalFiles}</div></div>
          <div class="stat-card"><div class="stat-label">Total folders</div><div class="stat-val">${data.totalFolders}</div></div>
          <div class="stat-card"><div class="stat-label">Largest file</div><div class="stat-val">${data.topFiles && data.topFiles[0] ? fmtBytes(data.topFiles[0].size) : "0 B"}</div></div>
        </div>
        <div class="card">
          <div class="card-title">Storage by file type</div>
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
            <div class="card-title">📁 Top Large folders (Click to open)</div>
            <table class="file-table compact">
              <thead><tr><th>Path</th><th>File count</th><th>Used</th></tr></thead>
              <tbody>
                ${(data.topFolders || []).map(f => `<tr data-jump="${esc(f.path)}">
                  <td><strong>${esc(f.path)}</strong></td><td>${f.fileCount}</td><td>${fmtBytes(f.size)}</td>
                </tr>`).join("") || '<tr><td colspan="3" style="text-align:center;color:var(--text-3);">No subfolders</td></tr>'}
              </tbody>
            </table>
          </div>
          <div class="card">
            <div class="card-title">📄 Top Large files</div>
            <table class="file-table compact">
              <thead><tr><th>Filename</th><th>Size</th></tr></thead>
              <tbody>
                ${(data.topFiles || []).map(f => `<tr>
                  <td title="${esc(f.path)}">${esc(f.name)}</td><td style="white-space:nowrap;">${fmtBytes(f.size)}</td>
                </tr>`).join("") || '<tr><td colspan="2" style="text-align:center;color:var(--text-3);">No files</td></tr>'}
              </tbody>
            </table>
          </div>
        </div>
      `;
      document.getElementById("btn-st-rescan").onclick = () => renderStorageView(ws);
      ws.querySelectorAll("[data-jump]").forEach(tr => tr.onclick = () => navigateTo(tr.dataset.jump));
    } catch (err) { toast("Storage analysis failed: " + err.message, "error"); }
  }

  // ---------- 5. Organizer & Export View (Empty Cleaner, Flatten, Export List) ----------
  function renderOrganizerView(ws) {
    const { state, api, esc, toast } = CD();
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">✨ Organize and batch export</div>
          <div class="panel-sub">Inspired by 115 popular tools: Empty folder cleanup, Flatten subfolders and export playlists/Export file list</div>
        </div>
      </div>
      <div class="card">
        <div class="card-title">🧹 Empty folder cleanup</div>
        <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;">
          <input id="org-empty-path" value="${esc(state.currentPath)}" style="flex:1;height:36px;border-radius:10px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);padding:0 12px;" />
          <button class="btn btn-tonal" id="btn-empty-dry">🔍 Preview scan</button>
          <button class="btn btn-danger" id="btn-empty-run">🗑️ Clean empty folders</button>
        </div>
        <div id="org-empty-out" style="font-size:12.5px;color:var(--text-2);"></div>
      </div>

      <div class="card">
        <div class="card-title">📤 Flatten subfolders (Move files from subfolders into their parent)</div>
        <div style="display:flex;gap:8px;align-items:center;margin-bottom:10px;flex-wrap:wrap;">
          <input id="org-flat-path" value="${esc(state.currentPath)}" style="flex:1;min-width:200px;height:36px;border-radius:10px;border:1px solid var(--border);background:var(--surface-2);color:var(--text);padding:0 12px;" />
          <label style="display:flex;align-items:center;gap:5px;font-size:13px;"><input type="checkbox" id="org-flat-single" checked /> Only subfolders containing one file</label>
          <button class="btn btn-tonal" id="btn-flat-dry">🔍 Preview flattening</button>
          <button class="btn btn-primary" id="btn-flat-run">▶ Flatten</button>
        </div>
        <div id="org-flat-out" style="font-size:12.5px;color:var(--text-2);"></div>
      </div>

      <div class="card">
        <div class="card-title">📋 Export current folder file list / Playlist</div>
        <div style="display:flex;gap:8px;flex-wrap:wrap;">
          <button class="btn btn-primary" data-exp="m3u">🎬 Export .m3u Playlist (PotPlayer/VLC/MPV)</button>
          <button class="btn btn-tonal" data-exp="md">📝 Export Markdown List</button>
          <button class="btn btn-tonal" data-exp="csv">📊 Export CSV Table</button>
          <button class="btn btn-tonal" data-exp="txt">📃 Export plain text paths</button>
        </div>
      </div>
    `;

    const runEmpty = async dryRun => {
      const p = document.getElementById("org-empty-path").value.trim() || "/";
      const res = await api("/api/tools/clean-empty", { method: "POST", json: { driveId: state.activeDriveId, path: p, dryRun } });
      const out = document.getElementById("org-empty-out");
      if (!res.emptyFolders.length) out.textContent = "✅ No empty folders found. ";
      else out.innerHTML = (dryRun ? "Found " + res.emptyFolders.length + " empty folders: " : "Moved to recycle bin " + res.removed + " empty folders: ") + "<br/><code>" + res.emptyFolders.map(esc).join("</code>, <code>") + "</code>";
      if (!dryRun) { toast("Empty folder cleanup complete", "success"); treeCache.clear(); loadFolderTree(); }
    };
    document.getElementById("btn-empty-dry").onclick = () => runEmpty(true);
    document.getElementById("btn-empty-run").onclick = () => runEmpty(false);

    const runFlat = async dryRun => {
      const p = document.getElementById("org-flat-path").value.trim() || "/";
      const single = document.getElementById("org-flat-single").checked;
      const res = await api("/api/tools/flatten", { method: "POST", json: { driveId: state.activeDriveId, path: p, singleFileOnly: single, dryRun } });
      const out = document.getElementById("org-flat-out");
      if (!res.actions.length) out.textContent = "No matching subfolders to flatten. ";
      else out.innerHTML = (dryRun ? "Planned moves " + res.actions.length + " files per batch: " : "Moved " + res.moved + " files and cleaned " + res.removedFolders + " empty folders: ") + "<br/>" + res.actions.slice(0, 12).map(a => `<code>${esc(a.srcPath)}</code> → <code>${esc(a.dstPath)}</code>`).join("<br/>");
      if (!dryRun) { toast("Flattening complete", "success"); treeCache.clear(); loadFolderTree(); }
    };
    document.getElementById("btn-flat-dry").onclick = () => runFlat(true);
    document.getElementById("btn-flat-run").onclick = () => runFlat(false);

    ws.querySelectorAll("[data-exp]").forEach(b => b.onclick = () => exportFiles(b.dataset.exp));
  }

  // ---------- 6. Upgraded Regex & Episode Batch Rename Modal ----------
  function openEnhancedBatchRename(paths) {
    const { state, api, esc, openModal, closeModal, toast, loadFiles } = CD();
    openModal({
      title: `Regex / Batch episode rename (${paths.length} items)`,
      wide: true,
      body: `
        <div class="form-grid">
          <div class="form-field"><label>Find text / Regular expression</label><input id="br-find" placeholder="e.g.: \\[.*?\\] or old" /></div>
          <div class="form-field"><label>Replace with (Supports $1 $2 Group)</label><input id="br-rep" placeholder="Replacement" /></div>
          <div class="form-field"><label>Add prefix</label><input id="br-pre" placeholder="e.g.: 2026_" /></div>
          <div class="form-field"><label>Add suffix</label><input id="br-suf" placeholder="e.g.: _HDR" /></div>
          <div class="form-field"><label>Episodes/Sequence template (Overrides find and replace)</label><input id="br-tpl" placeholder="e.g.: S01E{n} or {name}_E{n}" /></div>
          <div class="form-field"><label>Start number & Letter case</label>
            <div style="display:flex;gap:6px;">
              <input id="br-start" type="number" min="1" value="1" style="width:80px;" />
              <select id="br-case" style="flex:1;"><option value="">Keep case</option><option value="lower">Lowercase</option><option value="upper">Uppercase</option><option value="title">Title case</option></select>
            </div>
          </div>
          <div class="form-field full" style="flex-direction:row;gap:18px;align-items:center;">
            <label style="display:flex;align-items:center;gap:6px;cursor:pointer;"><input type="checkbox" id="br-regex" style="width:16px;height:16px;" /> Enable regex (Regex)</label>
            <label style="display:flex;align-items:center;gap:6px;cursor:pointer;"><input type="checkbox" id="br-ads" style="width:16px;height:16px;" /> Remove advertising tags ([xxx] / Domain)</label>
          </div>
        </div>
        <div id="br-preview" class="hash-box" style="margin-top:12px;max-height:180px;overflow:auto;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">Cancel</button>
        <button class="btn btn-primary" id="br-apply">Rename</button>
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
          document.getElementById("br-preview").textContent = "Rule error: " + err.message;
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
        toast("Batch rename complete", "success");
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
      <strong>External player: </strong>
      <button class="btn btn-sm btn-tonal" data-ep="potplayer">PotPlayer</button>
      <button class="btn btn-sm btn-tonal" data-ep="mpv">MPV</button>
      <button class="btn btn-sm btn-tonal" data-ep="vlc">VLC</button>
      
      
      <button class="btn btn-sm btn-tonal" id="ep-copy-url">🔗 Copy direct URL</button>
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
          <option value="">Subtitles in folder (${subs.length})</option>
          ${subs.map(s => `<option value="${esc(s.path)}">${esc(s.name)}</option>`).join("")}
        </select>
        <button class="btn btn-sm btn-tonal" id="ep-sub-minus" title="Subtitle earlier 0.5 sec">-0.5s</button>
        <button class="btn btn-sm btn-tonal" id="ep-sub-plus" title="Subtitle later 0.5 sec">+0.5s</button>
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
        toast("Loaded subtitle" + (offsetMs ? " (Offset " + (offsetMs / 1000) + "s)" : ""), "success");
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
      title: "🔗 Remote URL Fetch direct URL to drive",
      body: `
        <div class="form-grid">
          <div class="form-field full"><label>Public HTTP/HTTPS Download link</label><input id="ru-url" placeholder="https://example.com/file.zip" /></div>
          <div class="form-field"><label>Save to destination folder</label><input id="ru-dir" value="${esc(state.currentPath)}" /></div>
          <div class="form-field"><label>Custom filename (optional)</label><input id="ru-name" placeholder="Leave blank to auto-detect" /></div>
        </div>
        <p style="font-size:12px;color:var(--text-3);margin-top:8px;">Safety: Blocks local and internal metadata addresses (SSRF protection), After fetching, the file is queued for upload to the destination drive. </p>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">Cancel</button>
        <button class="btn btn-primary" id="ru-go">Start fetch</button>
      `,
    });
    document.getElementById("ru-go").onclick = async () => {
      const btn = document.getElementById("ru-go");
      btn.disabled = true;
      btn.textContent = "Fetching...";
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
        toast("Remote file queued for upload", "success");
        pollTransfers();
      } catch (err) {
        toast("Fetch failed: " + err.message, "error");
        btn.disabled = false;
        btn.textContent = "Start fetch";
      }
    };
  }

  // ---------- 9. Ctrl+K Command Palette ----------
  function openCommandPalette() {
    const { state, openModal, closeModal, loadActiveView } = CD();
    const cmds = [
      { label: "🎬 Switch to poster wall", kbd: "Poster", fn: () => { state.view = "files"; state.viewMode = "poster"; document.querySelectorAll(".view-btn").forEach(b => b.classList.toggle("active", b.dataset.mode === "poster")); loadActiveView(); } },
      { label: "🧹 Open duplicate finder", kbd: "Dup", fn: () => { state.view = "duplicates"; loadActiveView(); } },
      { label: "📊 Open storage analyzer", kbd: "Stats", fn: () => { state.view = "storage"; loadActiveView(); } },
      { label: "✨ Open empty folder cleanup / Flatten / Export", kbd: "Tools", fn: () => { state.view = "organizer"; loadActiveView(); } },
      { label: "🔗 Remote URL Fetch URL to drive", kbd: "URL", fn: () => openRemoteURLModal() },
      { label: "🎬 Export current folder as .m3u Playlist", kbd: "M3U", fn: () => exportFiles("m3u") },
      { label: "🌓 Toggle dark / light theme", kbd: "Theme", fn: () => document.getElementById("btn-theme-toggle").click() },
      { label: "🔐 Open vault", kbd: "Vault", fn: () => { state.view = "vault"; loadActiveView(); } },
      { label: "⚙️ Open settings", kbd: "Settings", fn: () => { state.view = "settings"; loadActiveView(); } },
    ];
    openModal({
      title: "⌘ Command palette (Ctrl+K)",
      body: `
        <input id="cmd-filter" placeholder="Type to find commands..." style="width:100%;height:38px;border-radius:10px;border:1px solid var(--primary);background:var(--surface-2);color:var(--text);padding:0 12px;margin-bottom:10px;outline:none;" autofocus />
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
    renderPosterWall, refreshFolderTree:loadFolderTree,
    openBatchRenameModal: openEnhancedBatchRename,
    enhancePreviewModal,
    extendContextMenu(items, entry, paths) {
      const { state } = CD();
      if (entry.category === "video") {
        items.splice(1, 0,
          { label: "📺 with PotPlayer Play", fn: () => launchExternalPlayer("potplayer", state.activeDriveId, entry.path) },
          { label: "🎞️ with MPV / VLC Play", fn: () => launchExternalPlayer("mpv", state.activeDriveId, entry.path) },
          { label: "🔗 Copy direct URL", fn: () => copyStreamURL(state.activeDriveId, entry.path) },
        );
      }
      items.push({ label: "📋 Export selected as .m3u Playlist", fn: () => exportFiles("m3u", paths) });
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
