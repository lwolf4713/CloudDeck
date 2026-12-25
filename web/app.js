(() => {
  "use strict";

  const TOKEN = document.querySelector('meta[name="clouddeck-token"]')?.content || "";

  const state = {
    version: "1.9",
    dashboard: null,
 systemMonitor: null,
    drives: [],
    quotas: {},
    settings: { theme: "light", language: "zh-CN", maxConcurrent: 3, speedLimitKBps: 0, autoLockMinutes: 15 },
    tags: [],
    vault: { initialized: false, unlocked: false, itemCount: 0, autoLockMinutes: 15 },

    activeDriveId: "",
    view: "files",
    currentPath: "/",
    category: "all",
    starredOnly: false,
    tagId: "",
    search: "",
    sortBy: "name",
    sortDir: "asc",
    viewMode: "grid",
    transferTab: "active",

    history: ["/"],
    historyIdx: 0,
    items: [],
    selected: new Set(),
    photoGroups: [],
    allPhotos: [],
    transfersActive: [],
    transfersHistory: [],
    syncTasks: [],
    trashItems: [],
    vaultFiles: [],
    pollTimer: null,
    locatePending: null,
  };

  function esc(str) {
    return String(str ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function fmtBytes(bytes) {
    if (!bytes || bytes <= 0) return "0 B";
    const units = ["B", "KB", "MB", "GB", "TB"];
    let i = 0;
    let v = bytes;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return (v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)) + " " + units[i];
  }

  function fmtDate(iso) {
    if (!iso) return "--";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "--";
    const pad = n => String(n).padStart(2, "0");
    return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  }

  function fileIcon(entry) {
    if (entry.isDir) return "📁";
    switch (entry.category) {
      case "image": return "🖼️";
      case "video": return "🎬";
      case "audio": return "🎵";
      case "doc": return entry.ext === "pdf" ? "📕" : "📄";
      case "archive": return "📦";
      default: return "📃";
    }
  }

  function driveIcon(type) {
    switch (type) {
      case "open115": return "☁️";
      case "webdav": return "🌐";
      case "s3": return "🪣";
      default: return "💾";
    }
  }

  function streamURL(driveId, filePath, download = false) {
    const q = new URLSearchParams({ driveId, path: filePath, token: TOKEN });
    if (download) q.set("download", "1");
    return "/api/stream?" + q.toString();
  }

  function thumbURL(driveId, filePath) {
    const q = new URLSearchParams({ driveId, path: filePath, token: TOKEN });
    return "/api/thumb?" + q.toString();
  }

  async function api(url, opts = {}) {
    const {
      json,
      timeoutMs = 60000,
      signal: callerSignal,
      ...requestOptions
    } = opts;
    const headers = Object.assign(
      { "Authorization": "Bearer " + TOKEN },
      requestOptions.headers || {}
    );
    if (json !== undefined) {
      headers["Content-Type"] = "application/json";
      requestOptions.body = JSON.stringify(json);
    }

    // Every API call gets a bounded lifetime. Preserve caller cancellation as well.
    const controller = new AbortController();
    let timeoutId = null;
    const abortFromCaller = () => controller.abort(callerSignal?.reason);
    if (callerSignal) {
      if (callerSignal.aborted) abortFromCaller();
      else callerSignal.addEventListener("abort", abortFromCaller, { once: true });
    }
    if (Number.isFinite(timeoutMs) && timeoutMs > 0) {
      timeoutId = setTimeout(() => controller.abort(new Error("CloudDeck request timeout")), timeoutMs);
    }

    try {
      const resp = await fetch(url, Object.assign({}, requestOptions, {
        headers,
        signal: controller.signal,
      }));
      const contentType = resp.headers.get("content-type") || "";
      let data = {};
      if (contentType.includes("application/json")) {
        data = await resp.json().catch(() => ({}));
      } else {
        const bodyText = await resp.text().catch(() => "");
        if (bodyText) data = { error: bodyText.slice(0, 500) };
      }
      if (!resp.ok) {
        const err = new Error(window.CLOUDDECK_SYSTEM_MESSAGE(data.error || data.message || ("HTTP " + resp.status))); err.data=data; throw err;
      }
      return data;
    } catch (err) {
      if (controller.signal.aborted && !callerSignal?.aborted) {
        throw new Error("请求超时，请检查网络或网盘服务状态后重试");
      }
      throw err;
    } finally {
      if (timeoutId !== null) clearTimeout(timeoutId);
      callerSignal?.removeEventListener("abort", abortFromCaller);
    }
  }

  function toast(msg, type = "info") {
    const c = document.getElementById("toast-container");
    const el = document.createElement("div");
    el.className = "toast " + type;
    el.textContent = msg;
    c.appendChild(el);
    setTimeout(() => el.remove(), 3200);
  }

  function applyI18n() {
    document.documentElement.lang=state.settings.language==="en"?"en":"zh-CN";
    const dict = (window.CLOUDDECK_I18N && window.CLOUDDECK_I18N[state.settings.language]) || window.CLOUDDECK_I18N["zh-CN"];
    document.querySelectorAll("[data-i18n]").forEach(el => {
      const k = el.getAttribute("data-i18n");
      if (dict[k]) el.textContent = dict[k];
    });
    document.querySelectorAll("[data-i18n-ph]").forEach(el => {
      const k = el.getAttribute("data-i18n-ph");
      if (dict[k]) el.placeholder = dict[k];
    });
  }

  function applyTheme(theme) {
    document.documentElement.setAttribute("data-theme", theme === "dark" ? "dark" : "light");
    const btn = document.getElementById("btn-theme-toggle");
    if (btn) btn.textContent = theme === "dark" ? "☀️" : "🌙";
  }

  async function bootstrap() {
    try {
      const data = await api("/api/bootstrap");
      state.version = data.version || "1.9";
      document.getElementById("brand-version").textContent="v"+state.version;state.desktop=!!data.desktop;
      state.drives = data.drives || [];
      state.quotas = data.quotas || {};quotaChecked.clear();
      state.settings = data.settings || state.settings;
      state.tags = data.tags || [];
      state.vault = data.vault || state.vault;
      if (!state.activeDriveId && state.drives.length > 0) {
        state.activeDriveId = state.drives[0].id;
      }
      applyTheme(state.settings.theme);
      applyI18n();
      renderSidebar();
      loadActiveView();
      pollTransfers(); scheduleUpdateCheck();
    } catch (err) {
      toast("初始化失败: " + err.message, "error");
    }
  }

  const quotaChecked=new Map(),quotaInflight=new Set();
  function renderQuota(){
    const q=state.quotas[state.activeDriveId],pctEl=document.getElementById("quota-pct"),fillEl=document.getElementById("quota-fill"),detEl=document.getElementById("quota-detail");
    if(q&&q.total>0){const pct=Math.min(100,Math.round(q.used/q.total*100));pctEl.textContent=pct+"%";fillEl.style.width=pct+"%";detEl.textContent=`已用 ${fmtBytes(q.used)} / 共 ${fmtBytes(q.total)}`;}
    else{pctEl.textContent="--";fillEl.style.width="0%";detEl.textContent="按需动态容量";}
  }
  async function refreshQuota(){
    const id=state.activeDriveId;if(!id||quotaInflight.has(id)||Date.now()-(quotaChecked.get(id)||0)<60000)return;
    quotaInflight.add(id);
    try{state.quotas[id]=await api("/api/drives/"+encodeURIComponent(id)+"/quota",{timeoutMs:6000});}catch{}finally{quotaInflight.delete(id);quotaChecked.set(id,Date.now());if(id===state.activeDriveId)renderQuota();}
  }
  function renderSidebar() {
    const dl = document.getElementById("drive-list");
    dl.innerHTML = state.drives.map(d => {
      const active = d.id === state.activeDriveId ? "active" : "";
      return `<button class="drive-pill ${active}" data-drive-id="${esc(d.id)}">
        <span>${driveIcon(d.type)}</span>
        <span style="overflow:hidden;text-overflow:ellipsis;white-space:nowrap;">${esc(d.name)}</span>
        <span class="drv-badge">${esc(d.type)}</span>
      </button>`;
    }).join("");

    dl.querySelectorAll(".drive-pill").forEach(btn => {
      btn.addEventListener("click", () => {
        state.activeDriveId = btn.dataset.driveId;
        clearTimeout(searchDebounce);state.view="files"; state.category="all"; state.starredOnly=false; state.tagId="";state.search=""; document.getElementById("search-input").value="";state.locatePending=null;
        state.currentPath = "/";
        state.history = ["/"];
        state.historyIdx = 0;
        state.selected.clear();
        renderSidebar();
        loadActiveView();
      });
      btn.addEventListener("contextmenu", e => {
        e.preventDefault();
        const drv = state.drives.find(x => x.id === btn.dataset.driveId);
        if (!drv) return;
        showContextMenu(e.clientX, e.clientY, [
          { label: "✏️ 编辑网盘", fn: () => openDriveModal(drv) },
          { label: "🗑️ 移除挂载", danger: true, fn: () => deleteDrive(drv.id) },
        ]);
      });
    });

    renderQuota(); refreshQuota();

    const tl = document.getElementById("tag-list");
    tl.innerHTML = state.tags.map(t => {
      const active = state.view === "files" && state.tagId === t.id ? "active" : "";
      return `<button class="tag-chip ${active}" data-tag-id="${esc(t.id)}">
        <span class="tag-dot" style="background:${esc(t.color)}"></span>
        <span>${esc(t.name)}</span>
      </button>`;
    }).join("");
    tl.querySelectorAll(".tag-chip").forEach(btn => {
      btn.addEventListener("click", () => {
        state.view = "files";
        state.category = "all";
        state.starredOnly = false;
        state.tagId = btn.dataset.tagId;
        state.selected.clear();
        updateNavActive();
        renderSidebar();
        loadActiveView();
      });
    });
  }

  function updateNavActive() {
    document.querySelectorAll(".nav-item").forEach(btn => {
      const v = btn.dataset.view;
      const cat = btn.dataset.cat;
      const st = btn.dataset.starred === "1";
      let isActive = false;
      if (state.view === "files" && v === "files") {
        if (state.tagId) isActive = false;
        else if (state.starredOnly) isActive = st;
        else isActive = !st && (cat || "all") === state.category;
      } else {
        isActive = v === state.view;
      }
      btn.classList.toggle("active", isActive);
      if(isActive&&btn.closest("details"))btn.closest("details").open=true;
    });
  }

  async function loadActiveView() {
    if(state.view!=="files")fileController?.abort();
    if(state.view!=="dashboard")dashboardController?.abort();
    document.documentElement.dataset.activeView=state.view;
    updateNavActive();
    updateBatchBar();
    renderBreadcrumbs();
    const ws = document.getElementById("workspace");
    const globalView = ["global", "media"].includes(state.view);
    const readOnlyUpload=state.drives.find(d=>d.id===state.activeDriveId)?.type==="open115";
    for (const id of ["btn-upload", "btn-mkdir", "btn-remote-url"]) {const el=document.getElementById(id);el.disabled=state.view!=="files"||state.category!=="all"||state.starredOnly||!!state.tagId||!!state.search||(readOnlyUpload&&id!=="btn-mkdir");if(id==="btn-upload"||id==="btn-remote-url"){el.title=readOnlyUpload?"115 直连暂不支持上传，请使用已授权的 WebDAV 挂载":id==="btn-upload"?"上传文件":"远程下载";}}
    for(const id of ["btn-back","btn-forward","btn-up"]) document.getElementById(id).disabled=state.view!=="files";
    if (state.view === "dashboard") await loadDashboard();
    else if (globalView) await window.__CD_V17?.handleView(state.view, ws);
    else if(state.view==="automation") await window.__CD_V18?.show(ws);
    else if(state.view==="data") await window.__CD_V19?.show(ws);
    else if(state.view==="platform") await window.__CD_V20?.show(ws);
    else if (state.view === "files") {window.__CD_V11?.refreshFolderTree();await loadFiles();}
    else if (state.view === "photos") await loadPhotos();
    else if (state.view === "transfers") await loadTransfers();
    else if (state.view === "sync") await loadSync();
    else if (state.view === "vault") await loadVault();
    else if (state.view === "trash") await loadTrash();
    else if (state.view === "settings") renderSettings(ws);
    else if (window.__CD_V11 && window.__CD_V11.handleView) await window.__CD_V11.handleView(state.view, ws);
  }

  function renderBreadcrumbs() {
    const bc = document.getElementById("breadcrumbs");
    const drv = state.drives.find(d => d.id === state.activeDriveId);
    const drvName = drv ? drv.name : "网盘";
    if (state.view !== "files") {
      const titles = {
        dashboard: "▦ 总览仪表盘",
 automation:"⚡ 自动化中心",
 data:"▤ 数据管理中心",
 platform:"◇ 平台管理",
 global: "⌕ 全网盘搜索",
 media: "▧ 跨盘媒体中心",
        photos: "🖼️ 云相册时间轴",
        transfers: "⇅ 传输中心",
        sync: "🔄 本地文件夹同步",
        vault: "🔐 加密保险箱",
        trash: "🗑️ 回收站",
        settings: "⚙️ 系统设置",
      };
      bc.innerHTML = `<span class="crumb current">${titles[state.view] || ""}</span>`;
      return;
    }
    if (state.starredOnly) {
      bc.innerHTML = `<span class="crumb current">⭐ 星标收藏</span>`;
      return;
    }
    if (state.tagId) {
      const t = state.tags.find(x => x.id === state.tagId);
      bc.innerHTML = `<span class="crumb current">🏷️ 标签：${esc(t ? t.name : state.tagId)}</span>`;
      return;
    }
    if (state.category !== "all") {
      const cmap = { image: "图片", video: "视频", audio: "音频", doc: "文档", archive: "压缩包" };
      bc.innerHTML = `<span class="crumb current">智能分类：${cmap[state.category] || state.category}</span>`;
      return;
    }
    const segs = state.currentPath.split("/").filter(Boolean);
    let html = `<button class="crumb ${segs.length === 0 ? "current" : ""}" data-path="/">${esc(drvName)}</button>`;
    let acc = "";
    segs.forEach((s, idx) => {
      acc += "/" + s;
      const cur = idx === segs.length - 1 ? "current" : "";
      html += `<span class="crumb-sep">/</span><button class="crumb ${cur}" data-path="${esc(acc)}">${esc(s)}</button>`;
    });
    bc.innerHTML = html;
    bc.querySelectorAll("button.crumb").forEach(b => {
      b.addEventListener("click", () => navigateTo(b.dataset.path));
    });
  }

  function navigateTo(p,focusPath="") {
    state.view = "files";
    state.category = "all";
    state.starredOnly = false;
    state.tagId = "";
    state.search = "";
    document.getElementById("search-input").value = "";
    state.currentPath = p || "/";
    state.locatePending=focusPath?{driveId:state.activeDriveId,path:state.currentPath,file:focusPath}:null;
    state.selected.clear();
    if (state.history[state.historyIdx] !== state.currentPath) {
      state.history = state.history.slice(0, state.historyIdx + 1);
      state.history.push(state.currentPath);
      state.historyIdx = state.history.length - 1;
    }
    return loadActiveView();
  }
  async function openDriveLocation(driveId,dir,file=""){
    if(!state.drives.some(d=>d.id===driveId)){toast("目标网盘已移除，请重新挂载","error");return}
    if(dir.startsWith("/.clouddeck-search")){toast("该 115 搜索结果没有真实目录路径，无法定位","error");return}
    if(state.activeDriveId!==driveId){state.activeDriveId=driveId;state.history=["/"];state.historyIdx=0;}
    renderSidebar(); if(state.viewMode==="poster") state.viewMode="grid";
    await navigateTo(dir,file);
  }
  let fileRequestSeq=0,fileController,filePage=0;const filePageSize=120;
  async function loadFiles() {
    const seq=++fileRequestSeq;fileController?.abort();fileController=new AbortController();filePage=0;
    state.items=[];state.selected.clear();updateBatchBar();
    const ws=document.getElementById("workspace");ws.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> 正在加载文件夹…</div>';
    const q = new URLSearchParams({
      driveId: state.activeDriveId,
      path: state.currentPath,
      sortBy: state.sortBy,
      sortDir: state.sortDir,
    });
    if (state.category !== "all") q.set("category", state.category);
    if (state.search) q.set("search", state.search);
    if (state.starredOnly) q.set("starred", "1");
    if (state.tagId) q.set("tagId", state.tagId);
    if (state.viewMode === "poster") q.set("media", "1");
    try {
      const data = await api("/api/files?" + q.toString(),{signal:fileController.signal});
      if (seq!==fileRequestSeq || state.view !== "files" || q.get("driveId") !== state.activeDriveId || q.get("path") !== state.currentPath || (q.get("search") || "") !== state.search) return;
      state.items = data.items || [];
      const pending=state.locatePending;if(pending?.file){const i=state.items.findIndex(x=>x.path===pending.file);if(i>=0)filePage=Math.floor(i/filePageSize);}
      renderFiles();
      const focus=state.locatePending;
      if(focus&&focus.driveId===state.activeDriveId&&focus.path===state.currentPath){
        state.locatePending=null;
        const row=[...ws.querySelectorAll("[data-path]")].find(x=>x.dataset.path===focus.file);
        if(row){row.classList.add("located-file");row.scrollIntoView({block:"nearest"});setTimeout(()=>row.classList.remove("located-file"),2500);}
        else toast("所在文件夹已打开，但记录中的文件可能已移动或删除","info");
      }
    } catch (err) {
      if(seq!==fileRequestSeq||state.view!=="files"||q.get("driveId")!==state.activeDriveId||q.get("path")!==state.currentPath)return;
      state.locatePending=null;
      ws.innerHTML='<div class="empty-state"><div class="ic">!</div><div class="title">无法打开文件夹</div><p></p><button id="file-retry" class="btn btn-primary">重试</button> <button id="file-home" class="btn btn-tonal">返回根目录</button></div>';
      ws.querySelector("p").textContent=err.message;ws.querySelector("#file-retry").onclick=loadFiles;ws.querySelector("#file-home").onclick=()=>navigateTo("/");
      toast("加载文件失败: " + err.message, "error");
    }
  }

  function renderTagBadges(tagIds) {
    if (!tagIds || !tagIds.length) return "";
    return tagIds.map(id => {
      const t = state.tags.find(x => x.id === id);
      if (!t) return "";
      return `<span class="mini-tag" style="background:${esc(t.color)}">${esc(t.name)}</span>`;
    }).join("");
  }

  function renderFiles() {
    const ws = document.getElementById("workspace");
    if (!state.items.length) {
      ws.innerHTML = `<div class="empty-state">
        <div class="ic">📂</div>
        <div class="title">当前目录为空</div>
        <div>点击右上角「上传文件」或直接将文件拖拽到此窗口</div>
      </div>`;
      return;
    }

    const visible=state.items.slice(filePage*filePageSize,(filePage+1)*filePageSize);
    if (state.viewMode === "poster" && window.__CD_V11 && window.__CD_V11.renderPosterWall) { window.__CD_V11.renderPosterWall(ws,visible); renderFilePager(ws);return; }
    if (state.viewMode === "grid") {
      ws.innerHTML = `<div class="file-grid">
        ${visible.map(it => {
          const sel = state.selected.has(it.path) ? "selected" : "";
          const thumb = it.category === "image"
            ? `<img src="${thumbURL(state.activeDriveId, it.path)}" alt="${esc(it.name)}" loading="lazy" data-remove-on-error="1" />`
            : fileIcon(it);
          return `<div class="file-card ${sel}" data-path="${esc(it.path)}">
            <input type="checkbox" class="card-check" ${sel ? "checked" : ""} />
            <button class="card-star ${it.starred ? "starred" : ""}" title="星标">${it.starred ? "⭐" : "☆"}</button>
            <div class="card-thumb">${thumb}</div>
            ${it.isDir?`<button type="button" class="card-name file-open-name" title="${esc(it.name)}" aria-label="打开文件夹 ${esc(it.name)}">${esc(it.name)}</button>`:`<div class="card-name" title="${esc(it.name)}">${esc(it.name)}</div>`}
            <div class="card-meta">
              <span>${it.isDir ? "文件夹" : fmtBytes(it.size)}</span>
              <span>${fmtDate(it.modTime).slice(5, 16)}</span>
            </div>
            ${it.tags && it.tags.length ? `<div class="card-tags">${renderTagBadges(it.tags)}</div>` : ""}
          </div>`;
        }).join("")}
      </div>`;
    } else {
      const cls = state.viewMode === "compact" ? "file-table compact" : "file-table";
      ws.innerHTML = `<table class="${cls}">
        <thead>
          <tr>
            <th style="width:36px;"><input type="checkbox" id="chk-all" /></th>
            <th>名称</th>
            <th style="width:140px;">标签</th>
            <th style="width:110px;">大小</th>
            <th style="width:155px;">修改时间</th>
            <th style="width:94px;">操作</th>
          </tr>
        </thead>
        <tbody>
          ${visible.map(it => {
            const sel = state.selected.has(it.path) ? "selected" : "";
            return `<tr class="${sel}" data-path="${esc(it.path)}">
              <td><input type="checkbox" class="row-check" ${sel ? "checked" : ""} /></td>
              <td>
                <div class="name-cell">
                  <span class="ic">${fileIcon(it)}</span>
                  ${it.isDir?`<button type="button" class="txt file-open-name" title="${esc(it.name)}" aria-label="打开文件夹 ${esc(it.name)}">${esc(it.name)}</button>`:`<span class="txt" title="${esc(it.name)}">${esc(it.name)}</span>`}
                </div>
              </td>
              <td>${renderTagBadges(it.tags)}</td>
              <td>${it.isDir ? "--" : fmtBytes(it.size)}</td>
              <td>${fmtDate(it.modTime)}</td>
              <td style="white-space:nowrap;">
                <button class="icon-btn-xs row-star" title="星标">${it.starred ? "⭐" : "☆"}</button>
                <button class="icon-btn-xs row-more" title="更多">⋯</button>
              </td>
            </tr>`;
          }).join("")}
        </tbody>
      </table>`;
      const chkAll = document.getElementById("chk-all");
      if (chkAll) {
        chkAll.checked = state.items.length > 0 && state.selected.size === state.items.length;
        chkAll.addEventListener("change", () => {
          if (chkAll.checked) state.items.forEach(x => state.selected.add(x.path));
          else state.selected.clear();
          syncFileSelection();
        });
      }
    }

    ws.querySelectorAll("[data-path]").forEach(el => {
      const p = el.dataset.path;
      const entry = visible.find(x => x.path === p);
      if (!entry) return;

      const chk = el.querySelector(".card-check, .row-check");
      if (chk) {
        chk.addEventListener("click", e => {
          e.stopPropagation();
          if (chk.checked) state.selected.add(p); else state.selected.delete(p);
          syncFileSelection();
        });
      }
      const starBtn = el.querySelector(".card-star, .row-star");
      if (starBtn) {
        starBtn.addEventListener("click", async e => {
          e.stopPropagation();
          await toggleStar([p], !entry.starred);
        });
      }
      const moreBtn = el.querySelector(".row-more");
      if (moreBtn) {
        moreBtn.addEventListener("click", e => {
          e.stopPropagation();
          openFileContextMenu(e.clientX, e.clientY, entry);
        });
      }
      const openName=el.querySelector(".file-open-name");
      if(openName)openName.onclick=e=>{e.stopPropagation();openEntry(entry);};
      el.addEventListener("click", e => {
        if(e.target.closest("button,input"))return;
        if (e.ctrlKey || e.metaKey) {
          if (state.selected.has(p)) state.selected.delete(p); else state.selected.add(p);
          syncFileSelection();
        } else {
          state.selected.clear();
          state.selected.add(p);
          syncFileSelection();
        }
      });
      el.addEventListener("dblclick", e => {if(!e.target.closest("button,input"))openEntry(entry);});
      el.addEventListener("contextmenu", e => {
        e.preventDefault();
        if (!state.selected.has(p)) {
          state.selected.clear();
          state.selected.add(p);
          syncFileSelection();
        }
        openFileContextMenu(e.clientX, e.clientY, entry);
      });
    });
    renderFilePager(ws);
  }

  function renderFilePager(ws){
    const pages=Math.ceil(state.items.length/filePageSize);if(pages<=1)return;
    ws.insertAdjacentHTML("beforeend",`<div class="file-pager"><span>${filePage*filePageSize+1}–${Math.min(state.items.length,(filePage+1)*filePageSize)} / ${state.items.length}</span><button class="btn btn-tonal" id="file-prev" ${filePage===0?"disabled":""}>上一页</button><button class="btn btn-tonal" id="file-next" ${filePage>=pages-1?"disabled":""}>下一页</button></div>`);
    ws.querySelector("#file-prev").onclick=()=>{filePage--;renderFiles();ws.scrollTop=0;};
    ws.querySelector("#file-next").onclick=()=>{filePage++;renderFiles();ws.scrollTop=0;};
  }
  function syncFileSelection(){
    document.querySelectorAll("#workspace [data-path]").forEach(el=>{
      const selected=state.selected.has(el.dataset.path);el.classList.toggle("selected",selected);
      const chk=el.querySelector(".card-check, .row-check");if(chk)chk.checked=selected;
    });
    const all=document.getElementById("chk-all");if(all){all.checked=state.items.length>0&&state.selected.size===state.items.length;all.indeterminate=state.selected.size>0&&!all.checked;}
    updateBatchBar();
  }

  function updateBatchBar() {
    const bar = document.getElementById("batch-bar");
    const cnt = document.getElementById("batch-count");
    if (state.view === "files" && state.selected.size > 0) {
      bar.classList.remove("hidden");
      cnt.textContent = `已选 ${state.selected.size} 项`;
    } else {
      bar.classList.add("hidden");
    }
  }

  function openFileContextMenu(x, y, entry) {
    const paths = Array.from(state.selected);
    const items = [
      { label: entry.isDir ? "📂 打开文件夹" : "👁️ 在线预览 / 播放", fn: () => openEntry(entry) },
      { label: "⬇ 加入下载队列", fn: () => enqueueDownloads(paths) },
      { sep: true },
      { label: "✏️ 重命名", fn: () => promptRename(entry) },
      { label: "🔤 批量重命名", fn: () => openBatchRenameModal(paths) },
      { label: "📂 移动到...", fn: () => openMoveCopyModal(paths, "move") },
      { label: "📋 复制到...", fn: () => openMoveCopyModal(paths, "copy") },
      { label: "🏷️ 设置标签", fn: () => openFileTagModal(paths) },
      { label: entry.starred ? "☆ 取消星标" : "⭐ 标为星标", fn: () => toggleStar(paths, !entry.starred) },
      { sep: true },
      { label: "🔍 属性与校验和 (SHA-1/256)", fn: () => openPreviewModal(entry, true) },
      { label: "🗑️ 移入回收站", danger: true, fn: () => deletePaths(paths, false) },
    ];
    if (window.__CD_V11 && window.__CD_V11.extendContextMenu) window.__CD_V11.extendContextMenu(items, entry, paths);
    showContextMenu(x, y, items);
  }

  async function openEntry(entry) {
    if (entry.isDir) {
      navigateTo(entry.path);
      return;
    }
    const originalDrive=state.activeDriveId;
    const preferred=entry.category==="image"?state.settings.imageViewer:entry.category==="video"?state.settings.videoPlayer:entry.category==="audio"?state.settings.audioPlayer:"internal";
    if(preferred&&preferred!=="internal"){
      try{await api("/api/player/open",{method:"POST",json:{driveId:state.activeDriveId,path:entry.path}});toast("已启动外部应用","success");return;}catch(err){if(state.activeDriveId!==originalDrive)return;toast(err.message+" · "+"改用内置预览","info");}
    }
    if (entry.category === "audio") {
      playAudio(entry);
      return;
    }
    openPreviewModal(entry, false);
  }

  function playAudio(entry) {
    const bar = document.getElementById("audio-bar");
    const el = document.getElementById("audio-el");
    const title = document.getElementById("audio-title");
    title.textContent = entry.name;
    el.src = streamURL(state.activeDriveId, entry.path);
    el.playbackRate = parseFloat(document.getElementById("audio-speed").value || "1");
    bar.classList.remove("hidden");
    el.play().catch(() => {});
  }

  async function openPreviewModal(entry, focusInfo = false) {
    const url = streamURL(state.activeDriveId, entry.path);
    let stageHtml = "";
    let extraControls = "";
    let zoom = 1;
    let rot = 0;

    if (entry.category === "image") {
      stageHtml = `<img id="pv-img" src="${url}" alt="${esc(entry.name)}" />`;
      extraControls = `
        <button class="btn btn-sm btn-tonal" id="pv-zoom-in">🔍＋</button>
        <button class="btn btn-sm btn-tonal" id="pv-zoom-out">🔍－</button>
        <button class="btn btn-sm btn-tonal" id="pv-rot">↻ 旋转</button>
      `;
    } else if (entry.category === "video") {
      stageHtml = `<video id="pv-video" controls preload="metadata" src="${url}"></video>`;
      extraControls = `
        <select id="pv-speed" class="select-pill sm">
          <option value="0.5">0.5x</option><option value="0.75">0.75x</option>
          <option value="1" selected>1.0x</option><option value="1.25">1.25x</option>
          <option value="1.5">1.5x</option><option value="2">2.0x</option>
        </select>
        <button class="btn btn-sm btn-tonal" id="pv-pip">📺 画中画</button>
        <label class="btn btn-sm btn-tonal" style="cursor:pointer;">💬 加载字幕(.vtt/.srt)<input id="pv-sub" type="file" accept=".vtt,.srt" hidden /></label>
      `;
    } else if (entry.ext === "pdf") {
      stageHtml = `<iframe src="${url}" title="${esc(entry.name)}"></iframe>`;
    } else if (entry.category === "doc") {
      stageHtml = `<div id="pv-text-wrap" class="preview-code">加载中...</div>`;
    } else {
      stageHtml = `<div class="empty-state" style="color:#fff;"><div class="ic">${fileIcon(entry)}</div><div class="title" style="color:#fff;">${esc(entry.name)}</div><div>${fmtBytes(entry.size)} · ${esc(entry.mimeType)}</div></div>`;
    }

    openModal({
      title: `${fileIcon(entry)} ${entry.name}`,
      wide: true,
      body: `
        <div class="preview-stage">${stageHtml}</div>
        <div class="preview-toolbar">
          <div style="display:flex;gap:6px;align-items:center;flex-wrap:wrap;">
            ${extraControls}
            ${entry.category==="video"&&state.settings.ffmpegEnabled&&state.desktop?'<button class="btn btn-sm btn-tonal" id="pv-ffmpeg">FFmpeg 转码预览</button>':""}<button class="btn btn-sm btn-tonal" id="pv-hash">🔐 计算 SHA-1 / SHA-256</button>
          </div>
          <div style="display:flex;gap:6px;">
            <a class="btn btn-sm btn-tonal" href="${streamURL(state.activeDriveId, entry.path, true)}" download="${esc(entry.name)}" style="text-decoration:none;">⬇ 浏览器直下</a>
            <button class="btn btn-sm btn-primary" id="pv-dl-queue">⇅ 加入下载队列</button>
          </div>
        </div>
        <div style="display:grid;grid-template-columns:repeat(3,1fr);gap:10px;margin-top:12px;font-size:12.5px;color:var(--text-2);">
          <div><strong>路径：</strong>${esc(entry.path)}</div>
          <div><strong>大小：</strong>${fmtBytes(entry.size)}</div>
          <div><strong>修改时间：</strong>${fmtDate(entry.modTime)}</div>
        </div>
        <div id="pv-hash-out" class="hash-box hidden"></div>
      `,
      footer: `<button class="btn btn-tonal" data-close-modal="1">关闭</button>`,
    });

    const img = document.getElementById("pv-img");
    if (img) {
      document.getElementById("pv-zoom-in").onclick = () => { zoom = Math.min(4, zoom + 0.25); img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
      document.getElementById("pv-zoom-out").onclick = () => { zoom = Math.max(0.25, zoom - 0.25); img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
      document.getElementById("pv-rot").onclick = () => { rot = (rot + 90) % 360; img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
    }

    const vid = document.getElementById("pv-video");
    if (vid) {
      const transcode=document.getElementById("pv-ffmpeg");if(transcode)transcode.onclick=()=>{if(!confirm("开始转码预览？将占用部分 CPU，转码期间不能随机定位。"))return;vid.src="/api/media/transcode?"+new URLSearchParams({driveId:state.activeDriveId,path:entry.path,token:TOKEN});vid.load();vid.play().catch(()=>{});};
      document.getElementById("pv-speed").onchange = e => { vid.playbackRate = parseFloat(e.target.value); };
      document.getElementById("pv-pip").onclick = () => {
        if (document.pictureInPictureElement) document.exitPictureInPicture();
        else if (vid.requestPictureInPicture) vid.requestPictureInPicture().catch(() => toast("当前浏览器不支持画中画", "error"));
      };
      document.getElementById("pv-sub").onchange = async e => {
        const f = e.target.files?.[0];
        if (!f) return;
        let txt = await f.text();
        if (f.name.toLowerCase().endsWith(".srt")) {
          txt = "WEBVTT\n\n" + txt.replace(/(\d{2}:\d{2}:\d{2}),(\d{3})/g, "$1.$2");
        }
        const blob = new Blob([txt], { type: "text/vtt" });
        const track = document.createElement("track");
        track.kind = "subtitles";
        track.label = f.name;
        track.default = true;
        track.src = URL.createObjectURL(blob);
        vid.appendChild(track);
        toast("已加载字幕: " + f.name, "success");
      };
    }

    if (entry.category === "doc" && entry.ext !== "pdf") {
      try {
        const resp = await fetch(url);
        const text = await resp.text();
        const wrap = document.getElementById("pv-text-wrap");
        if (entry.ext === "md" || entry.ext === "markdown") {
          wrap.className = "preview-md";
          wrap.innerHTML = renderSimpleMarkdown(text);
        } else if (entry.ext === "json") {
          try { wrap.textContent = JSON.stringify(JSON.parse(text), null, 2); }
          catch { wrap.textContent = text; }
        } else {
          wrap.textContent = text;
        }
      } catch (e) {
        document.getElementById("pv-text-wrap").textContent = "无法加载文本预览: " + e.message;
      }
    }

    const hashBtn = document.getElementById("pv-hash");
    const runHash = async () => {
      const box = document.getElementById("pv-hash-out");
      box.classList.remove("hidden");
      box.textContent = "正在计算 SHA-1 与 SHA-256...";
      try {
        const h = await api(`/api/files/hash?driveId=${encodeURIComponent(state.activeDriveId)}&path=${encodeURIComponent(entry.path)}`);
        box.innerHTML = `<div><strong>SHA-1:</strong> ${esc(h.sha1)}</div><div><strong>SHA-256:</strong> ${esc(h.sha256)}</div>`;
      } catch (err) {
        box.textContent = "计算失败: " + err.message;
      }
    };
    hashBtn.onclick = runHash;
    if (focusInfo && !entry.isDir) runHash();

    if (window.__CD_V11 && window.__CD_V11.enhancePreviewModal) window.__CD_V11.enhancePreviewModal(entry);
    document.getElementById("pv-dl-queue").onclick = () => {
      enqueueDownloads([entry.path]);
      closeModal();
    };
  }

  function renderSimpleMarkdown(md) {
    const safe = esc(md);
    return safe
      .replace(/^### (.+)$/gm, "<h3>$1</h3>")
      .replace(/^## (.+)$/gm, "<h2>$1</h2>")
      .replace(/^# (.+)$/gm, "<h1>$1</h1>")
      .replace(/\*\*(.+?)\*\*/g, "<strong>$1</strong>")
      .replace(/\x60([^\x60]+)\x60/g, "<code>$1</code>")
      .replace(/^- (.+)$/gm, "• $1<br/>")
      .replace(/\n/g, "<br/>");
  }

  async function loadPhotos() {
    const ws = document.getElementById("workspace");
    try {
      const photoDrive=state.activeDriveId;
      const data=await api(`/api/photos?driveId=${encodeURIComponent(photoDrive)}`);
      if(state.view!=="photos"||state.activeDriveId!==photoDrive)return;
      state.photoGroups = data.groups || [];
      state.allPhotos = state.photoGroups.flatMap(g => g.items);
      if (!state.photoGroups.length) {
        ws.innerHTML = `<div class="empty-state"><div class="ic">🖼️</div><div class="title">云相册暂无照片</div><div>上传图片到网盘后，将按拍摄/修改时间自动聚合展示</div></div>`;
        return;
      }
      ws.innerHTML = state.photoGroups.map(g => `
        <div class="photo-group">
          <div class="photo-group-title">${esc(g.label)} <span class="photo-group-count">${g.items.length} 张</span></div>
          <div class="photo-grid">
            ${g.items.map(it => `
              <div class="photo-tile" data-photo-path="${esc(it.path)}">
                <img src="${thumbURL(state.activeDriveId, it.path)}" alt="${esc(it.name)}" loading="lazy" />
                <div class="photo-tile-cap">${esc(it.name)}</div>
              </div>
            `).join("")}
          </div>
        </div>
      `).join("");
      ws.querySelectorAll(".photo-tile").forEach(tile => {
        tile.addEventListener("click", () => {
          const entry = state.allPhotos.find(x => x.path === tile.dataset.photoPath);
          if (entry) openEntry(entry);
        });
      });
    } catch (err) {
      toast("加载云相册失败: " + err.message, "error");
    }
  }

  let transferFetchSeq=0, transferPollBusy=false, transferActionBusy=false, transferHoldUntil=0, transferRenderKey="";
  async function fetchTransfers(){
    const seq=++transferFetchSeq;
    const data=await api("/api/transfers",{timeoutMs:10000});
    if(seq!==transferFetchSeq)return false;
    state.transfersActive=data.active||[];state.transfersHistory=data.history||[];return true;
  }
  async function pollTransfers() {
    clearTimeout(state.pollTimer);
    if(transferPollBusy)return;
    transferPollBusy=true;
    try {
      if(!await fetchTransfers())return;
      const running = state.transfersActive.filter(t => t.status === "running" || t.status === "queued" || t.status === "paused").length;
      const badge = document.getElementById("transfer-badge");
      if (running > 0) {
        badge.textContent = String(running);
        badge.classList.remove("hidden");
      } else {
        badge.classList.add("hidden");
      }
      if (state.view === "transfers") renderTransfers(false);
      else if (state.view === "dashboard") { updateDashboardTransferStats(); window.__CD_V17?.refreshMonitor(); }
    } catch {} finally {
    transferPollBusy=false; clearTimeout(state.pollTimer);state.pollTimer=setTimeout(pollTransfers,document.hidden?15000:state.view==="transfers"||state.transfersActive.some(t=>["running","queued","paused"].includes(t.status))?1500:5000);
    }
  }

  let dashboardController;
  async function loadDashboard() {
    const ws = document.getElementById("workspace");
    dashboardController?.abort();const own=new AbortController();dashboardController=own;
    if(!state.dashboard)state.dashboard={drives:state.drives.map(d=>({...d,status:"checking"})),summary:{driveCount:state.drives.length}};
    renderDashboard();
    try {
      const data=await api("/api/dashboard", { timeoutMs: 30000,signal:own.signal });
      if (state.view !== "dashboard"||own.signal.aborted) return;state.dashboard=data;for(const d of data.drives||[])if(d.quota)state.quotas[d.id]=d.quota;renderQuota();
      renderDashboard();
      window.__CD_V17?.refreshMonitor();
    } catch (err) {
      if(own.signal.aborted||state.view!=="dashboard")return;
      ws.innerHTML = `<div class="empty-state"><div class="ic">⚠️</div><div class="title">仪表盘加载失败</div><div>${esc(err.message)}</div><button class="btn btn-primary" id="btn-dashboard-retry">重试</button></div>`;
      document.getElementById("btn-dashboard-retry")?.addEventListener("click", loadDashboard);
    }
  }

  function updateDashboardTransferStats() {
    if (state.view !== "dashboard") return;
    let running = 0, failed = 0, uploadBps = 0, downloadBps = 0;
    for (const task of state.transfersActive) {
      if (["queued", "running", "paused"].includes(task.status)) running++;
      if (["failed", "canceled"].includes(task.status)) failed++;
      if (task.status === "running") {
        if (["upload","cross"].includes(task.direction)) uploadBps += Number(task.speedBps) || 0;
        if (["download","cross"].includes(task.direction)) downloadBps += Number(task.speedBps) || 0;
      }
    }
    const put = (id, value) => { const el = document.getElementById(id); if (el) el.textContent = value; };
    put("dash-active-count", String(running));
    put("dash-running-count", String(state.transfersActive.filter(t => t.status === "running").length));
    put("dash-failed-count", String(failed));
    put("dash-completed-count", String(state.transfersHistory.length));
    put("dash-upload-speed", fmtBytes(uploadBps) + "/s");
    put("dash-download-speed", fmtBytes(downloadBps) + "/s");
  }

  function renderDashboard() {
    const ws = document.getElementById("workspace");
    const data = state.dashboard || {};
    const summary = data.summary || {};
    const drives = data.drives || [];
    const pct = q => q && q.total > 0 ? Math.max(0, Math.min(100, q.used / q.total * 100)) : null;
    const quotaCards = drives.map(d => {
      const q = d.quota;
      const p = pct(q);
      const statusLabel = d.status === "online" ? "连接正常" : d.status==="checking"?"检测中":"连接异常";
      const quotaText = p === null ? (d.type === "s3" ? "对象存储容量由服务商管理" : "服务未提供容量数据") : `${fmtBytes(q.used)} / ${fmtBytes(q.total)} · 剩余 ${fmtBytes(q.free)}`;
      return `<article class="dash-drive-card">
        <div class="dash-drive-head"><span class="dash-drive-icon">${driveIcon(d.type)}</span><div class="dash-drive-name"><strong>${esc(d.name)}</strong><small>${esc(d.type.toUpperCase())}</small></div><span class="dash-health ${d.status === "online" ? "online" : d.status==="checking"?"checking":"offline"}"><i></i>${statusLabel}</span></div>
        <div class="dash-quota-label"><span>存储空间</span><b>${p === null ? "—" : `${p.toFixed(1)}%`}</b></div>
        <div class="dash-quota-track"><span style="width:${p === null ? 0 : p}%"></span></div>
        <div class="dash-quota-detail">${esc(quotaText)}</div>
        ${d.error ? `<div class="dash-drive-error">${esc(d.error)}</div>` : ""}
      </article>`;
    }).join("");
    const lastChecked = data.checkedAt ? fmtDate(data.checkedAt) : "—";
    ws.innerHTML = `<section class="dashboard-view">
      <div class="dashboard-welcome"><div><div class="eyebrow">CLOUDDECK WORKSPACE</div><h1>存储总览</h1><p>集中查看网盘连接、容量与传输运行状态。</p></div><button class="btn btn-tonal" id="btn-dashboard-refresh">↻ 刷新状态</button></div>
      <div class="dashboard-kpis">
        <article class="dash-kpi"><span class="dash-kpi-icon blue">☁</span><div><strong>${Number(summary.onlineCount) || 0}<small> / ${Number(summary.driveCount) || 0}</small></strong><span>在线网盘</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon green">⇅</span><div><strong id="dash-active-count">${Number(summary.activeTransfers) || 0}</strong><span>活动任务</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon violet">↑</span><div><strong id="dash-upload-speed">${fmtBytes(summary.uploadBps || 0)}<small>/s</small></strong><span>当前上传速度</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon cyan">↓</span><div><strong id="dash-download-speed">${fmtBytes(summary.downloadBps || 0)}<small>/s</small></strong><span>当前下载速度</span></div></article>
      </div>
      <div class="dashboard-section-head"><div><h2>系统资源</h2><p>CPU、物理内存和非回环网卡实时采样，磁盘容量见下方本地网盘。</p></div></div>
      <div id="system-monitor" class="dash-activity-grid" aria-live="polite">
        <div class="dash-activity"><span>CPU 使用率</span><strong id="sys-cpu">—</strong><small id="sys-cores"></small></div>
        <div class="dash-activity"><span>物理内存使用率</span><strong id="sys-memory">—</strong><small id="sys-memory-detail"></small></div>
        <div class="dash-activity"><span>Go 运行时内存</span><strong id="sys-app-memory">—</strong></div>
        <div class="dash-activity"><span>系统网络速率</span><strong id="sys-host-network">—</strong><small id="sys-host-network-detail"></small></div>
      </div>
      <div class="dashboard-section-head"><div><h2>网盘连接</h2><p>连接检查采用并发请求；单个网盘异常不会影响其他结果。</p></div><span class="dash-checked">检查时间 ${esc(lastChecked)}</span></div>
      ${drives.length ? `<div class="dashboard-drive-grid">${quotaCards}</div>` : `<div class="empty-state"><div class="ic">☁️</div><div class="title">还没有添加网盘</div><div>先添加一个 115、WebDAV、S3 或本地存储。</div><button class="btn btn-primary" id="btn-dashboard-add">＋ 添加网盘</button></div>`}
      <div class="dashboard-section-head dash-activity-head"><div><h2>传输概况</h2><p>当前任务的汇总信息。</p></div><button class="btn btn-tonal btn-sm" id="btn-dashboard-transfers">打开传输中心 →</button></div>
      <div class="dash-activity-grid"><div class="dash-activity"><span>正在传输</span><strong id="dash-running-count">${Number(summary.runningTransfers) || 0}</strong></div><div class="dash-activity"><span>异常待处理</span><strong id="dash-failed-count" class="${summary.failedTransfers ? "text-danger" : ""}">${Number(summary.failedTransfers) || 0}</strong></div><div class="dash-activity"><span>累计完成</span><strong id="dash-completed-count">${Number(summary.completedTransfers) || 0}</strong></div><div class="dash-activity"><span>离线网盘</span><strong class="${summary.offlineCount ? "text-warning" : ""}">${Number(summary.offlineCount) || 0}</strong></div></div>
    </section>`;
    document.getElementById("btn-dashboard-refresh")?.addEventListener("click", loadDashboard);
    document.getElementById("btn-dashboard-add")?.addEventListener("click", () => openDriveModal(null));
    document.getElementById("btn-dashboard-transfers")?.addEventListener("click", () => { state.view = "transfers"; loadActiveView(); });
  }

  async function loadTransfers() {
    try{if(await fetchTransfers()&&state.view==="transfers")renderTransfers(true);}
    catch(err){if(state.view==="transfers"){const ws=document.getElementById("workspace");if(!ws.querySelector(".transfer-hero"))ws.innerHTML='<div class="empty-state"><div class="title">传输记录加载失败</div><button class="btn btn-primary" id="transfer-retry-load">重试</button></div>';ws.querySelector("#transfer-retry-load")?.addEventListener("click",loadTransfers);toast(err.message,"error");}}
  }
  function transferDisplayPath(t){
    const driveName=id=>state.drives.find(d=>d.id===id)?.name||id||"未知网盘";
    if(t.direction==="download")return driveName(t.driveId)+":"+t.remotePath+" → "+(t.localPath||"本地下载目录");
    if(t.direction==="cross")return (t.moveSource?"跨盘移动":"跨盘复制")+" · "+driveName(t.driveId)+":"+t.remotePath+" → "+driveName(t.targetDriveId)+":"+t.targetPath;
    return driveName(t.driveId)+":"+t.remotePath;
  }
  function showPathModal(loc){
    openModal({title:"文件所在位置",body:'<div class="form-field"><label>完整目录路径</label><textarea id="transfer-copy-path" readonly rows="3"></textarea></div><p>'+esc(loc.directoryMissing?"原目录不存在；仍可复制历史路径。":loc.fileMissing?"文件可能已移动或删除。":loc.kind==="local"?"当前模式不能直接打开系统文件夹，请在本机文件管理器中打开此路径。":"复制此目录路径。")+'</p>',footer:'<button class="btn btn-tonal" data-close-modal="1">关闭</button><button class="btn btn-primary" id="transfer-copy-confirm">复制路径</button>'});
    const el=document.getElementById("transfer-copy-path");el.value=loc.displayPath;document.getElementById("transfer-copy-confirm").onclick=async()=>{try{await navigator.clipboard.writeText(el.value);toast("路径已复制","success")}catch{el.select();if(document.execCommand("copy"))toast("路径已复制","success");else toast("已选中路径，请手动复制","info");}};
  }
  async function openTransferLocation(id,copy=false){
    if(transferActionBusy)return;
    transferActionBusy=true;
    try{
      const loc=await api("/api/transfers/"+encodeURIComponent(id)+"/location",{method:"POST"});
      if(state.view!=="transfers")return;
      if(copy){try{await navigator.clipboard.writeText(loc.displayPath);toast("路径已复制","success")}catch{showPathModal(loc)};return;}
      if(loc.kind==="drive"){await openDriveLocation(loc.driveId,loc.directory,loc.filePath===loc.directory?"":loc.filePath);return;}
      if(loc.canReveal){try{await api("/api/transfers/"+encodeURIComponent(id)+"/reveal",{method:"POST"});if(loc.fileMissing)toast("已打开所在目录，但文件可能已移动或删除","info");else toast("已打开所在文件夹","success");}catch(e){toast(e.message,"error");showPathModal(loc)}}
      else showPathModal(loc);
    }catch(err){toast(err.message,"error")}
    finally{transferActionBusy=false}
  }
  function renderTransfers(force=false) {
    if(state.view!=="transfers")return;
    const ws = document.getElementById("workspace");
    const list = state.transferTab === "active" ? state.transfersActive : state.transfersHistory;
    const active = state.transfersActive.filter(t => ["queued", "running", "paused"].includes(t.status));
    const failed = state.transfersActive.filter(t => t.status === "failed" || t.status === "canceled");
    const completed = state.transfersHistory.length;
    const key=JSON.stringify([state.transferTab,list,active.length,failed.length,completed,state.settings.maxConcurrent,state.settings.speedLimitKBps]);
    if(!force&&ws.querySelector(".transfer-hero")&&(key===transferRenderKey||transferActionBusy||Date.now()<transferHoldUntil))return;
    transferRenderKey=key;
    const focused=document.activeElement,focusAction=focused?.dataset.tact,focusID=focused?.dataset.tid;
    const scroll=ws.scrollTop;
    const statusLabels = { queued: "排队中", running: "传输中", paused: "已暂停", completed: "已完成", failed: "失败", canceled: "已取消" };
    const statusIcons = { queued: "◷", running: "⇅", paused: "Ⅱ", completed: "✓", failed: "!", canceled: "×" };
    ws.innerHTML = `
      <div class="transfer-hero">
        <div class="panel-header">
          <div>
            <div class="panel-title">传输中心</div>
            <div class="panel-sub">统一管理上传、下载、跨盘传输与失败恢复</div>
          </div>
          <div class="transfer-hero-meta">
            <span class="transfer-meta-chip">并发 ${Number(state.settings.maxConcurrent) || 1}</span>
            <span class="transfer-meta-chip">限速 ${state.settings.speedLimitKBps > 0 ? fmtBytes(state.settings.speedLimitKBps * 1024) + "/s" : "不限速"}</span>
          </div>
        </div>
        <div class="transfer-stats">
          <div class="transfer-stat"><span class="transfer-stat-icon blue">⇅</span><div><strong>${active.length}</strong><small>进行中 / 排队中</small></div></div>
          <div class="transfer-stat"><span class="transfer-stat-icon green">✓</span><div><strong>${completed}</strong><small>已完成</small></div></div>
          <div class="transfer-stat"><span class="transfer-stat-icon amber">!</span><div><strong>${failed.length}</strong><small>待处理异常</small></div></div>
        </div>
      </div>
      <div class="transfer-toolbar">
        <div class="tabs">
          <button class="tab-btn ${state.transferTab === "active" ? "active" : ""}" data-ttab="active">任务队列 <span>${state.transfersActive.length}</span></button>
          <button class="tab-btn ${state.transferTab === "history" ? "active" : ""}" data-ttab="history">完成记录 <span>${state.transfersHistory.length}</span></button>
        </div>
        ${state.transferTab === "history" ? '<button class="btn btn-tonal btn-sm" id="btn-clear-hist">清空记录</button>' : '<span class="transfer-toolbar-note">任务状态每 1.5 秒自动更新</span>'}
      </div>
      <div class="transfer-list card">
        ${list.length === 0 ? `<div class="empty-state"><div class="ic">⇅</div><div class="title">${state.transferTab === "active" ? "暂无传输任务" : "暂无完成记录"}</div><div>上传、下载或跨盘传输后，任务会显示在这里</div></div>` : list.map(t => {
          const pct = t.totalBytes > 0 ? Math.min(100, Math.round((t.doneBytes / t.totalBytes) * 100)) : (t.status === "completed" ? 100 : 0);
          const statusText = t.phase === "verifying" && t.status === "running" ? "完整性校验中" : statusLabels[t.status] || t.status;
          const speedTxt = t.status === "running" && t.speedBps > 0 ? `${fmtBytes(t.speedBps)}/s · 剩余约 ${Math.max(1, t.etaSeconds)} 秒` : statusText;
          const isActive = ["running", "paused", "queued"].includes(t.status);
          const directionLabel = t.direction === "cross" ? (t.moveSource ? "跨盘移动" : "跨盘复制") : t.direction === "upload" ? "上传" : "下载";
          const driveName = id => state.drives.find(d => d.id === id)?.name || id;
          return `<article class="transfer-row ${t.status === "failed" ? "is-failed" : ""}">
            <div class="transfer-direction ${t.direction === "upload" ? "is-upload" : "is-download"}" aria-label="${directionLabel}">${t.direction === "cross" ? "⇄" : t.direction === "upload" ? "↑" : "↓"}</div>
            <div class="transfer-main">
              <div class="transfer-file-line"><strong title="${esc(t.fileName)}">${esc(t.fileName)}</strong><span class="transfer-status status-${esc(t.status)}"><i>${statusIcons[t.status] || "·"}</i>${esc(statusText)}</span></div>
              <div class="transfer-path" title="${esc(transferDisplayPath(t))}">${t.status==="completed"?`<button type="button" class="transfer-path-button" data-tloc="${esc(t.id)}">${esc(transferDisplayPath(t))}</button>`:esc(transferDisplayPath(t))}</div>
              <div class="transfer-progress-line"><div class="progress-track" role="progressbar" aria-label="${esc(t.fileName)} 传输进度" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${pct}"><div class="progress-bar" style="width:${pct}%"></div></div><span>${pct}%</span></div>
              <div class="transfer-detail">${fmtBytes(t.doneBytes)} / ${fmtBytes(t.totalBytes)}${t.status === "running" && t.speedBps > 0 ? ` · ${fmtBytes(t.speedBps)}/s` : ""}</div>
              ${t.error ? `<div class="transfer-error">${esc(window.CLOUDDECK_SYSTEM_MESSAGE(t.error))}</div>` : ""}
            </div>
            <div class="transfer-side"><span class="transfer-side-state">${esc(t.status==="completed"?fmtDate(t.completedAt):speedTxt)}</span><div class="transfer-actions">
              ${t.status==="completed"?`<button class="btn btn-sm btn-primary" data-tloc="${esc(t.id)}">打开所在文件夹</button><button class="btn btn-sm btn-tonal" data-tcopy="${esc(t.id)}">复制路径</button>`:""}
              ${t.status === "running" && t.phase !== "verifying" ? `<button class="btn btn-sm btn-tonal" data-tact="pause" data-tid="${esc(t.id)}">暂停</button>` : ""}
              ${t.status === "paused" ? `<button class="btn btn-sm btn-primary" data-tact="resume" data-tid="${esc(t.id)}">继续</button>` : ""}
              ${t.status === "failed" || t.status === "canceled" ? `<button class="btn btn-sm btn-tonal" data-tact="retry" data-tid="${esc(t.id)}">重新尝试</button>` : ""}
              ${["failed","canceled"].includes(t.status) ? `<button class="btn btn-sm btn-tonal" data-tact="forget" data-tid="${esc(t.id)}">移除</button>` : ""}
              ${isActive ? `<button class="btn btn-sm btn-danger" data-tact="cancel" data-tid="${esc(t.id)}">取消</button>` : ""}
            </div></div>
          </article>`;
        }).join("")}
      </div>
      <div class="transfer-footnote">下载失败后可从已保存的断点重试，重启应用也可恢复；续传完成后验证完整文件。跨盘任务拒绝同名目标，移动验证成功后尝试源文件回收。</div>
    `;
    ws.querySelectorAll("[data-ttab]").forEach(b => b.onclick = () => { state.transferTab = b.dataset.ttab; renderTransfers(true); });
    ws.querySelectorAll("[data-tloc]").forEach(b=>b.onclick=()=>openTransferLocation(b.dataset.tloc));
    ws.querySelectorAll("[data-tcopy]").forEach(b=>b.onclick=()=>openTransferLocation(b.dataset.tcopy,true));
    ws.onpointerdown=()=>{if(state.view==="transfers")transferHoldUntil=Date.now()+1800;};
    ws.querySelectorAll("[data-tact]").forEach(b => b.onclick = async () => {
      if(transferActionBusy)return;
      if (b.dataset.tact === "forget" && !confirm("移除此异常任务和其托管暂存文件？已传输的目标文件不会被删除。")) return;
      transferActionBusy=true;
      b.disabled = true;
      try { await api(`/api/transfers/${encodeURIComponent(b.dataset.tid)}/${b.dataset.tact}`, { method: "POST" }); await loadTransfers(); }
      catch (err) { toast("操作失败：" + err.message, "error"); b.disabled = false; } finally{transferActionBusy=false;}
    });
    const clr = document.getElementById("btn-clear-hist");
    if (clr) clr.onclick = async () => {if(!confirm("清空完成记录？已传输的文件不会被删除。"))return;try{await api("/api/transfers/history",{method:"DELETE"});await loadTransfers();}catch(e){toast(e.message,"error")}};
    if(!force)ws.scrollTop=scroll;
    if(focusID&&focusAction){[...ws.querySelectorAll("[data-tact]")].find(b=>b.dataset.tid===focusID&&b.dataset.tact===focusAction)?.focus({preventScroll:true})}
  }

  async function loadSync() {
    const data = await api("/api/sync/tasks");
    state.syncTasks = data.tasks || [];
    renderSync();
  }

  function renderSync() {
    const ws = document.getElementById("workspace");
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">本地文件夹同步与备份</div>
          <div class="panel-sub">将电脑本地目录增量上传或镜像同步到任意已挂载网盘，支持 Dry-Run 预演与冲突策略</div>
        </div>
        <button class="btn btn-primary" id="btn-new-sync">＋ 新建同步任务</button>
      </div>
      ${state.syncTasks.length === 0 ? '<div class="card"><div class="empty-state"><div class="ic">🔄</div><div class="title">尚未创建同步任务</div><div>点击右上角「新建同步任务」，支持增量上传、镜像同步与定时执行</div></div></div>' : state.syncTasks.map(t => `
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:8px;">
            <div>
              <strong style="font-size:15px;">${esc(t.name)}</strong>
              <span class="status-pill ${esc(t.lastStatus || "")}" style="margin-left:8px;">${t.mode === "mirror" ? "镜像同步" : "增量上传"}</span>
              <span class="status-pill" style="margin-left:4px;">冲突：${esc(t.conflictRule)}</span>
              ${t.intervalMinutes > 0 ? `<span class="status-pill" style="margin-left:4px;">每 ${t.intervalMinutes} 分钟</span>` : ""}
            </div>
            <div style="display:flex;gap:6px;">
              <button class="btn btn-sm btn-tonal" data-sync-dry="${esc(t.id)}">🔍 预演 (Dry-Run)</button>
              <button class="btn btn-sm btn-primary" data-sync-run="${esc(t.id)}">▶ 立即同步</button>
              <button class="btn btn-sm btn-danger" data-sync-del="${esc(t.id)}">删除</button>
            </div>
          </div>
          <div style="font-size:12.5px;color:var(--text-2);">
            本地目录：<code>${esc(t.localDir)}</code> → 云端目标：<code>${esc(t.remoteDir)}</code>
          </div>
          ${t.lastSummary ? `<div style="font-size:12px;color:var(--text-3);margin-top:6px;">上次执行：${fmtDate(t.lastRunAt)} · ${esc(t.lastSummary)}</div>` : ""}
        </div>
      `).join("")}
    `;
    document.getElementById("btn-new-sync").onclick = openSyncModal;
    ws.querySelectorAll("[data-sync-dry]").forEach(b => b.onclick = async () => {
      const task = state.syncTasks.find(x => x.id === b.dataset.syncDry);
      if (!task) return;
      try {
        const res = await api("/api/sync/dry-run", { method: "POST", json: task });
        openModal({
          title: `🔍 同步预演结果 — ${task.name}`,
          wide: true,
          body: `
            <div style="margin-bottom:10px;font-weight:600;">预计上传 ${res.uploaded} 项 · 删除 ${res.deleted} 项 · 跳过 ${res.skipped} 项</div>
            <table class="file-table compact">
              <thead><tr><th>操作</th><th>目标路径</th><th>大小</th><th>原因</th></tr></thead>
              <tbody>${(res.actions || []).map(a => `<tr><td><span class="status-pill">${esc(a.action)}</span></td><td>${esc(a.remotePath)}</td><td>${fmtBytes(a.size)}</td><td>${esc(a.reason)}</td></tr>`).join("")}</tbody>
            </table>
          `,
          footer: `<button class="btn btn-tonal" data-close-modal="1">关闭</button>`,
        });
      } catch (err) { toast("预演失败: " + err.message, "error"); }
    });
    ws.querySelectorAll("[data-sync-run]").forEach(b => b.onclick = async () => {
      try {
        const res = await api("/api/sync/run", { method: "POST", json: { id: b.dataset.syncRun } });
        toast(`同步完成：上传 ${res.uploaded}，删除 ${res.deleted}，跳过 ${res.skipped}`, "success");
        loadSync();
      } catch (err) { toast("同步失败: " + err.message, "error"); }
    });
    ws.querySelectorAll("[data-sync-del]").forEach(b => b.onclick = async () => {
      await api("/api/sync/tasks/" + encodeURIComponent(b.dataset.syncDel), { method: "DELETE" });
      loadSync();
    });
  }

  function openSyncModal() {
    openModal({
      title: "新建本地文件夹同步任务",
      body: `
        <div class="form-grid">
          <div class="form-field full"><label>任务名称</label><input id="sy-name" placeholder="例如：工作文档每日备份" /></div>
          <div class="form-field full"><label>本地文件夹路径</label><input id="sy-local" placeholder="例如：C:\Users\Me\Documents" /></div>
          <div class="form-field"><label>目标网盘</label>
            <select id="sy-drive">${state.drives.map(d => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join("")}</select>
          </div>
          <div class="form-field"><label>云端目标目录</label><input id="sy-remote" value="/Backups" /></div>
          <div class="form-field"><label>同步模式</label>
            <select id="sy-mode"><option value="incremental">增量上传</option><option value="mirror">镜像同步 (清理云端多余文件)</option></select>
          </div>
          <div class="form-field"><label>冲突策略</label>
            <select id="sy-conflict"><option value="overwrite">覆盖云端</option><option value="skip">跳过冲突</option><option value="keep_both">保留两者</option></select>
          </div>
          <div class="form-field full"><label>定时同步间隔 (分钟，0 表示仅手动)</label><input id="sy-interval" type="number" min="0" value="0" /></div>
        </div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">取消</button>
        <button class="btn btn-primary" id="sy-save">保存任务</button>
      `,
    });
    document.getElementById("sy-save").onclick = async () => {
      try {
        await api("/api/sync/tasks", {
          method: "POST",
          json: {
            name: document.getElementById("sy-name").value.trim() || "未命名同步任务",
            localDir: document.getElementById("sy-local").value.trim(),
            driveId: document.getElementById("sy-drive").value,
            remoteDir: document.getElementById("sy-remote").value.trim() || "/Backups",
            mode: document.getElementById("sy-mode").value,
            conflictRule: document.getElementById("sy-conflict").value,
            intervalMinutes: parseInt(document.getElementById("sy-interval").value || "0", 10),
          },
        });
        closeModal();
        loadSync();
        toast("同步任务已保存", "success");
      } catch (err) { toast(err.message, "error"); }
    };
  }

  async function loadVault() {
    state.vault = await api("/api/vault/status");
    if (state.vault.unlocked) {
      const f = await api("/api/vault/files");
      state.vaultFiles = f.items || [];
    } else {
      state.vaultFiles = [];
    }
    renderVault();
  }

  function renderVault() {
    const ws = document.getElementById("workspace");
    if (!state.vault.initialized) {
      ws.innerHTML = `<div class="card vault-lock-box">
        <div class="vault-icon">🔐</div>
        <h2 style="margin-bottom:6px;">初始化加密保险箱</h2>
        <p style="font-size:13px;color:var(--text-2);margin-bottom:18px;">采用 PBKDF2-SHA256 (200,000次迭代) + AES-256-GCM 本地加密，保护敏感文件与隐私文档</p>
        <div class="form-field" style="text-align:left;margin-bottom:12px;">
          <label>设置主密码 (至少 6 位)</label>
          <input id="vt-pass" type="password" placeholder="请输入保险箱主密码" />
        </div>
        <button class="btn btn-primary" id="vt-init" style="width:100%;">创建并解锁保险箱</button>
      </div>`;
      document.getElementById("vt-init").onclick = async () => {
        try {
          await api("/api/vault/init", { method: "POST", json: { passphrase: document.getElementById("vt-pass").value } });
          toast("保险箱已创建并解锁", "success");
          loadVault();
        } catch (err) { toast(err.message, "error"); }
      };
      return;
    }
    if (!state.vault.unlocked) {
      ws.innerHTML = `<div class="card vault-lock-box">
        <div class="vault-icon">🔒</div>
        <h2 style="margin-bottom:6px;">加密保险箱已锁定</h2>
        <p style="font-size:13px;color:var(--text-2);margin-bottom:18px;">输入主密码解密查看私密文件（空闲 ${state.vault.autoLockMinutes} 分钟自动上锁）</p>
        <div class="form-field" style="text-align:left;margin-bottom:12px;">
          <label>主密码</label>
          <input id="vt-pass" type="password" placeholder="请输入主密码" />
        </div>
        <button class="btn btn-primary" id="vt-unlock" style="width:100%;">解锁保险箱</button>
      </div>`;
      const doUnlock = async () => {
        try {
          await api("/api/vault/unlock", { method: "POST", json: { passphrase: document.getElementById("vt-pass").value } });
          toast("保险箱已解锁", "success");
          loadVault();
        } catch (err) { toast("密码错误或解锁失败", "error"); }
      };
      document.getElementById("vt-unlock").onclick = doUnlock;
      document.getElementById("vt-pass").onkeydown = e => { if (e.key === "Enter") doUnlock(); };
      return;
    }

    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">🔓 加密保险箱 (已解锁)</div>
          <div class="panel-sub">AES-256-GCM 本地加密存储 · 共 ${state.vaultFiles.length} 个私密文件</div>
        </div>
        <div style="display:flex;gap:8px;">
          <label class="btn btn-primary" style="cursor:pointer;">＋ 加密存入文件<input id="vt-upload-input" type="file" multiple hidden /></label>
          <button class="btn btn-tonal" id="vt-lock">🔒 立即锁定</button>
        </div>
      </div>
      <div class="card" style="padding:0;overflow:hidden;">
        ${state.vaultFiles.length === 0 ? '<div class="empty-state"><div class="ic">🔐</div><div class="title">保险箱为空</div><div>点击「加密存入文件」保护重要证件、合同或私密资料</div></div>' : `
          <table class="file-table">
            <thead><tr><th>文件名</th><th>大小</th><th>SHA-256</th><th>存入时间</th><th>操作</th></tr></thead>
            <tbody>
              ${state.vaultFiles.map(it => `<tr>
                <td><strong>🔒 ${esc(it.name)}</strong></td>
                <td>${fmtBytes(it.size)}</td>
                <td><code style="font-size:11px;">${esc((it.sha256 || "").slice(0, 16))}…</code></td>
                <td>${fmtDate(it.addedAt)}</td>
                <td>
                  <a class="btn btn-sm btn-tonal" href="/api/vault/file/${encodeURIComponent(it.id)}?download=1&token=${encodeURIComponent(TOKEN)}" download="${esc(it.name)}" style="text-decoration:none;">解密下载</a>
                  <button class="btn btn-sm btn-danger" data-vdel="${esc(it.id)}">删除</button>
                </td>
              </tr>`).join("")}
            </tbody>
          </table>
        `}
      </div>
    `;
    document.getElementById("vt-lock").onclick = async () => { await api("/api/vault/lock", { method: "POST" }); loadVault(); };
    document.getElementById("vt-upload-input").onchange = async e => {
      const fd = new FormData();
      Array.from(e.target.files || []).forEach(f => fd.append("files", f));
      try {
        await api("/api/vault/upload", { method: "POST", body: fd, timeoutMs: 15 * 60 * 1000 });
        toast("已加密存入保险箱", "success");
        loadVault();
      } catch (err) { toast(err.message, "error"); }
    };
    ws.querySelectorAll("[data-vdel]").forEach(b => b.onclick = async () => {
      await api("/api/vault/file/" + encodeURIComponent(b.dataset.vdel), { method: "DELETE" });
      loadVault();
    });
  }

  async function loadTrash() {
    const data = await api(`/api/trash?driveId=${encodeURIComponent(state.activeDriveId)}`);
    state.trashItems = data.items || [];
    const ws = document.getElementById("workspace");
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">回收站</div>
          <div class="panel-sub">已删除的文件可随时一键还原到原路径</div>
        </div>
        ${state.trashItems.length ? '<button class="btn btn-danger" id="btn-empty-trash">清空回收站</button>' : ""}
      </div>
      <div class="card" style="padding:0;overflow:hidden;">
        ${state.trashItems.length === 0 ? '<div class="empty-state"><div class="ic">🗑️</div><div class="title">回收站为空</div></div>' : `
          <table class="file-table">
            <thead><tr><th>名称</th><th>原路径</th><th>大小</th><th>删除时间</th><th>操作</th></tr></thead>
            <tbody>
              ${state.trashItems.map(it => `<tr>
                <td>${it.isDir ? "📁" : "📄"} ${esc(it.name)}</td>
                <td><code>${esc(it.originalPath)}</code></td>
                <td>${fmtBytes(it.size)}</td>
                <td>${fmtDate(it.deletedAt)}</td>
                <td>
                  <button class="btn btn-sm btn-primary" data-tr-restore="${esc(it.id)}">还原</button>
                  <button class="btn btn-sm btn-danger" data-tr-del="${esc(it.id)}">彻底删除</button>
                </td>
              </tr>`).join("")}
            </tbody>
          </table>
        `}
      </div>
    `;
    const emp = document.getElementById("btn-empty-trash");
    if (emp) emp.onclick = async () => {
      if(!confirm("彻底清空回收站？此操作无法撤销。"))return;
      await api("/api/trash/empty", { method: "POST", json: { driveId: state.activeDriveId } });
      toast("已清空回收站", "success");
      loadTrash();
    };
    ws.querySelectorAll("[data-tr-restore]").forEach(b => b.onclick = async () => {
      await api("/api/trash/restore", { method: "POST", json: { driveId: state.activeDriveId, trashId: b.dataset.trRestore } });
      toast("文件已还原", "success");
      loadTrash();
    });
    ws.querySelectorAll("[data-tr-del]").forEach(b => b.onclick = async () => {
      if(!confirm("彻底删除此文件？此操作无法撤销。"))return;
      await api("/api/trash/delete", { method: "POST", json: { driveId: state.activeDriveId, trashId: b.dataset.trDel } });
      loadTrash();
    });
  }

  function playerOptions(current,names){
    const labels={internal:"内置播放器",vlc:"VLC",mpv:"MPV",potplayer:"PotPlayer",qview:"qView",custom:"自定义程序"};
    return names.map(n=>`<option value="${n}" ${(current||"internal")===n?"selected":""}>${labels[n]}</option>`).join("");
  }
  let updateTimer,updateBusy=false;
  function scheduleUpdateCheck(){clearTimeout(updateTimer);if(state.settings.autoUpdate)updateTimer=setTimeout(async()=>{await checkUpdate(false);if(state.settings.autoUpdate)updateTimer=setTimeout(scheduleUpdateCheck,6*60*60*1000);},20000);}
  async function checkUpdate(manual){
    if(updateBusy)return;updateBusy=true;
    const out=document.getElementById("st-update-result"),btn=document.getElementById("st-check-update"),link=document.getElementById("st-update-download");
    if(out)out.textContent="正在检测更新…";if(btn)btn.disabled=true;if(link)link.classList.add("hidden");
    try{const d=await api("/api/update/check",{timeoutMs:15000});const msg=d.available?"发现新版本 "+d.latest:"当前已是最新版本 "+d.current;if(out)out.textContent=msg;if(d.available){if(link){link.href=d.url;link.classList.remove("hidden");}toast(msg,"info");}}
    catch(e){if(out)out.textContent="更新检测失败: "+e.message;else if(manual)toast(e.message,"error");}
    finally{updateBusy=false;if(btn)btn.disabled=false;}
  }
  function renderSettings(ws) {
    const s = state.settings;
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">系统设置</div>
          <div class="panel-sub">CloudDeck v${esc(state.version)}</div>
        </div>
      </div>
      <div class="card">
        <div class="card-title">常用设置</div>
        <div class="form-grid">
          <div class="form-field">
            <label>界面主题</label>
            <select id="st-theme">
              <option value="light" ${s.theme === "light" ? "selected" : ""}>浅色珍珠蓝 (Light)</option>
              <option value="dark" ${s.theme === "dark" ? "selected" : ""}>深邃午夜蓝 (Dark)</option>
            </select>
          </div>
          <div class="form-field">
            <label>界面语言</label>
            <select id="st-lang">
              <option value="zh-CN" ${s.language === "zh-CN" ? "selected" : ""}>简体中文</option>
              <option value="en" ${s.language === "en" ? "selected" : ""}>English</option>
            </select>
          </div>
          <div class="form-field full">
            <label>默认下载保存目录</label>
            <input id="st-dl" value="${esc(s.defaultDownloadDir)}" />
          </div>
          <div class="form-field">
            <label>最大并发传输数 (1–5)</label>
            <input id="st-conc" type="number" min="1" max="5" value="${s.maxConcurrent}" />
          </div>
          <div class="form-field">
            <label>传输限速 (KB/s，0 表示不限速)</label>
            <input id="st-speed" type="number" min="0" value="${s.speedLimitKBps}" />
          </div>
          <div class="form-field">
            <label>保险箱空闲自动锁定 (分钟)</label>
            <input id="st-lock" type="number" min="1" value="${s.autoLockMinutes}" />
          </div>
          <div class="form-field" style="justify-content:center;">
            <label style="display:flex;align-items:center;gap:8px;cursor:pointer;">
              <input id="st-auto" type="checkbox" style="width:18px;height:18px;" ${s.autostart ? "checked" : ""} />
              开机自动启动 (Windows HKCU Run)
            </label>
          </div>
        </div>
      </div>
      <details class="card settings-section" id="st-playback"><summary>播放与图片查看</summary>
        <p class="global-muted">保存一次，双击文件即可按偏好打开。未安装外部应用时会返回内置预览。</p>
        <div class="form-grid">
          <label class="form-field">视频播放器<select id="st-video">${playerOptions(s.videoPlayer,["internal","vlc","mpv","potplayer","custom"])}</select></label>
          <label class="form-field">视频播放器路径（可选）<input id="st-video-path" value="${esc(s.videoExecutable||"")}" placeholder="C:/Program Files/VideoLAN/VLC/vlc.exe"></label>
          <label class="form-field">音乐播放器<select id="st-audio">${playerOptions(s.audioPlayer,["internal","vlc","mpv","custom"])}</select></label>
          <label class="form-field">音乐播放器路径（可选）<input id="st-audio-path" value="${esc(s.audioExecutable||"")}"></label>
          <label class="form-field">图片查看器<select id="st-image">${playerOptions(s.imageViewer,["internal","qview","custom"])}</select></label>
          <label class="form-field">图片查看器路径（可选）<input id="st-image-path" value="${esc(s.imageExecutable||"")}"></label>
          <label class="form-field full"><span><input id="st-ffmpeg" type="checkbox" ${s.ffmpegEnabled?"checked":""}> 启用 FFmpeg 转码预览</span><input id="st-ffmpeg-path" placeholder="FFmpeg executable (PATH)" value="${esc(s.ffmpegPath||"")}"></label>
        </div>
        <div class="cd-actions"><button id="st-media-test" class="btn btn-tonal">检测本地组件</button><a href="https://www.videolan.org/vlc/" target="_blank" rel="noopener noreferrer">VLC</a><a href="https://interversehq.com/qview/download/" target="_blank" rel="noopener noreferrer">qView</a><a href="https://ffmpeg.org/download.html" target="_blank" rel="noopener noreferrer">FFmpeg</a></div><p id="st-media-status" class="global-muted"></p>
      </details>
      <details class="card settings-section" id="st-advanced"><summary>高级设置</summary><label class="form-field"><span><input id="st-autoindex" type="checkbox" ${s.autoIndex?"checked":""}> 自动刷新已建立的搜索索引</span></label><p class="global-muted">本地网盘约半分钟，云端约五分钟轮询，实际取决于扫描耗时。默认关闭。</p></details>
      <details class="card settings-section" id="st-updates"><summary>更新与关于</summary>
        <div class="form-grid">
          <label class="form-field">更新来源<select id="st-update-source"><option value="github" ${s.updateSource!=="mirror"?"selected":""}>GitHub</option><option value="mirror" ${s.updateSource==="mirror"?"selected":""}>国内镜像（自定义）</option></select></label>
          <label class="form-field">镜像 API 地址<input id="st-update-mirror" value="${esc(s.updateMirror||"")}" placeholder="https://…/releases/latest"></label>
          <label class="form-field full"><span><input id="st-autoupdate" type="checkbox" ${s.autoUpdate?"checked":""}> 启动后自动检测更新</span></label>
        </div>
        <div class="cd-actions"><button class="btn btn-primary" id="st-check-update">保存并检测更新</button><a id="st-release-link" href="https://github.com/lwolf4713/CloudDeck/releases" target="_blank" rel="noopener noreferrer">GitHub Releases</a></div>
        <p id="st-update-result" role="status" class="global-muted"></p><a id="st-update-download" class="hidden" target="_blank" rel="noopener noreferrer">打开新版发布页</a>
        <div class="about-section"><h3>CloudDeck v${esc(state.version)}</h3><p>开源个人云存储管理工具</p><dl><dt>开发者邮箱</dt><dd><a href="mailto:WOLFF@muse.ai">WOLFF@muse.ai</a></dd><dt>问题反馈</dt><dd><a href="https://github.com/lwolf4713/CloudDeck/issues" target="_blank" rel="noopener noreferrer">GitHub Issues</a></dd><dt>开源协议</dt><dd>MIT License</dd></dl></div>
      </details>
      <div class="settings-save"><button class="btn btn-primary" id="st-save">保存设置</button></div>
      <details class="card settings-section">
        <summary>115 官方开放平台接入指南</summary>
        <p style="font-size:13px;color:var(--text-2);line-height:1.7;">
          CloudDeck 严格遵循 <strong>115 官方开放平台 (open.115.com)</strong> 正规 OAuth2 PKCE 授权规范，绝不抓取私有 Cookie 或绕过官方限制：<br/>
          1. 前往 <code>https://open.115.com</code> 注册开发者账号并创建应用，获取您的 <strong>AppID</strong>。<br/>
          2. 点击左侧「我的网盘 ＋」→ 选择 <strong>115 官方开放 API</strong>，输入 AppID 后可一键发起官方 PKCE 设备扫码授权，或直接填入已获授权的 Access Token / Refresh Token。<br/>
          3. 如果您已使用 <strong>OpenList / Alist / 群晖 / 绿联 NAS</strong>，也可直接通过 <strong>WebDAV</strong> 协议零门槛挂载。
          4. 开放平台服务正在调整，直连上传仍需官方权限与真实接口验证。
        </p>
      </details>
    `;
    const save=async () => {
      try {
        const next = await api("/api/settings", {
          method: "POST",
          json: {
            theme: document.getElementById("st-theme").value,
            language: document.getElementById("st-lang").value,
            defaultDownloadDir: document.getElementById("st-dl").value.trim(),
            maxConcurrent: parseInt(document.getElementById("st-conc").value || "3", 10),
            speedLimitKBps: parseInt(document.getElementById("st-speed").value || "0", 10),
            autoLockMinutes: parseInt(document.getElementById("st-lock").value || "15", 10),
            autostart: document.getElementById("st-auto").checked,
            autoIndex:document.getElementById("st-autoindex").checked,
            videoPlayer:document.getElementById("st-video").value,videoExecutable:document.getElementById("st-video-path").value.trim(),
            audioPlayer:document.getElementById("st-audio").value,audioExecutable:document.getElementById("st-audio-path").value.trim(),
            imageViewer:document.getElementById("st-image").value,imageExecutable:document.getElementById("st-image-path").value.trim(),
            ffmpegEnabled:document.getElementById("st-ffmpeg").checked,ffmpegPath:document.getElementById("st-ffmpeg-path").value.trim(),
            updateSource:document.getElementById("st-update-source").value,updateMirror:document.getElementById("st-update-mirror").value.trim(),autoUpdate:document.getElementById("st-autoupdate").checked,
          },
        });
        const languageChanged=state.settings.language!==next.language;
        state.settings = next;
        if(languageChanged){location.reload();return false;}
        applyTheme(next.theme);
        applyI18n();
        toast("系统设置已保存", "success");scheduleUpdateCheck();return true;
      } catch (err) { toast(err.message, "error");return false; }
    };
    const syncPreferenceFields=()=>{
      for(const [select,field] of [["st-video","st-video-path"],["st-audio","st-audio-path"],["st-image","st-image-path"]])document.getElementById(field).closest("label").classList.toggle("hidden",document.getElementById(select).value==="internal");
      document.getElementById("st-update-mirror").closest("label").classList.toggle("hidden",document.getElementById("st-update-source").value!=="mirror");
      document.getElementById("st-ffmpeg-path").classList.toggle("hidden",!document.getElementById("st-ffmpeg").checked);
    };
    for(const id of ["st-video","st-audio","st-image","st-update-source","st-ffmpeg"])document.getElementById(id).onchange=syncPreferenceFields;
    syncPreferenceFields();
    document.getElementById("st-save").onclick=save;
    document.getElementById("st-check-update").onclick=async()=>{if(await save())checkUpdate(true);};
    document.getElementById("st-media-test").onclick=async()=>{if(!await save())return;const out=document.getElementById("st-media-status");try{const x=await api("/api/media/status");out.textContent=["vlc","qview","mpv","potplayer","ffmpeg"].map(k=>k+": "+(x[k].available?"已安装":"未检测到")).join(" · ");}catch(e){out.textContent=e.message;}};

  }

  function openDriveModal(existing = null) {
    const d = existing || { type: "webdav", name: "", allowPrivate: true, pathStyle: true, region: "us-east-1" };
    openModal({
      title: existing ? "编辑网盘挂载" : "添加新网盘",
      body: `
        <div class="form-grid">
          <div class="form-field">
            <label>网盘类型</label>
            <select id="dr-type">
              <option value="local" ${d.type === "local" ? "selected" : ""}>本地 / 局域网共享目录</option>
              <option value="webdav" ${d.type === "webdav" ? "selected" : ""}>WebDAV (OpenList / Alist / NAS)</option>
              <option value="s3" ${d.type === "s3" ? "selected" : ""}>S3 兼容存储 (R2 / MinIO / OSS)</option>
              <option value="open115" ${d.type === "open115" ? "selected" : ""}>115 官方开放平台 API (open.115.com)</option>
            </select>
          </div>
          <div class="form-field"><label>显示名称</label><input id="dr-name" value="${esc(d.name)}" placeholder="例如：家庭 NAS / 115 云盘" /></div>
          <div id="dr-fields" class="form-field full"></div>
        </div>
        <div id="dr-test-msg" style="margin-top:10px;font-size:12.5px;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" id="dr-test">测试连接</button>
        <button class="btn btn-tonal" data-close-modal="1">取消</button>
        <button class="btn btn-primary" id="dr-save">保存挂载</button>
      `,
    });

    const renderTypeFields = () => {
      const t = document.getElementById("dr-type").value;
      const box = document.getElementById("dr-fields");
      if (t === "local") {
        box.innerHTML = `<div class="form-field"><label>本地或局域网路径</label><input id="dr-root" value="${esc(d.rootPath || "")}" placeholder="例如：D:\CloudFiles 或 \\NAS\Share" /></div>`;
      } else if (t === "webdav") {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>WebDAV 地址</label><input id="dr-ep" value="${esc(d.endpoint || "")}" placeholder="http://192.168.1.10:5244/dav" /></div>
          <div class="form-field"><label>用户名</label><input id="dr-user" value="${esc(d.username || "")}" /></div>
          <div class="form-field"><label>密码</label><input id="dr-pass" type="password" value="${esc(d.password || "")}" /></div>
          <div class="form-field full"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-lan" type="checkbox" style="width:16px;height:16px;" ${d.allowPrivate !== false ? "checked" : ""} /> 允许访问局域网 / 本机地址 (LAN)</label></div>
        </div>`;
      } else if (t === "s3") {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>Endpoint URL</label><input id="dr-ep" value="${esc(d.endpoint || "")}" placeholder="https://s3.amazonaws.com 或 http://127.0.0.1:9000" /></div>
          <div class="form-field"><label>Bucket</label><input id="dr-bucket" value="${esc(d.bucket || "")}" /></div>
          <div class="form-field"><label>Region</label><input id="dr-region" value="${esc(d.region || "us-east-1")}" /></div>
          <div class="form-field"><label>Access Key</label><input id="dr-ak" value="${esc(d.accessKey || "")}" /></div>
          <div class="form-field"><label>Secret Key</label><input id="dr-sk" type="password" value="${esc(d.secretKey || "")}" /></div>
          <div class="form-field"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-ps" type="checkbox" style="width:16px;height:16px;" ${d.pathStyle !== false ? "checked" : ""} /> Path-Style 模式 (MinIO/R2)</label></div>
          <div class="form-field"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-lan" type="checkbox" style="width:16px;height:16px;" ${d.allowPrivate !== false ? "checked" : ""} /> 允许局域网地址</label></div>
        </div>`;
      } else {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>115 开放平台 AppID (open.115.com)</label><input id="dr-appid" value="${esc(d.appId || "")}" placeholder="填入您在 open.115.com 申请的 AppID" /></div>
          <div class="form-field full"><label>Access Token (Bearer)</label><input id="dr-at" type="password" value="${esc(d.accessToken || "")}" placeholder="官方 OAuth2 授权令牌" /></div>
          <div class="form-field full"><label>Refresh Token (可选，用于自动续期)</label><input id="dr-rt" type="password" value="${esc(d.refreshToken || "")}" /></div>
          <div class="form-field full" style="display:flex;gap:8px;align-items:center;">
            <button type="button" class="btn btn-sm btn-tonal" id="dr-115-pkce">📱 发起官方 PKCE 设备授权</button>
            <span id="dr-115-hint" style="font-size:12px;color:var(--text-3);">严格走 passportapi.115.com 官方 OAuth2 流程</span>
          </div>
        </div>`;
        const pkceBtn = document.getElementById("dr-115-pkce");
        if (pkceBtn) pkceBtn.onclick = async () => {
          const appId = document.getElementById("dr-appid").value.trim();
          const hint = document.getElementById("dr-115-hint");
          try {
            const r = await api("/api/open115/device-code", { method: "POST", json: { appId } });
            hint.textContent = "已获取授权码 UID: " + r.uid + "，请在 115 App 扫码确认后点击测试";
          } catch (err) { hint.textContent = err.message; }
        };
      }
    };
    document.getElementById("dr-type").onchange = renderTypeFields;
    renderTypeFields();

    const collect = () => {
      const t = document.getElementById("dr-type").value;
      const cfg = { id: d.id || "", name: document.getElementById("dr-name").value.trim(), type: t };
      if (t === "local") cfg.rootPath = document.getElementById("dr-root").value.trim();
      else if (t === "webdav") {
        cfg.endpoint = document.getElementById("dr-ep").value.trim();
        cfg.username = document.getElementById("dr-user").value.trim();
        cfg.password = document.getElementById("dr-pass").value;
        cfg.allowPrivate = document.getElementById("dr-lan").checked;
      } else if (t === "s3") {
        cfg.endpoint = document.getElementById("dr-ep").value.trim();
        cfg.bucket = document.getElementById("dr-bucket").value.trim();
        cfg.region = document.getElementById("dr-region").value.trim();
        cfg.accessKey = document.getElementById("dr-ak").value.trim();
        cfg.secretKey = document.getElementById("dr-sk").value;
        cfg.pathStyle = document.getElementById("dr-ps").checked;
        cfg.allowPrivate = document.getElementById("dr-lan").checked;
      } else {
        cfg.appId = document.getElementById("dr-appid").value.trim();
        cfg.accessToken = document.getElementById("dr-at").value.trim();
        cfg.refreshToken = document.getElementById("dr-rt").value.trim();
      }
      return cfg;
    };

    document.getElementById("dr-test").onclick = async () => {
      const msg = document.getElementById("dr-test-msg");
      msg.textContent = "正在测试连接...";
      try {
        const res = await api("/api/drives/test", { method: "POST", json: collect() });
        msg.style.color = res.ok ? "var(--success)" : "var(--danger)";
        msg.textContent = res.ok ? "✅ 连接成功！" : ("❌ 连接失败: " + res.error);
      } catch (err) {
        msg.style.color = "var(--danger)";
        msg.textContent = "❌ " + err.message;
      }
    };

    document.getElementById("dr-save").onclick = async () => {
      try {
        const res = await api("/api/drives", { method: "POST", json: collect() });
        state.activeDriveId = res.drive.id;
        closeModal();
        toast("网盘已保存", "success");
        await bootstrap();
      } catch (err) { toast(err.message, "error"); }
    };
  }

  async function deleteDrive(id) {
    if (state.drives.length <= 1) { toast("至少保留一个网盘", "error"); return; }
    await api("/api/drives/" + encodeURIComponent(id), { method: "DELETE" });
    if (state.activeDriveId === id) state.activeDriveId = "";
    await bootstrap();
    toast("已移除网盘挂载", "success");
  }

  function openBatchRenameModal(paths) {
    if (window.__CD_V11 && window.__CD_V11.openBatchRenameModal) return window.__CD_V11.openBatchRenameModal(paths);
    openModal({
      title: `批量重命名 (${paths.length} 项)`,
      body: `
        <div class="form-grid">
          <div class="form-field"><label>添加前缀</label><input id="br-pre" placeholder="例如：2026_" /></div>
          <div class="form-field"><label>添加后缀</label><input id="br-suf" placeholder="例如：_final" /></div>
          <div class="form-field"><label>查找文本</label><input id="br-find" placeholder="要替换的文字" /></div>
          <div class="form-field"><label>替换为</label><input id="br-rep" placeholder="新文字" /></div>
          <div class="form-field"><label>序号模板 (可选，覆盖上面规则)</label><input id="br-tpl" placeholder="例如：Photo_{n} 或 {name}_{n}" /></div>
          <div class="form-field"><label>起始序号</label><input id="br-start" type="number" min="1" value="1" /></div>
        </div>
        <div id="br-preview" class="hash-box" style="margin-top:12px;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">取消</button>
        <button class="btn btn-primary" id="br-apply">执行重命名</button>
      `,
    });
    const updatePreview = () => {
      const pre = document.getElementById("br-pre").value;
      const suf = document.getElementById("br-suf").value;
      const find = document.getElementById("br-find").value;
      const rep = document.getElementById("br-rep").value;
      const tpl = document.getElementById("br-tpl").value;
      const start = parseInt(document.getElementById("br-start").value || "1", 10);
      const lines = paths.slice(0, 6).map((p, i) => {
        const name = p.split("/").pop();
        const dot = name.lastIndexOf(".");
        const stem = dot > 0 ? name.slice(0, dot) : name;
        const ext = dot > 0 ? name.slice(dot) : "";
        let ns = stem;
        if (tpl) ns = tpl.replaceAll("{n}", String(start + i).padStart(3, "0")).replaceAll("{name}", stem);
        else { if (find) ns = ns.replaceAll(find, rep); ns = pre + ns + suf; }
        return `${esc(name)}  →  <strong>${esc(ns + ext)}</strong>`;
      });
      document.getElementById("br-preview").innerHTML = lines.join("<br/>");
    };
    ["br-pre", "br-suf", "br-find", "br-rep", "br-tpl", "br-start"].forEach(id => {
      document.getElementById(id).oninput = updatePreview;
    });
    updatePreview();

    document.getElementById("br-apply").onclick = async () => {
      try {
        await api("/api/files/batch-rename", {
          method: "POST",
          json: {
            driveId: state.activeDriveId,
            paths,
            prefix: document.getElementById("br-pre").value,
            suffix: document.getElementById("br-suf").value,
            find: document.getElementById("br-find").value,
            replace: document.getElementById("br-rep").value,
            template: document.getElementById("br-tpl").value,
            startNumber: parseInt(document.getElementById("br-start").value || "1", 10),
          },
        });
        closeModal();
        state.selected.clear();
        toast("批量重命名完成", "success");
        loadFiles();
      } catch (err) { toast(err.message, "error"); }
    };
  }

  function openMoveCopyModal(paths, mode, sourceDriveId = state.activeDriveId) {
    const source = state.drives.find(d => d.id === sourceDriveId);
    if (!source) return toast("源网盘不存在", "error");
    const destinations = state.drives.filter(d => d.id === sourceDriveId || d.type !== "open115");
    openModal({
      title: (mode === "move" ? "移动 " : "复制 ") + paths.length + " 项",
      body: `<div class="form-field"><label>源网盘</label><div>${esc(source.name)}</div></div>
        <div class="form-field"><label for="mc-drive">目标网盘</label><select id="mc-drive">${destinations.map(d => `<option value="${esc(d.id)}" ${d.id === sourceDriveId ? "selected" : ""}>${esc(d.name)} · ${esc(d.type)}</option>`).join("")}</select></div>
        <div class="form-field"><label for="mc-target">目标目录（已存在）</label><input id="mc-target" value="${esc(sourceDriveId === state.activeDriveId ? state.currentPath : "/")}" placeholder="/Documents" /></div>
        <div id="mc-notice" class="cross-notice"></div>
        <label id="mc-confirm-label" class="cross-confirm hidden"><input id="mc-confirm" type="checkbox"> 我确认目标文件完整性验证通过后，将源文件移入回收站。</label>`,
      footer: '<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="mc-ok">确认</button>',
    });
    const drive = document.getElementById("mc-drive");
    const target = document.getElementById("mc-target");
    const notice = document.getElementById("mc-notice");
    const confirmBox = document.getElementById("mc-confirm");
    const ok = document.getElementById("mc-ok");
    const refresh = () => {
      const cross = drive.value !== sourceDriveId;
      const unsafeMove = cross && mode === "move" && source.type !== "local";
      document.getElementById("mc-confirm-label").classList.toggle("hidden", !(cross && mode === "move" && !unsafeMove));
      notice.textContent = unsafeMove ? "跨盘移动目前仅支持本地源网盘；其他网盘请使用复制。" : cross ? "跨盘任务进入传输中心。支持文件和文件夹，拒绝同名覆盖；115 直连不能作为目标。S3 单文件暂限 5 GiB。" : "同一网盘内使用原有复制或移动操作。";
      ok.disabled = unsafeMove || (cross && mode === "move" && !confirmBox.checked);
    };
    drive.onchange = () => { target.value = "/"; confirmBox.checked = false; refresh(); };
    confirmBox.onchange = refresh;
    refresh();
    ok.onclick = async () => {
      const cross = drive.value !== sourceDriveId;
      ok.disabled = true;
      try {
        const json = { driveId: sourceDriveId, paths, targetDir: target.value.trim() || "/" };
        if (cross) {
          await api("/api/transfers/cross", {method:"POST",json:{...json,targetDriveId:drive.value,move:mode==="move",confirmMove:confirmBox.checked}});
          closeModal(); state.selected.clear(); state.view="transfers"; state.transferTab="active";
          toast("跨盘任务已加入队列","success"); await loadActiveView();
        } else {
          await api(mode === "move" ? "/api/files/move" : "/api/files/copy", {method:"POST",json});
          closeModal(); state.selected.clear(); toast(mode === "move" ? "移动完成" : "复制完成", "success"); await loadActiveView();
        }
      } catch(err) { toast(err.message,"error"); refresh(); }
    };
  }

  function openFileTagModal(paths) {
    const first = state.items.find(x => x.path === paths[0]);
    const current = new Set(first?.tags || []);
    openModal({
      title: "设置自定义标签",
      body: `<div style="display:flex;flex-wrap:wrap;gap:10px;">
        ${state.tags.map(t => `<label style="display:inline-flex;align-items:center;gap:6px;padding:6px 12px;border-radius:99px;background:var(--surface-2);cursor:pointer;">
          <input type="checkbox" class="ft-chk" value="${esc(t.id)}" ${current.has(t.id) ? "checked" : ""} />
          <span class="tag-dot" style="background:${esc(t.color)}"></span>${esc(t.name)}
        </label>`).join("")}
      </div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="ft-save">应用标签</button>`,
    });
    document.getElementById("ft-save").onclick = async () => {
      const tagIds = Array.from(document.querySelectorAll(".ft-chk:checked")).map(x => x.value);
      await api("/api/files/tags", { method: "POST", json: { driveId: state.activeDriveId, paths, tagIds } });
      closeModal();
      loadFiles();
      toast("标签已更新", "success");
    };
  }

  async function promptMkdir() {
    openModal({
      title: "新建文件夹",
      body: `<div class="form-field"><label>文件夹名称</label><input id="mk-name" placeholder="新建文件夹" autofocus /></div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="mk-ok">创建</button>`,
    });
    document.getElementById("mk-ok").onclick = async () => {
      const name = document.getElementById("mk-name").value.trim();
      if (!name) return;
      const p = state.currentPath === "/" ? "/" + name : state.currentPath + "/" + name;
      try {
        await api("/api/files/mkdir", { method: "POST", json: { driveId: state.activeDriveId, path: p } });
        closeModal();
        loadFiles();
        toast("已创建文件夹: " + name, "success");
      } catch (err) { toast(err.message, "error"); }
    };
  }

  function promptRename(entry) {
    openModal({
      title: "重命名",
      body: `<div class="form-field"><label>新名称</label><input id="rn-name" value="${esc(entry.name)}" /></div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="rn-ok">保存</button>`,
    });
    document.getElementById("rn-ok").onclick = async () => {
      const newName = document.getElementById("rn-name").value.trim();
      if (!newName || newName === entry.name) return closeModal();
      try {
        await api("/api/files/rename", { method: "POST", json: { driveId: state.activeDriveId, oldPath: entry.path, newName } });
        closeModal();
        loadFiles();
        toast("重命名成功", "success");
      } catch (err) { toast(err.message, "error"); }
    };
  }

  async function toggleStar(paths, starred) {
    await api("/api/files/star", { method: "POST", json: { driveId: state.activeDriveId, paths, starred } });
    loadFiles();
    toast(starred ? "已加入星标收藏" : "已取消星标", "success");
  }

  async function deletePaths(paths, permanent) {
    if(!paths.length)return;
    if(!confirm(permanent?"彻底删除所选文件？此操作无法撤销。":"确认删除所选文件？支持回收站的网盘可还原，其他网盘可能永久删除。"))return;
    try {
      await api("/api/files/delete", { method: "POST", json: { driveId: state.activeDriveId, paths, permanent } });
      state.selected.clear();
      toast(permanent ? "已彻底删除" : "已移入回收站", "success");
      loadFiles();
    } catch (err) { toast(err.message, "error"); }
  }

  function batchFeedback(result,requested,label){
    const count=result.transfers?.length||0, failures=result.failures||[];
    toast(label+"："+count+" 个任务已加入队列"+(failures.length?"，"+failures.length+" 个未加入":""),failures.length?"error":"success");
    if(failures.length)openModal({title:"批量传输结果",body:`<div class="cross-notice">${count} / ${requested} 个任务已加入队列。</div><div class="cd-table-scroll"><table class="file-table"><thead><tr><th>文件</th><th>失败原因</th></tr></thead><tbody>${failures.map(f=>`<tr><td>${esc(f.file)}</td><td>${esc(window.CLOUDDECK_SYSTEM_MESSAGE(f.error))}</td></tr>`).join("")}</tbody></table></div>`,footer:'<button class="btn btn-primary" data-close-modal="1">关闭</button>'});
    pollTransfers();
  }
  async function enqueueDownloads(paths) {
    if(!paths.length)return;
    if(paths.length>100){toast("每批最多 100 个文件","error");return;}
    const filePaths=paths;
    try {
      const result=await api("/api/transfers/download", { method:"POST",json:{driveId:state.activeDriveId,paths:filePaths} });
      batchFeedback(result,filePaths.length,"下载");
    }catch(err){if(err.data?.failures)batchFeedback(err.data,filePaths.length,"下载");else toast(err.message,"error");}
  }
  async function uploadFileList(fileList) {
    if (!fileList || !fileList.length) return;
    if(state.view!=="files"||state.category!=="all"||state.starredOnly||state.tagId||state.search){toast("请先打开实际目标文件夹","error");return;}
    if(fileList.length>100){toast("每批最多 100 个文件","error");return;}
    const targetDrive=state.activeDriveId,targetPath=state.currentPath;
    const fd=new FormData();fd.append("driveId",targetDrive);fd.append("path",targetPath);
    Array.from(fileList).forEach(f=>fd.append("files",f));
    try{
      const result=await api("/api/files/upload", { method: "POST", body: fd, timeoutMs: 15 * 60 * 1000 });
      batchFeedback(result,fileList.length,"上传");
      if(state.view==="files"&&state.activeDriveId===targetDrive&&state.currentPath===targetPath)setTimeout(()=>{if(state.view==="files"&&state.activeDriveId===targetDrive&&state.currentPath===targetPath)loadFiles()},600);
    }catch(err){if(err.data?.failures)batchFeedback(err.data,fileList.length,"上传");else toast("上传失败: "+err.message,"error")}
  }

  function openModal({ title, body, footer, wide = false }) {
    const bd = document.getElementById("modal-backdrop");
    const dlg = document.getElementById("modal-dialog");
    dlg.className = "modal-dialog" + (wide ? " wide" : "");
    dlg.innerHTML = `
      <div class="modal-head">
        <div class="modal-title">${esc(title)}</div>
        <button class="icon-btn-xs" data-close-modal="1">✕</button>
      </div>
      <div class="modal-body">${body}</div>
      <div class="modal-foot">${footer || ""}</div>
    `;
    bd.classList.remove("hidden");
  }

  function closeModal() {
    document.getElementById("modal-backdrop").classList.add("hidden");
    document.getElementById("modal-dialog").innerHTML = "";
  }
  window.__closeModal = closeModal;
document.addEventListener("click", (e) => {
  if (e.target && e.target.closest && e.target.closest("[data-close-modal]")) {
    closeModal();
  }
});
document.addEventListener("error", (e) => {
  if (e.target && e.target.tagName === "IMG" && e.target.hasAttribute("data-remove-on-error")) {
    e.target.remove();
  }
}, true);

  function showContextMenu(x, y, items) {
    const menu = document.getElementById("context-menu");
    menu.innerHTML = items.map((it, idx) => {
      if (it.sep) return '<div class="ctx-sep"></div>';
      return `<button class="ctx-item ${it.danger ? "danger" : ""}" data-cidx="${idx}">${esc(it.label)}</button>`;
    }).join("");
    menu.classList.remove("hidden");
    const mw = menu.offsetWidth || 190;
    const mh = menu.offsetHeight || 260;
    menu.style.left = Math.max(4, Math.min(x, window.innerWidth - mw - 10)) + "px";
    menu.style.top = Math.max(4, Math.min(y, window.innerHeight - mh - 10)) + "px";
    menu.querySelectorAll(".ctx-item").forEach(btn => {
      btn.onclick = () => {
        hideContextMenu();
        items[parseInt(btn.dataset.cidx, 10)]?.fn?.();
      };
    });
  }

  function hideContextMenu() {
    document.getElementById("context-menu").classList.add("hidden");
  }

  document.addEventListener("click", () => hideContextMenu());
  document.getElementById("modal-backdrop").addEventListener("click", e => {
    if (e.target.id === "modal-backdrop") closeModal();
  });

  document.querySelectorAll(".nav-item").forEach(btn => {
    btn.addEventListener("click", () => {
      state.view = btn.dataset.view;
      clearTimeout(searchDebounce);state.search="";document.getElementById("search-input").value="";state.locatePending=null;
      state.tagId = "";
      state.starredOnly = btn.dataset.starred === "1";
      state.category = btn.dataset.cat || "all";
      state.selected.clear();
      renderSidebar();
      loadActiveView();
    });
  });

  document.getElementById("btn-add-drive").onclick = () => openDriveModal(null);
  document.getElementById("btn-add-tag").onclick = () => {
    openModal({
      title: "新建自定义标签",
      body: `<div class="form-grid">
        <div class="form-field"><label>标签名称</label><input id="nt-name" placeholder="例如：家庭相册" /></div>
        <div class="form-field"><label>颜色</label><input id="nt-color" type="color" value="#2563EB" style="padding:2px;" /></div>
      </div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">取消</button><button class="btn btn-primary" id="nt-ok">创建</button>`,
    });
    document.getElementById("nt-ok").onclick = async () => {
      try {
        const res = await api("/api/tags", { method: "POST", json: { name: document.getElementById("nt-name").value, color: document.getElementById("nt-color").value } });
        state.tags.push(res.tag);
        closeModal();
        renderSidebar();
        toast("标签已创建", "success");
      } catch (err) { toast(err.message, "error"); }
    };
  };

  document.getElementById("btn-theme-toggle").onclick = async () => {
    const nextTheme = state.settings.theme === "dark" ? "light" : "dark";
    state.settings.theme = nextTheme;
    applyTheme(nextTheme);
    await api("/api/settings", { method: "POST", json: state.settings }).catch(() => {});
  };

  document.getElementById("btn-back").onclick = () => {
    if (state.historyIdx > 0) { state.historyIdx--; state.currentPath = state.history[state.historyIdx]; loadActiveView(); }
  };
  document.getElementById("btn-forward").onclick = () => {
    if (state.historyIdx < state.history.length - 1) { state.historyIdx++; state.currentPath = state.history[state.historyIdx]; loadActiveView(); }
  };
  document.getElementById("btn-up").onclick = () => {
    if (state.currentPath === "/") return;
    const parts = state.currentPath.split("/").filter(Boolean);
    parts.pop();
    navigateTo("/" + parts.join("/"));
  };
  document.getElementById("btn-refresh").onclick = () => loadActiveView();

  let searchDebounce = null;
  document.getElementById("search-input").addEventListener("input", e => {
    state.search = e.target.value.trim();
    clearTimeout(searchDebounce);
    searchDebounce = setTimeout(() => {
      if (["global","media"].includes(state.view)) { window.__CD_V17?.searchFromTop(state.search); return; }
      if (["automation","data","platform"].includes(state.view)) return;
      if (state.view !== "files") state.view = "files";
      loadActiveView();
    }, 220);
  });

  document.getElementById("sort-select").addEventListener("change", e => {
    const [by, dir] = e.target.value.split(":");
    state.sortBy = by;
    state.sortDir = dir;
    if (state.view === "files") loadFiles();
  });

  document.querySelectorAll(".view-btn").forEach(b => {
    b.addEventListener("click", () => {
      state.viewMode = b.dataset.mode;
      document.querySelectorAll(".view-btn").forEach(x => x.classList.toggle("active", x === b));
      if (state.view === "files") { if (state.viewMode === "poster") loadFiles(); else renderFiles(); }
    });
  });

  document.getElementById("btn-mkdir").onclick = promptMkdir;
  const uploadInput = document.getElementById("file-upload-input");
  document.getElementById("btn-upload").onclick = () => uploadInput.click();
  uploadInput.onchange = e => { uploadFileList(e.target.files); e.target.value = ""; };

  document.getElementById("btn-batch-clear").onclick = () => { state.selected.clear(); renderFiles(); updateBatchBar(); };
  document.querySelectorAll("[data-batch]").forEach(btn => {
    btn.onclick = () => {
      const paths = Array.from(state.selected);
      if (!paths.length) return;
      const act = btn.dataset.batch;
      if (act === "download") enqueueDownloads(paths);
      else if (act === "move") openMoveCopyModal(paths, "move");
      else if (act === "copy") openMoveCopyModal(paths, "copy");
      else if (act === "batch-rename") openBatchRenameModal(paths);
      else if (act === "tag") openFileTagModal(paths);
      else if (act === "star") toggleStar(paths, true);
      else if (act === "delete") deletePaths(paths, false);
    };
  });

  document.getElementById("audio-speed").onchange = e => {
    document.getElementById("audio-el").playbackRate = parseFloat(e.target.value);
  };
  document.getElementById("btn-audio-close").onclick = () => {
    const el = document.getElementById("audio-el");
    el.pause();
    el.src = "";
    document.getElementById("audio-bar").classList.add("hidden");
  };

  let dragCounter = 0;
  window.addEventListener("dragenter", e => {
    if (state.view!=="files"||state.category!=="all"||state.starredOnly||state.tagId||state.search) return;
    e.preventDefault();
    dragCounter++;
    document.getElementById("drop-overlay").classList.remove("hidden");
  });
  window.addEventListener("dragover", e => e.preventDefault());
  window.addEventListener("dragleave", () => {
    dragCounter--;
    if (dragCounter <= 0) { dragCounter = 0; document.getElementById("drop-overlay").classList.add("hidden"); }
  });
  window.addEventListener("drop", e => {
    e.preventDefault();
    dragCounter = 0;
    document.getElementById("drop-overlay").classList.add("hidden");
    if (e.dataTransfer?.files?.length && state.view==="files") uploadFileList(e.dataTransfer.files);
  });

  document.addEventListener("keydown", e => {
    if (["INPUT", "TEXTAREA", "SELECT"].includes(document.activeElement?.tagName)) return;
    if (e.key === "Escape") { closeModal(); hideContextMenu(); return; }
    if (state.view !== "files") return;
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "a") {
      e.preventDefault();
      state.items.forEach(x => state.selected.add(x.path));
      renderFiles();
      updateBatchBar();
    } else if (e.key === "F2" && state.selected.size === 1) {
      const p = Array.from(state.selected)[0];
      const entry = state.items.find(x => x.path === p);
      if (entry) promptRename(entry);
    } else if (e.key === "Delete" && state.selected.size > 0) {
      deletePaths(Array.from(state.selected), false);
    } else if (e.key === "Enter" && state.selected.size === 1) {
      const p = Array.from(state.selected)[0];
      const entry = state.items.find(x => x.path === p);
      if (entry) openEntry(entry);
    } else if (e.key === "Backspace") {
      document.getElementById("btn-up").click();
    }
  });

  window.__CD = {
    TOKEN, state, esc, fmtBytes, fmtDate, fileIcon, streamURL, thumbURL, api, toast,
    openModal, closeModal, navigateTo, loadActiveView, loadFiles, renderFiles,
    openEntry, openPreviewModal, deletePaths, enqueueDownloads, pollTransfers, openMoveCopyModal, renderSidebar, openDriveLocation
  };
  document.getElementById("brand-version").onclick=()=>{state.view="settings";loadActiveView();const el=document.getElementById("st-updates");if(el){el.open=true;el.scrollIntoView({block:"nearest"});}};
  bootstrap();
})();
