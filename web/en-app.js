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
        throw new Error("Request timed out, Check the network or drive and retry");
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
      toast("Initialization failed: " + err.message, "error");
    }
  }

  const quotaChecked=new Map(),quotaInflight=new Set();
  function renderQuota(){
    const q=state.quotas[state.activeDriveId],pctEl=document.getElementById("quota-pct"),fillEl=document.getElementById("quota-fill"),detEl=document.getElementById("quota-detail");
    if(q&&q.total>0){const pct=Math.min(100,Math.round(q.used/q.total*100));pctEl.textContent=pct+"%";fillEl.style.width=pct+"%";detEl.textContent=`Used ${fmtBytes(q.used)} / total ${fmtBytes(q.total)}`;}
    else{pctEl.textContent="--";fillEl.style.width="0%";detEl.textContent="Dynamic storage capacity";}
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
          { label: "✏️ Edit drive", fn: () => openDriveModal(drv) },
          { label: "🗑️ Remove mount", danger: true, fn: () => deleteDrive(drv.id) },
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
    for (const id of ["btn-upload", "btn-mkdir", "btn-remote-url"]) {const el=document.getElementById(id);el.disabled=state.view!=="files"||state.category!=="all"||state.starredOnly||!!state.tagId||!!state.search||(readOnlyUpload&&id!=="btn-mkdir");if(id==="btn-upload"||id==="btn-remote-url"){el.title=readOnlyUpload?"115 direct integration does not support uploads yet, use an authorized WebDAV mount":id==="btn-upload"?"Upload files":"Remote download";}}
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
    const drvName = drv ? drv.name : "Drive";
    if (state.view !== "files") {
      const titles = {
        dashboard: "▦ Dashboard",
 automation:"⚡ Automation",
 data:"▤ Data center",
 platform:"◇ Platform",
 global: "⌕ Search all drives",
 media: "▧ Media center",
        photos: "🖼️ Photo timeline",
        transfers: "⇅ Transfers",
        sync: "🔄 Local folder sync",
        vault: "🔐 Encrypted vault",
        trash: "🗑️ Recycle bin",
        settings: "⚙️ Settings",
      };
      bc.innerHTML = `<span class="crumb current">${titles[state.view] || ""}</span>`;
      return;
    }
    if (state.starredOnly) {
      bc.innerHTML = `<span class="crumb current">⭐ Starred</span>`;
      return;
    }
    if (state.tagId) {
      const t = state.tags.find(x => x.id === state.tagId);
      bc.innerHTML = `<span class="crumb current">🏷️ Tags: ${esc(t ? t.name : state.tagId)}</span>`;
      return;
    }
    if (state.category !== "all") {
      const cmap = { image: "Images", video: "Videos", audio: "Audio", doc: "Documents", archive: "Archives" };
      bc.innerHTML = `<span class="crumb current">Categories: ${cmap[state.category] || state.category}</span>`;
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
    if(!state.drives.some(d=>d.id===driveId)){toast("Destination drive was removed, Reconnect the drive","error");return}
    if(dir.startsWith("/.clouddeck-search")){toast("This 115 search result has no real folder path, Cannot locate","error");return}
    if(state.activeDriveId!==driveId){state.activeDriveId=driveId;state.history=["/"];state.historyIdx=0;}
    renderSidebar(); if(state.viewMode==="poster") state.viewMode="grid";
    await navigateTo(dir,file);
  }
  let fileRequestSeq=0,fileController,filePage=0;const filePageSize=120;
  async function loadFiles() {
    const seq=++fileRequestSeq;fileController?.abort();fileController=new AbortController();filePage=0;
    state.items=[];state.selected.clear();updateBatchBar();
    const ws=document.getElementById("workspace");ws.innerHTML='<div class="dashboard-loading"><span class="spinner"></span> Loading folder…</div>';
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
        else toast("Folder opened, but the recorded file may have moved or been deleted","info");
      }
    } catch (err) {
      if(seq!==fileRequestSeq||state.view!=="files"||q.get("driveId")!==state.activeDriveId||q.get("path")!==state.currentPath)return;
      state.locatePending=null;
      ws.innerHTML='<div class="empty-state"><div class="ic">!</div><div class="title">Cannot open folder</div><p></p><button id="file-retry" class="btn btn-primary">Retry</button> <button id="file-home" class="btn btn-tonal">Go to root</button></div>';
      ws.querySelector("p").textContent=err.message;ws.querySelector("#file-retry").onclick=loadFiles;ws.querySelector("#file-home").onclick=()=>navigateTo("/");
      toast("Failed to load files: " + err.message, "error");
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
        <div class="title">This folder is empty</div>
        <div>Click the top-right“Upload files”or drop files here</div>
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
            <button class="card-star ${it.starred ? "starred" : ""}" title="Star">${it.starred ? "⭐" : "☆"}</button>
            <div class="card-thumb">${thumb}</div>
            ${it.isDir?`<button type="button" class="card-name file-open-name" title="${esc(it.name)}" aria-label="Open folder ${esc(it.name)}">${esc(it.name)}</button>`:`<div class="card-name" title="${esc(it.name)}">${esc(it.name)}</div>`}
            <div class="card-meta">
              <span>${it.isDir ? "Folder" : fmtBytes(it.size)}</span>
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
            <th>Name</th>
            <th style="width:140px;">Tags</th>
            <th style="width:110px;">Size</th>
            <th style="width:155px;">Modified</th>
            <th style="width:94px;">Actions</th>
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
                  ${it.isDir?`<button type="button" class="txt file-open-name" title="${esc(it.name)}" aria-label="Open folder ${esc(it.name)}">${esc(it.name)}</button>`:`<span class="txt" title="${esc(it.name)}">${esc(it.name)}</span>`}
                </div>
              </td>
              <td>${renderTagBadges(it.tags)}</td>
              <td>${it.isDir ? "--" : fmtBytes(it.size)}</td>
              <td>${fmtDate(it.modTime)}</td>
              <td style="white-space:nowrap;">
                <button class="icon-btn-xs row-star" title="Star">${it.starred ? "⭐" : "☆"}</button>
                <button class="icon-btn-xs row-more" title="More">⋯</button>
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
    ws.insertAdjacentHTML("beforeend",`<div class="file-pager"><span>${filePage*filePageSize+1}–${Math.min(state.items.length,(filePage+1)*filePageSize)} / ${state.items.length}</span><button class="btn btn-tonal" id="file-prev" ${filePage===0?"disabled":""}>Previous</button><button class="btn btn-tonal" id="file-next" ${filePage>=pages-1?"disabled":""}>Next</button></div>`);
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
      cnt.textContent = `Selected ${state.selected.size} items`;
    } else {
      bar.classList.add("hidden");
    }
  }

  function openFileContextMenu(x, y, entry) {
    const paths = Array.from(state.selected);
    const items = [
      { label: entry.isDir ? "📂 Open folder" : "👁️ Preview / Play", fn: () => openEntry(entry) },
      { label: "⬇ Add to download queue", fn: () => enqueueDownloads(paths) },
      { sep: true },
      { label: "✏️ Rename", fn: () => promptRename(entry) },
      { label: "🔤 Batch rename", fn: () => openBatchRenameModal(paths) },
      { label: "📂 Move to...", fn: () => openMoveCopyModal(paths, "move") },
      { label: "📋 Copy to...", fn: () => openMoveCopyModal(paths, "copy") },
      { label: "🏷️ Set tags", fn: () => openFileTagModal(paths) },
      { label: entry.starred ? "☆ Unstar" : "⭐ Add star", fn: () => toggleStar(paths, !entry.starred) },
      { sep: true },
      { label: "🔍 Properties and checksums (SHA-1/256)", fn: () => openPreviewModal(entry, true) },
      { label: "🗑️ Move to recycle bin", danger: true, fn: () => deletePaths(paths, false) },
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
      try{await api("/api/player/open",{method:"POST",json:{driveId:state.activeDriveId,path:entry.path}});toast("External application launched","success");return;}catch(err){if(state.activeDriveId!==originalDrive)return;toast(err.message+" · "+"Using built-in preview instead","info");}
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
        <button class="btn btn-sm btn-tonal" id="pv-rot">↻ Rotate</button>
      `;
    } else if (entry.category === "video") {
      stageHtml = `<video id="pv-video" controls preload="metadata" src="${url}"></video>`;
      extraControls = `
        <select id="pv-speed" class="select-pill sm">
          <option value="0.5">0.5x</option><option value="0.75">0.75x</option>
          <option value="1" selected>1.0x</option><option value="1.25">1.25x</option>
          <option value="1.5">1.5x</option><option value="2">2.0x</option>
        </select>
        <button class="btn btn-sm btn-tonal" id="pv-pip">📺 Picture-in-picture</button>
        <label class="btn btn-sm btn-tonal" style="cursor:pointer;">💬 Load subtitles(.vtt/.srt)<input id="pv-sub" type="file" accept=".vtt,.srt" hidden /></label>
      `;
    } else if (entry.ext === "pdf") {
      stageHtml = `<iframe src="${url}" title="${esc(entry.name)}"></iframe>`;
    } else if (entry.category === "doc") {
      stageHtml = `<div id="pv-text-wrap" class="preview-code">Loading...</div>`;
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
            ${entry.category==="video"&&state.settings.ffmpegEnabled&&state.desktop?'<button class="btn btn-sm btn-tonal" id="pv-ffmpeg">FFmpeg transcoded preview</button>':""}<button class="btn btn-sm btn-tonal" id="pv-hash">🔐 Calculate SHA-1 / SHA-256</button>
          </div>
          <div style="display:flex;gap:6px;">
            <a class="btn btn-sm btn-tonal" href="${streamURL(state.activeDriveId, entry.path, true)}" download="${esc(entry.name)}" style="text-decoration:none;">⬇ Browser download</a>
            <button class="btn btn-sm btn-primary" id="pv-dl-queue">⇅ Add to download queue</button>
          </div>
        </div>
        <div style="display:grid;grid-template-columns:repeat(3,1fr);gap:10px;margin-top:12px;font-size:12.5px;color:var(--text-2);">
          <div><strong>Path: </strong>${esc(entry.path)}</div>
          <div><strong>Size: </strong>${fmtBytes(entry.size)}</div>
          <div><strong>Modified: </strong>${fmtDate(entry.modTime)}</div>
        </div>
        <div id="pv-hash-out" class="hash-box hidden"></div>
      `,
      footer: `<button class="btn btn-tonal" data-close-modal="1">Close</button>`,
    });

    const img = document.getElementById("pv-img");
    if (img) {
      document.getElementById("pv-zoom-in").onclick = () => { zoom = Math.min(4, zoom + 0.25); img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
      document.getElementById("pv-zoom-out").onclick = () => { zoom = Math.max(0.25, zoom - 0.25); img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
      document.getElementById("pv-rot").onclick = () => { rot = (rot + 90) % 360; img.style.transform = `scale(${zoom}) rotate(${rot}deg)`; };
    }

    const vid = document.getElementById("pv-video");
    if (vid) {
      const transcode=document.getElementById("pv-ffmpeg");if(transcode)transcode.onclick=()=>{if(!confirm("Start transcoded preview?This will use some CPU, seeking is unavailable during transcoding. "))return;vid.src="/api/media/transcode?"+new URLSearchParams({driveId:state.activeDriveId,path:entry.path,token:TOKEN});vid.load();vid.play().catch(()=>{});};
      document.getElementById("pv-speed").onchange = e => { vid.playbackRate = parseFloat(e.target.value); };
      document.getElementById("pv-pip").onclick = () => {
        if (document.pictureInPictureElement) document.exitPictureInPicture();
        else if (vid.requestPictureInPicture) vid.requestPictureInPicture().catch(() => toast("Picture-in-picture is unavailable", "error"));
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
        toast("Subtitle loaded: " + f.name, "success");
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
        document.getElementById("pv-text-wrap").textContent = "Unable to load text preview: " + e.message;
      }
    }

    const hashBtn = document.getElementById("pv-hash");
    const runHash = async () => {
      const box = document.getElementById("pv-hash-out");
      box.classList.remove("hidden");
      box.textContent = "Calculating SHA-1 and SHA-256...";
      try {
        const h = await api(`/api/files/hash?driveId=${encodeURIComponent(state.activeDriveId)}&path=${encodeURIComponent(entry.path)}`);
        box.innerHTML = `<div><strong>SHA-1:</strong> ${esc(h.sha1)}</div><div><strong>SHA-256:</strong> ${esc(h.sha256)}</div>`;
      } catch (err) {
        box.textContent = "Calculation failed: " + err.message;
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
        ws.innerHTML = `<div class="empty-state"><div class="ic">🖼️</div><div class="title">No photos yet</div><div>Upload images to your drive, they will be grouped by capture/or modification date</div></div>`;
        return;
      }
      ws.innerHTML = state.photoGroups.map(g => `
        <div class="photo-group">
          <div class="photo-group-title">${esc(g.label)} <span class="photo-group-count">${g.items.length} photos</span></div>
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
      toast("Failed to load photos: " + err.message, "error");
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
      ws.innerHTML = `<div class="empty-state"><div class="ic">⚠️</div><div class="title">Failed to load dashboard</div><div>${esc(err.message)}</div><button class="btn btn-primary" id="btn-dashboard-retry">Retry</button></div>`;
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
      const statusLabel = d.status === "online" ? "Connected" : d.status==="checking"?"Checking":"Connection issue";
      const quotaText = p === null ? (d.type === "s3" ? "Object storage capacity is managed by its provider" : "Capacity not reported by provider") : `${fmtBytes(q.used)} / ${fmtBytes(q.total)} · Remaining ${fmtBytes(q.free)}`;
      return `<article class="dash-drive-card">
        <div class="dash-drive-head"><span class="dash-drive-icon">${driveIcon(d.type)}</span><div class="dash-drive-name"><strong>${esc(d.name)}</strong><small>${esc(d.type.toUpperCase())}</small></div><span class="dash-health ${d.status === "online" ? "online" : d.status==="checking"?"checking":"offline"}"><i></i>${statusLabel}</span></div>
        <div class="dash-quota-label"><span>Storage</span><b>${p === null ? "—" : `${p.toFixed(1)}%`}</b></div>
        <div class="dash-quota-track"><span style="width:${p === null ? 0 : p}%"></span></div>
        <div class="dash-quota-detail">${esc(quotaText)}</div>
        ${d.error ? `<div class="dash-drive-error">${esc(d.error)}</div>` : ""}
      </article>`;
    }).join("");
    const lastChecked = data.checkedAt ? fmtDate(data.checkedAt) : "—";
    ws.innerHTML = `<section class="dashboard-view">
      <div class="dashboard-welcome"><div><div class="eyebrow">CLOUDDECK WORKSPACE</div><h1>Storage overview</h1><p>View drive connections, capacity and transfer activity. </p></div><button class="btn btn-tonal" id="btn-dashboard-refresh">↻ Refresh status</button></div>
      <div class="dashboard-kpis">
        <article class="dash-kpi"><span class="dash-kpi-icon blue">☁</span><div><strong>${Number(summary.onlineCount) || 0}<small> / ${Number(summary.driveCount) || 0}</small></strong><span>Online drives</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon green">⇅</span><div><strong id="dash-active-count">${Number(summary.activeTransfers) || 0}</strong><span>Active tasks</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon violet">↑</span><div><strong id="dash-upload-speed">${fmtBytes(summary.uploadBps || 0)}<small>/s</small></strong><span>Upload speed</span></div></article>
        <article class="dash-kpi"><span class="dash-kpi-icon cyan">↓</span><div><strong id="dash-download-speed">${fmtBytes(summary.downloadBps || 0)}<small>/s</small></strong><span>Download speed</span></div></article>
      </div>
      <div class="dashboard-section-head"><div><h2>System resources</h2><p>CPU, Live physical memory and non-loopback network sampling, Disk capacity is shown for local drives below. </p></div></div>
      <div id="system-monitor" class="dash-activity-grid" aria-live="polite">
        <div class="dash-activity"><span>CPU usage</span><strong id="sys-cpu">—</strong><small id="sys-cores"></small></div>
        <div class="dash-activity"><span>Physical memory usage</span><strong id="sys-memory">—</strong><small id="sys-memory-detail"></small></div>
        <div class="dash-activity"><span>Go Runtime memory</span><strong id="sys-app-memory">—</strong></div>
        <div class="dash-activity"><span>System network rate</span><strong id="sys-host-network">—</strong><small id="sys-host-network-detail"></small></div>
      </div>
      <div class="dashboard-section-head"><div><h2>Drive connections</h2><p>Connection checks run concurrently; One failing drive does not block others. </p></div><span class="dash-checked">Checked at ${esc(lastChecked)}</span></div>
      ${drives.length ? `<div class="dashboard-drive-grid">${quotaCards}</div>` : `<div class="empty-state"><div class="ic">☁️</div><div class="title">No drives added yet</div><div>Add a 115, WebDAV, S3 or local storage drive. </div><button class="btn btn-primary" id="btn-dashboard-add">＋ Add drive</button></div>`}
      <div class="dashboard-section-head dash-activity-head"><div><h2>Transfer overview</h2><p>Summary of current tasks. </p></div><button class="btn btn-tonal btn-sm" id="btn-dashboard-transfers">Open transfers →</button></div>
      <div class="dash-activity-grid"><div class="dash-activity"><span>Transferring</span><strong id="dash-running-count">${Number(summary.runningTransfers) || 0}</strong></div><div class="dash-activity"><span>Needs attention</span><strong id="dash-failed-count" class="${summary.failedTransfers ? "text-danger" : ""}">${Number(summary.failedTransfers) || 0}</strong></div><div class="dash-activity"><span>Completed total</span><strong id="dash-completed-count">${Number(summary.completedTransfers) || 0}</strong></div><div class="dash-activity"><span>Offline drives</span><strong class="${summary.offlineCount ? "text-warning" : ""}">${Number(summary.offlineCount) || 0}</strong></div></div>
    </section>`;
    document.getElementById("btn-dashboard-refresh")?.addEventListener("click", loadDashboard);
    document.getElementById("btn-dashboard-add")?.addEventListener("click", () => openDriveModal(null));
    document.getElementById("btn-dashboard-transfers")?.addEventListener("click", () => { state.view = "transfers"; loadActiveView(); });
  }

  async function loadTransfers() {
    try{if(await fetchTransfers()&&state.view==="transfers")renderTransfers(true);}
    catch(err){if(state.view==="transfers"){const ws=document.getElementById("workspace");if(!ws.querySelector(".transfer-hero"))ws.innerHTML='<div class="empty-state"><div class="title">Failed to load transfers</div><button class="btn btn-primary" id="transfer-retry-load">Retry</button></div>';ws.querySelector("#transfer-retry-load")?.addEventListener("click",loadTransfers);toast(err.message,"error");}}
  }
  function transferDisplayPath(t){
    const driveName=id=>state.drives.find(d=>d.id===id)?.name||id||"Unknown drive";
    if(t.direction==="download")return driveName(t.driveId)+":"+t.remotePath+" → "+(t.localPath||"Local download folder");
    if(t.direction==="cross")return (t.moveSource?"Cross-drive move":"Cross-drive copy")+" · "+driveName(t.driveId)+":"+t.remotePath+" → "+driveName(t.targetDriveId)+":"+t.targetPath;
    return driveName(t.driveId)+":"+t.remotePath;
  }
  function showPathModal(loc){
    openModal({title:"File location",body:'<div class="form-field"><label>Full folder path</label><textarea id="transfer-copy-path" readonly rows="3"></textarea></div><p>'+esc(loc.directoryMissing?"Original folder no longer exists; You can still copy its recorded path. ":loc.fileMissing?"The file may have moved or been deleted. ":loc.kind==="local"?"This mode cannot open system folders directly, Open this path in your local file manager. ":"Copy this folder path. ")+'</p>',footer:'<button class="btn btn-tonal" data-close-modal="1">Close</button><button class="btn btn-primary" id="transfer-copy-confirm">Copy path</button>'});
    const el=document.getElementById("transfer-copy-path");el.value=loc.displayPath;document.getElementById("transfer-copy-confirm").onclick=async()=>{try{await navigator.clipboard.writeText(el.value);toast("Path copied","success")}catch{el.select();if(document.execCommand("copy"))toast("Path copied","success");else toast("Path selected, Copy manually","info");}};
  }
  async function openTransferLocation(id,copy=false){
    if(transferActionBusy)return;
    transferActionBusy=true;
    try{
      const loc=await api("/api/transfers/"+encodeURIComponent(id)+"/location",{method:"POST"});
      if(state.view!=="transfers")return;
      if(copy){try{await navigator.clipboard.writeText(loc.displayPath);toast("Path copied","success")}catch{showPathModal(loc)};return;}
      if(loc.kind==="drive"){await openDriveLocation(loc.driveId,loc.directory,loc.filePath===loc.directory?"":loc.filePath);return;}
      if(loc.canReveal){try{await api("/api/transfers/"+encodeURIComponent(id)+"/reveal",{method:"POST"});if(loc.fileMissing)toast("Containing folder opened, but the file may have moved or been deleted","info");else toast("Folder opened","success");}catch(e){toast(e.message,"error");showPathModal(loc)}}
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
    const statusLabels = { queued: "Queued", running: "Transferring", paused: "Paused", completed: "Completed", failed: "Failed", canceled: "Canceled" };
    const statusIcons = { queued: "◷", running: "⇅", paused: "Ⅱ", completed: "✓", failed: "!", canceled: "×" };
    ws.innerHTML = `
      <div class="transfer-hero">
        <div class="panel-header">
          <div>
            <div class="panel-title">Transfers</div>
            <div class="panel-sub">Manage uploads, downloads, cross-drive transfers and recovery</div>
          </div>
          <div class="transfer-hero-meta">
            <span class="transfer-meta-chip">Concurrent ${Number(state.settings.maxConcurrent) || 1}</span>
            <span class="transfer-meta-chip">Speed limit ${state.settings.speedLimitKBps > 0 ? fmtBytes(state.settings.speedLimitKBps * 1024) + "/s" : "Unlimited"}</span>
          </div>
        </div>
        <div class="transfer-stats">
          <div class="transfer-stat"><span class="transfer-stat-icon blue">⇅</span><div><strong>${active.length}</strong><small>In progress / Queued</small></div></div>
          <div class="transfer-stat"><span class="transfer-stat-icon green">✓</span><div><strong>${completed}</strong><small>Completed</small></div></div>
          <div class="transfer-stat"><span class="transfer-stat-icon amber">!</span><div><strong>${failed.length}</strong><small>Needs attention</small></div></div>
        </div>
      </div>
      <div class="transfer-toolbar">
        <div class="tabs">
          <button class="tab-btn ${state.transferTab === "active" ? "active" : ""}" data-ttab="active">Task queue <span>${state.transfersActive.length}</span></button>
          <button class="tab-btn ${state.transferTab === "history" ? "active" : ""}" data-ttab="history">Completed history <span>${state.transfersHistory.length}</span></button>
        </div>
        ${state.transferTab === "history" ? '<button class="btn btn-tonal btn-sm" id="btn-clear-hist">Clear history</button>' : '<span class="transfer-toolbar-note">Task status updates every 1.5 seconds</span>'}
      </div>
      <div class="transfer-list card">
        ${list.length === 0 ? `<div class="empty-state"><div class="ic">⇅</div><div class="title">${state.transferTab === "active" ? "No transfer tasks" : "No completed transfers"}</div><div>Upload, download or transfer files across drives, your tasks will appear here</div></div>` : list.map(t => {
          const pct = t.totalBytes > 0 ? Math.min(100, Math.round((t.doneBytes / t.totalBytes) * 100)) : (t.status === "completed" ? 100 : 0);
          const statusText = t.phase === "verifying" && t.status === "running" ? "Verifying integrity" : statusLabels[t.status] || t.status;
          const speedTxt = t.status === "running" && t.speedBps > 0 ? `${fmtBytes(t.speedBps)}/s · about ${Math.max(1, t.etaSeconds)} sec` : statusText;
          const isActive = ["running", "paused", "queued"].includes(t.status);
          const directionLabel = t.direction === "cross" ? (t.moveSource ? "Cross-drive move" : "Cross-drive copy") : t.direction === "upload" ? "Upload" : "Download";
          const driveName = id => state.drives.find(d => d.id === id)?.name || id;
          return `<article class="transfer-row ${t.status === "failed" ? "is-failed" : ""}">
            <div class="transfer-direction ${t.direction === "upload" ? "is-upload" : "is-download"}" aria-label="${directionLabel}">${t.direction === "cross" ? "⇄" : t.direction === "upload" ? "↑" : "↓"}</div>
            <div class="transfer-main">
              <div class="transfer-file-line"><strong title="${esc(t.fileName)}">${esc(t.fileName)}</strong><span class="transfer-status status-${esc(t.status)}"><i>${statusIcons[t.status] || "·"}</i>${esc(statusText)}</span></div>
              <div class="transfer-path" title="${esc(transferDisplayPath(t))}">${t.status==="completed"?`<button type="button" class="transfer-path-button" data-tloc="${esc(t.id)}">${esc(transferDisplayPath(t))}</button>`:esc(transferDisplayPath(t))}</div>
              <div class="transfer-progress-line"><div class="progress-track" role="progressbar" aria-label="${esc(t.fileName)} Transfer progress" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${pct}"><div class="progress-bar" style="width:${pct}%"></div></div><span>${pct}%</span></div>
              <div class="transfer-detail">${fmtBytes(t.doneBytes)} / ${fmtBytes(t.totalBytes)}${t.status === "running" && t.speedBps > 0 ? ` · ${fmtBytes(t.speedBps)}/s` : ""}</div>
              ${t.error ? `<div class="transfer-error">${esc(window.CLOUDDECK_SYSTEM_MESSAGE(t.error))}</div>` : ""}
            </div>
            <div class="transfer-side"><span class="transfer-side-state">${esc(t.status==="completed"?fmtDate(t.completedAt):speedTxt)}</span><div class="transfer-actions">
              ${t.status==="completed"?`<button class="btn btn-sm btn-primary" data-tloc="${esc(t.id)}">Open containing folder</button><button class="btn btn-sm btn-tonal" data-tcopy="${esc(t.id)}">Copy path</button>`:""}
              ${t.status === "running" && t.phase !== "verifying" ? `<button class="btn btn-sm btn-tonal" data-tact="pause" data-tid="${esc(t.id)}">Pause</button>` : ""}
              ${t.status === "paused" ? `<button class="btn btn-sm btn-primary" data-tact="resume" data-tid="${esc(t.id)}">Resume</button>` : ""}
              ${t.status === "failed" || t.status === "canceled" ? `<button class="btn btn-sm btn-tonal" data-tact="retry" data-tid="${esc(t.id)}">Retry</button>` : ""}
              ${["failed","canceled"].includes(t.status) ? `<button class="btn btn-sm btn-tonal" data-tact="forget" data-tid="${esc(t.id)}">Remove</button>` : ""}
              ${isActive ? `<button class="btn btn-sm btn-danger" data-tact="cancel" data-tid="${esc(t.id)}">Cancel</button>` : ""}
            </div></div>
          </article>`;
        }).join("")}
      </div>
      <div class="transfer-footnote">Failed downloads can resume from saved checkpoints, including after restart; Resumed transfers are verified. Cross-drive transfers refuse existing targets, Moves recycle the source after verification. </div>
    `;
    ws.querySelectorAll("[data-ttab]").forEach(b => b.onclick = () => { state.transferTab = b.dataset.ttab; renderTransfers(true); });
    ws.querySelectorAll("[data-tloc]").forEach(b=>b.onclick=()=>openTransferLocation(b.dataset.tloc));
    ws.querySelectorAll("[data-tcopy]").forEach(b=>b.onclick=()=>openTransferLocation(b.dataset.tcopy,true));
    ws.onpointerdown=()=>{if(state.view==="transfers")transferHoldUntil=Date.now()+1800;};
    ws.querySelectorAll("[data-tact]").forEach(b => b.onclick = async () => {
      if(transferActionBusy)return;
      if (b.dataset.tact === "forget" && !confirm("Remove this stopped task and its managed temporary file?Transferred destination files will not be deleted. ")) return;
      transferActionBusy=true;
      b.disabled = true;
      try { await api(`/api/transfers/${encodeURIComponent(b.dataset.tid)}/${b.dataset.tact}`, { method: "POST" }); await loadTransfers(); }
      catch (err) { toast("Action failed: " + err.message, "error"); b.disabled = false; } finally{transferActionBusy=false;}
    });
    const clr = document.getElementById("btn-clear-hist");
    if (clr) clr.onclick = async () => {if(!confirm("Clear completed history?Transferred files will not be deleted. "))return;try{await api("/api/transfers/history",{method:"DELETE"});await loadTransfers();}catch(e){toast(e.message,"error")}};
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
          <div class="panel-title">Local folder sync and backup</div>
          <div class="panel-sub">Incrementally upload or mirror a local folder to a mounted drive, Supports Dry-Run preview and conflict policies</div>
        </div>
        <button class="btn btn-primary" id="btn-new-sync">＋ New sync task</button>
      </div>
      ${state.syncTasks.length === 0 ? '<div class="card"><div class="empty-state"><div class="ic">🔄</div><div class="title">No sync tasks yet</div><div>Click the top-right“New sync task”, Supports incremental uploads, mirroring and scheduled runs</div></div></div>' : state.syncTasks.map(t => `
        <div class="card">
          <div style="display:flex;justify-content:space-between;align-items:center;margin-bottom:8px;">
            <div>
              <strong style="font-size:15px;">${esc(t.name)}</strong>
              <span class="status-pill ${esc(t.lastStatus || "")}" style="margin-left:8px;">${t.mode === "mirror" ? "Mirror sync" : "Incremental upload"}</span>
              <span class="status-pill" style="margin-left:4px;">Conflict: ${esc(t.conflictRule)}</span>
              ${t.intervalMinutes > 0 ? `<span class="status-pill" style="margin-left:4px;">Every ${t.intervalMinutes} minutes</span>` : ""}
            </div>
            <div style="display:flex;gap:6px;">
              <button class="btn btn-sm btn-tonal" data-sync-dry="${esc(t.id)}">🔍 Preview (Dry-Run)</button>
              <button class="btn btn-sm btn-primary" data-sync-run="${esc(t.id)}">▶ Sync now</button>
              <button class="btn btn-sm btn-danger" data-sync-del="${esc(t.id)}">Delete</button>
            </div>
          </div>
          <div style="font-size:12.5px;color:var(--text-2);">
            Local directory: <code>${esc(t.localDir)}</code> → Cloud destination: <code>${esc(t.remoteDir)}</code>
          </div>
          ${t.lastSummary ? `<div style="font-size:12px;color:var(--text-3);margin-top:6px;">Last run: ${fmtDate(t.lastRunAt)} · ${esc(t.lastSummary)}</div>` : ""}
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
          title: `🔍 Sync preview — ${task.name}`,
          wide: true,
          body: `
            <div style="margin-bottom:10px;font-weight:600;">Expected uploads ${res.uploaded} items · Delete ${res.deleted} items · Skip ${res.skipped} items</div>
            <table class="file-table compact">
              <thead><tr><th>Actions</th><th>Destination path</th><th>Size</th><th>Reason</th></tr></thead>
              <tbody>${(res.actions || []).map(a => `<tr><td><span class="status-pill">${esc(a.action)}</span></td><td>${esc(a.remotePath)}</td><td>${fmtBytes(a.size)}</td><td>${esc(a.reason)}</td></tr>`).join("")}</tbody>
            </table>
          `,
          footer: `<button class="btn btn-tonal" data-close-modal="1">Close</button>`,
        });
      } catch (err) { toast("Preview failed: " + err.message, "error"); }
    });
    ws.querySelectorAll("[data-sync-run]").forEach(b => b.onclick = async () => {
      try {
        const res = await api("/api/sync/run", { method: "POST", json: { id: b.dataset.syncRun } });
        toast(`Sync complete: Upload ${res.uploaded}, Delete ${res.deleted}, Skip ${res.skipped}`, "success");
        loadSync();
      } catch (err) { toast("Sync failed: " + err.message, "error"); }
    });
    ws.querySelectorAll("[data-sync-del]").forEach(b => b.onclick = async () => {
      await api("/api/sync/tasks/" + encodeURIComponent(b.dataset.syncDel), { method: "DELETE" });
      loadSync();
    });
  }

  function openSyncModal() {
    openModal({
      title: "New local folder sync task",
      body: `
        <div class="form-grid">
          <div class="form-field full"><label>Task name</label><input id="sy-name" placeholder="e.g.: Daily work document backup" /></div>
          <div class="form-field full"><label>Local folder path</label><input id="sy-local" placeholder="e.g.: C:\Users\Me\Documents" /></div>
          <div class="form-field"><label>Destination drive</label>
            <select id="sy-drive">${state.drives.map(d => `<option value="${esc(d.id)}">${esc(d.name)}</option>`).join("")}</select>
          </div>
          <div class="form-field"><label>Cloud destination folder</label><input id="sy-remote" value="/Backups" /></div>
          <div class="form-field"><label>Sync mode</label>
            <select id="sy-mode"><option value="incremental">Incremental upload</option><option value="mirror">Mirror sync (remove extra destination files)</option></select>
          </div>
          <div class="form-field"><label>Conflict policy</label>
            <select id="sy-conflict"><option value="overwrite">Overwrite destination</option><option value="skip">Skip conflicts</option><option value="keep_both">Keep both</option></select>
          </div>
          <div class="form-field full"><label>Scheduled interval (minutes, 0 means manual only)</label><input id="sy-interval" type="number" min="0" value="0" /></div>
        </div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">Cancel</button>
        <button class="btn btn-primary" id="sy-save">Save task</button>
      `,
    });
    document.getElementById("sy-save").onclick = async () => {
      try {
        await api("/api/sync/tasks", {
          method: "POST",
          json: {
            name: document.getElementById("sy-name").value.trim() || "Untitled sync task",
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
        toast("Sync task saved", "success");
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
        <h2 style="margin-bottom:6px;">Initialize encrypted vault</h2>
        <p style="font-size:13px;color:var(--text-2);margin-bottom:18px;">Uses PBKDF2-SHA256 (200,000 iterations) + AES-256-GCM local encryption, to protect sensitive files and private documents</p>
        <div class="form-field" style="text-align:left;margin-bottom:12px;">
          <label>Set master password (At least 6 characters)</label>
          <input id="vt-pass" type="password" placeholder="Enter the vault master password" />
        </div>
        <button class="btn btn-primary" id="vt-init" style="width:100%;">Create and unlock vault</button>
      </div>`;
      document.getElementById("vt-init").onclick = async () => {
        try {
          await api("/api/vault/init", { method: "POST", json: { passphrase: document.getElementById("vt-pass").value } });
          toast("Vault created and unlocked", "success");
          loadVault();
        } catch (err) { toast(err.message, "error"); }
      };
      return;
    }
    if (!state.vault.unlocked) {
      ws.innerHTML = `<div class="card vault-lock-box">
        <div class="vault-icon">🔒</div>
        <h2 style="margin-bottom:6px;">Vault is locked</h2>
        <p style="font-size:13px;color:var(--text-2);margin-bottom:18px;">Enter the master password to decrypt your private files (Idle ${state.vault.autoLockMinutes} minutes until automatic lock)</p>
        <div class="form-field" style="text-align:left;margin-bottom:12px;">
          <label>Master password</label>
          <input id="vt-pass" type="password" placeholder="Enter master password" />
        </div>
        <button class="btn btn-primary" id="vt-unlock" style="width:100%;">Unlock vault</button>
      </div>`;
      const doUnlock = async () => {
        try {
          await api("/api/vault/unlock", { method: "POST", json: { passphrase: document.getElementById("vt-pass").value } });
          toast("Vault unlocked", "success");
          loadVault();
        } catch (err) { toast("Incorrect password or unlock failed", "error"); }
      };
      document.getElementById("vt-unlock").onclick = doUnlock;
      document.getElementById("vt-pass").onkeydown = e => { if (e.key === "Enter") doUnlock(); };
      return;
    }

    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">🔓 Encrypted vault (Unlocked)</div>
          <div class="panel-sub">AES-256-GCM Local encrypted storage · total ${state.vaultFiles.length} private files</div>
        </div>
        <div style="display:flex;gap:8px;">
          <label class="btn btn-primary" style="cursor:pointer;">＋ Encrypt and add files<input id="vt-upload-input" type="file" multiple hidden /></label>
          <button class="btn btn-tonal" id="vt-lock">🔒 Lock now</button>
        </div>
      </div>
      <div class="card" style="padding:0;overflow:hidden;">
        ${state.vaultFiles.length === 0 ? '<div class="empty-state"><div class="ic">🔐</div><div class="title">Vault is empty</div><div>Click“Encrypt and add files”Protect important identity documents, contracts or private files</div></div>' : `
          <table class="file-table">
            <thead><tr><th>Filename</th><th>Size</th><th>SHA-256</th><th>Added at</th><th>Actions</th></tr></thead>
            <tbody>
              ${state.vaultFiles.map(it => `<tr>
                <td><strong>🔒 ${esc(it.name)}</strong></td>
                <td>${fmtBytes(it.size)}</td>
                <td><code style="font-size:11px;">${esc((it.sha256 || "").slice(0, 16))}…</code></td>
                <td>${fmtDate(it.addedAt)}</td>
                <td>
                  <a class="btn btn-sm btn-tonal" href="/api/vault/file/${encodeURIComponent(it.id)}?download=1&token=${encodeURIComponent(TOKEN)}" download="${esc(it.name)}" style="text-decoration:none;">Decrypt and download</a>
                  <button class="btn btn-sm btn-danger" data-vdel="${esc(it.id)}">Delete</button>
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
        toast("Encrypted and stored in vault", "success");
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
          <div class="panel-title">Recycle bin</div>
          <div class="panel-sub">Restore deleted files to their original paths where supported</div>
        </div>
        ${state.trashItems.length ? '<button class="btn btn-danger" id="btn-empty-trash">Empty recycle bin</button>' : ""}
      </div>
      <div class="card" style="padding:0;overflow:hidden;">
        ${state.trashItems.length === 0 ? '<div class="empty-state"><div class="ic">🗑️</div><div class="title">Recycle bin is empty</div></div>' : `
          <table class="file-table">
            <thead><tr><th>Name</th><th>Original path</th><th>Size</th><th>Deleted at</th><th>Actions</th></tr></thead>
            <tbody>
              ${state.trashItems.map(it => `<tr>
                <td>${it.isDir ? "📁" : "📄"} ${esc(it.name)}</td>
                <td><code>${esc(it.originalPath)}</code></td>
                <td>${fmtBytes(it.size)}</td>
                <td>${fmtDate(it.deletedAt)}</td>
                <td>
                  <button class="btn btn-sm btn-primary" data-tr-restore="${esc(it.id)}">Restore</button>
                  <button class="btn btn-sm btn-danger" data-tr-del="${esc(it.id)}">Delete permanently</button>
                </td>
              </tr>`).join("")}
            </tbody>
          </table>
        `}
      </div>
    `;
    const emp = document.getElementById("btn-empty-trash");
    if (emp) emp.onclick = async () => {
      if(!confirm("Permanently empty recycle bin?This cannot be undone. "))return;
      await api("/api/trash/empty", { method: "POST", json: { driveId: state.activeDriveId } });
      toast("Recycle bin emptied", "success");
      loadTrash();
    };
    ws.querySelectorAll("[data-tr-restore]").forEach(b => b.onclick = async () => {
      await api("/api/trash/restore", { method: "POST", json: { driveId: state.activeDriveId, trashId: b.dataset.trRestore } });
      toast("File restored", "success");
      loadTrash();
    });
    ws.querySelectorAll("[data-tr-del]").forEach(b => b.onclick = async () => {
      if(!confirm("Permanently delete this file?This cannot be undone. "))return;
      await api("/api/trash/delete", { method: "POST", json: { driveId: state.activeDriveId, trashId: b.dataset.trDel } });
      loadTrash();
    });
  }

  function playerOptions(current,names){
    const labels={internal:"Built-in player",vlc:"VLC",mpv:"MPV",potplayer:"PotPlayer",qview:"qView",custom:"Custom application"};
    return names.map(n=>`<option value="${n}" ${(current||"internal")===n?"selected":""}>${labels[n]}</option>`).join("");
  }
  let updateTimer,updateBusy=false;
  function scheduleUpdateCheck(){clearTimeout(updateTimer);if(state.settings.autoUpdate)updateTimer=setTimeout(async()=>{await checkUpdate(false);if(state.settings.autoUpdate)updateTimer=setTimeout(scheduleUpdateCheck,6*60*60*1000);},20000);}
  async function checkUpdate(manual){
    if(updateBusy)return;updateBusy=true;
    const out=document.getElementById("st-update-result"),btn=document.getElementById("st-check-update"),link=document.getElementById("st-update-download");
    if(out)out.textContent="Checking for updates…";if(btn)btn.disabled=true;if(link)link.classList.add("hidden");
    try{const d=await api("/api/update/check",{timeoutMs:15000});const msg=d.available?"New version available "+d.latest:"You are running the latest version "+d.current;if(out)out.textContent=msg;if(d.available){if(link){link.href=d.url;link.classList.remove("hidden");}toast(msg,"info");}}
    catch(e){if(out)out.textContent="Update check failed: "+e.message;else if(manual)toast(e.message,"error");}
    finally{updateBusy=false;if(btn)btn.disabled=false;}
  }
  function renderSettings(ws) {
    const s = state.settings;
    ws.innerHTML = `
      <div class="panel-header">
        <div>
          <div class="panel-title">Settings</div>
          <div class="panel-sub">CloudDeck v${esc(state.version)}</div>
        </div>
      </div>
      <div class="card">
        <div class="card-title">General settings</div>
        <div class="form-grid">
          <div class="form-field">
            <label>Theme</label>
            <select id="st-theme">
              <option value="light" ${s.theme === "light" ? "selected" : ""}>Light (Light)</option>
              <option value="dark" ${s.theme === "dark" ? "selected" : ""}>Dark (Dark)</option>
            </select>
          </div>
          <div class="form-field">
            <label>Language</label>
            <select id="st-lang">
              <option value="zh-CN" ${s.language === "zh-CN" ? "selected" : ""}>Simplified Chinese</option>
              <option value="en" ${s.language === "en" ? "selected" : ""}>English</option>
            </select>
          </div>
          <div class="form-field full">
            <label>Default download folder</label>
            <input id="st-dl" value="${esc(s.defaultDownloadDir)}" />
          </div>
          <div class="form-field">
            <label>Max concurrent transfers (1–5)</label>
            <input id="st-conc" type="number" min="1" max="5" value="${s.maxConcurrent}" />
          </div>
          <div class="form-field">
            <label>Transfer speed limit (KB/s, 0 means unlimited)</label>
            <input id="st-speed" type="number" min="0" value="${s.speedLimitKBps}" />
          </div>
          <div class="form-field">
            <label>Vault auto-lock idle time (minutes)</label>
            <input id="st-lock" type="number" min="1" value="${s.autoLockMinutes}" />
          </div>
          <div class="form-field" style="justify-content:center;">
            <label style="display:flex;align-items:center;gap:8px;cursor:pointer;">
              <input id="st-auto" type="checkbox" style="width:18px;height:18px;" ${s.autostart ? "checked" : ""} />
              Launch at startup (Windows HKCU Run)
            </label>
          </div>
        </div>
      </div>
      <details class="card settings-section" id="st-playback"><summary>Playback and image viewing</summary>
        <p class="global-muted">Save once, double-click files to open with your preference. Falls back to built-in preview if external software is unavailable. </p>
        <div class="form-grid">
          <label class="form-field">Video player<select id="st-video">${playerOptions(s.videoPlayer,["internal","vlc","mpv","potplayer","custom"])}</select></label>
          <label class="form-field">Video player executable (optional)<input id="st-video-path" value="${esc(s.videoExecutable||"")}" placeholder="C:/Program Files/VideoLAN/VLC/vlc.exe"></label>
          <label class="form-field">Music player<select id="st-audio">${playerOptions(s.audioPlayer,["internal","vlc","mpv","custom"])}</select></label>
          <label class="form-field">Music player executable (optional)<input id="st-audio-path" value="${esc(s.audioExecutable||"")}"></label>
          <label class="form-field">Image viewer<select id="st-image">${playerOptions(s.imageViewer,["internal","qview","custom"])}</select></label>
          <label class="form-field">Image viewer executable (optional)<input id="st-image-path" value="${esc(s.imageExecutable||"")}"></label>
          <label class="form-field full"><span><input id="st-ffmpeg" type="checkbox" ${s.ffmpegEnabled?"checked":""}> Enable FFmpeg transcoded preview</span><input id="st-ffmpeg-path" placeholder="FFmpeg executable (PATH)" value="${esc(s.ffmpegPath||"")}"></label>
        </div>
        <div class="cd-actions"><button id="st-media-test" class="btn btn-tonal">Detect installed components</button><a href="https://www.videolan.org/vlc/" target="_blank" rel="noopener noreferrer">VLC</a><a href="https://interversehq.com/qview/download/" target="_blank" rel="noopener noreferrer">qView</a><a href="https://ffmpeg.org/download.html" target="_blank" rel="noopener noreferrer">FFmpeg</a></div><p id="st-media-status" class="global-muted"></p>
      </details>
      <details class="card settings-section" id="st-advanced"><summary>Advanced settings</summary><label class="form-field"><span><input id="st-autoindex" type="checkbox" ${s.autoIndex?"checked":""}> Automatically refresh existing search indexes</span></label><p class="global-muted">Local drives approximately every half minute, cloud drives approximately every five minutes, actual timing depends on scan duration. Off by default. </p></details>
      <details class="card settings-section" id="st-updates"><summary>Updates and About</summary>
        <div class="form-grid">
          <label class="form-field">Update source<select id="st-update-source"><option value="github" ${s.updateSource!=="mirror"?"selected":""}>GitHub</option><option value="mirror" ${s.updateSource==="mirror"?"selected":""}>Domestic mirror (Custom)</option></select></label>
          <label class="form-field">mirror API Address<input id="st-update-mirror" value="${esc(s.updateMirror||"")}" placeholder="https://…/releases/latest"></label>
          <label class="form-field full"><span><input id="st-autoupdate" type="checkbox" ${s.autoUpdate?"checked":""}> Automatically check for updates after startup</span></label>
        </div>
        <div class="cd-actions"><button class="btn btn-primary" id="st-check-update">Save and check for updates</button><a id="st-release-link" href="https://github.com/lwolf4713/CloudDeck/releases" target="_blank" rel="noopener noreferrer">GitHub Releases</a></div>
        <p id="st-update-result" role="status" class="global-muted"></p><a id="st-update-download" class="hidden" target="_blank" rel="noopener noreferrer">Open latest release page</a>
        <div class="about-section"><h3>CloudDeck v${esc(state.version)}</h3><p>Open-source personal cloud storage manager</p><dl><dt>Developer email</dt><dd><a href="mailto:WOLFF@muse.ai">WOLFF@muse.ai</a></dd><dt>Feedback</dt><dd><a href="https://github.com/lwolf4713/CloudDeck/issues" target="_blank" rel="noopener noreferrer">GitHub Issues</a></dd><dt>License</dt><dd>MIT License</dd></dl></div>
      </details>
      <div class="settings-save"><button class="btn btn-primary" id="st-save">Save settings</button></div>
      <details class="card settings-section">
        <summary>115 Official open platform setup guide</summary>
        <p style="font-size:13px;color:var(--text-2);line-height:1.7;">
          CloudDeck follows the <strong>115 official open platform (open.115.com)</strong> official OAuth2 PKCE authorization standards, Never scrapes private Cookie or bypasses official restrictions: <br/>
          1. Go to <code>https://open.115.com</code> Register a developer account and create an app, Get your <strong>AppID</strong>. <br/>
          2. Click on the left“My drives ＋”→ Select <strong>115 Official open API</strong>, Enter AppID to start the official PKCE device QR authorization, or enter an existing authorized Access Token / Refresh Token. <br/>
          3. If you already use <strong>OpenList / Alist / Synology / UGREEN NAS</strong>, you can also connect via <strong>WebDAV</strong> protocol. 
          4. The open platform service is undergoing changes, direct uploads still require official permission and live API verification. 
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
        toast("Settings saved", "success");scheduleUpdateCheck();return true;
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
    document.getElementById("st-media-test").onclick=async()=>{if(!await save())return;const out=document.getElementById("st-media-status");try{const x=await api("/api/media/status");out.textContent=["vlc","qview","mpv","potplayer","ffmpeg"].map(k=>k+": "+(x[k].available?"Detected":"Not detected")).join(" · ");}catch(e){out.textContent=e.message;}};

  }

  function openDriveModal(existing = null) {
    const d = existing || { type: "webdav", name: "", allowPrivate: true, pathStyle: true, region: "us-east-1" };
    openModal({
      title: existing ? "Edit drive mount" : "Add new drive",
      body: `
        <div class="form-grid">
          <div class="form-field">
            <label>Drive type</label>
            <select id="dr-type">
              <option value="local" ${d.type === "local" ? "selected" : ""}>Local / Network shared folder</option>
              <option value="webdav" ${d.type === "webdav" ? "selected" : ""}>WebDAV (OpenList / Alist / NAS)</option>
              <option value="s3" ${d.type === "s3" ? "selected" : ""}>S3 compatible storage (R2 / MinIO / OSS)</option>
              <option value="open115" ${d.type === "open115" ? "selected" : ""}>115 official open platform API (open.115.com)</option>
            </select>
          </div>
          <div class="form-field"><label>Display name</label><input id="dr-name" value="${esc(d.name)}" placeholder="e.g.: Home NAS / 115 Cloud drive" /></div>
          <div id="dr-fields" class="form-field full"></div>
        </div>
        <div id="dr-test-msg" style="margin-top:10px;font-size:12.5px;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" id="dr-test">Test connection</button>
        <button class="btn btn-tonal" data-close-modal="1">Cancel</button>
        <button class="btn btn-primary" id="dr-save">Save mount</button>
      `,
    });

    const renderTypeFields = () => {
      const t = document.getElementById("dr-type").value;
      const box = document.getElementById("dr-fields");
      if (t === "local") {
        box.innerHTML = `<div class="form-field"><label>Local or network path</label><input id="dr-root" value="${esc(d.rootPath || "")}" placeholder="e.g.: D:\CloudFiles or \\NAS\Share" /></div>`;
      } else if (t === "webdav") {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>WebDAV Address</label><input id="dr-ep" value="${esc(d.endpoint || "")}" placeholder="http://192.168.1.10:5244/dav" /></div>
          <div class="form-field"><label>Username</label><input id="dr-user" value="${esc(d.username || "")}" /></div>
          <div class="form-field"><label>Password</label><input id="dr-pass" type="password" value="${esc(d.password || "")}" /></div>
          <div class="form-field full"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-lan" type="checkbox" style="width:16px;height:16px;" ${d.allowPrivate !== false ? "checked" : ""} /> Allow LAN access / local addresses (LAN)</label></div>
        </div>`;
      } else if (t === "s3") {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>Endpoint URL</label><input id="dr-ep" value="${esc(d.endpoint || "")}" placeholder="https://s3.amazonaws.com or http://127.0.0.1:9000" /></div>
          <div class="form-field"><label>Bucket</label><input id="dr-bucket" value="${esc(d.bucket || "")}" /></div>
          <div class="form-field"><label>Region</label><input id="dr-region" value="${esc(d.region || "us-east-1")}" /></div>
          <div class="form-field"><label>Access Key</label><input id="dr-ak" value="${esc(d.accessKey || "")}" /></div>
          <div class="form-field"><label>Secret Key</label><input id="dr-sk" type="password" value="${esc(d.secretKey || "")}" /></div>
          <div class="form-field"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-ps" type="checkbox" style="width:16px;height:16px;" ${d.pathStyle !== false ? "checked" : ""} /> Path-Style mode (MinIO/R2)</label></div>
          <div class="form-field"><label style="display:flex;align-items:center;gap:6px;"><input id="dr-lan" type="checkbox" style="width:16px;height:16px;" ${d.allowPrivate !== false ? "checked" : ""} /> Allow LAN addresses</label></div>
        </div>`;
      } else {
        box.innerHTML = `<div class="form-grid">
          <div class="form-field full"><label>115 Open platform AppID (open.115.com)</label><input id="dr-appid" value="${esc(d.appId || "")}" placeholder="Enter the open.115.com requested at AppID" /></div>
          <div class="form-field full"><label>Access Token (Bearer)</label><input id="dr-at" type="password" value="${esc(d.accessToken || "")}" placeholder="Official OAuth2 Authorization token" /></div>
          <div class="form-field full"><label>Refresh Token (optional, for automatic renewal)</label><input id="dr-rt" type="password" value="${esc(d.refreshToken || "")}" /></div>
          <div class="form-field full" style="display:flex;gap:8px;align-items:center;">
            <button type="button" class="btn btn-sm btn-tonal" id="dr-115-pkce">📱 Start official PKCE device authorization</button>
            <span id="dr-115-hint" style="font-size:12px;color:var(--text-3);">Uses passportapi.115.com Official OAuth2 flow</span>
          </div>
        </div>`;
        const pkceBtn = document.getElementById("dr-115-pkce");
        if (pkceBtn) pkceBtn.onclick = async () => {
          const appId = document.getElementById("dr-appid").value.trim();
          const hint = document.getElementById("dr-115-hint");
          try {
            const r = await api("/api/open115/device-code", { method: "POST", json: { appId } });
            hint.textContent = "Authorization code received UID: " + r.uid + ", Please 115 App Scan and confirm, then test";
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
      msg.textContent = "Testing connection...";
      try {
        const res = await api("/api/drives/test", { method: "POST", json: collect() });
        msg.style.color = res.ok ? "var(--success)" : "var(--danger)";
        msg.textContent = res.ok ? "✅ Connection successful!" : ("❌ Connection failed: " + res.error);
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
        toast("Drive saved", "success");
        await bootstrap();
      } catch (err) { toast(err.message, "error"); }
    };
  }

  async function deleteDrive(id) {
    if (state.drives.length <= 1) { toast("Keep at least one drive", "error"); return; }
    await api("/api/drives/" + encodeURIComponent(id), { method: "DELETE" });
    if (state.activeDriveId === id) state.activeDriveId = "";
    await bootstrap();
    toast("Drive mount removed", "success");
  }

  function openBatchRenameModal(paths) {
    if (window.__CD_V11 && window.__CD_V11.openBatchRenameModal) return window.__CD_V11.openBatchRenameModal(paths);
    openModal({
      title: `Batch rename (${paths.length} items)`,
      body: `
        <div class="form-grid">
          <div class="form-field"><label>Add prefix</label><input id="br-pre" placeholder="e.g.: 2026_" /></div>
          <div class="form-field"><label>Add suffix</label><input id="br-suf" placeholder="e.g.: _final" /></div>
          <div class="form-field"><label>Find text</label><input id="br-find" placeholder="Text to replace" /></div>
          <div class="form-field"><label>Replace with</label><input id="br-rep" placeholder="New text" /></div>
          <div class="form-field"><label>Sequence template (optional, overrides rules above)</label><input id="br-tpl" placeholder="e.g.: Photo_{n} or {name}_{n}" /></div>
          <div class="form-field"><label>Start number</label><input id="br-start" type="number" min="1" value="1" /></div>
        </div>
        <div id="br-preview" class="hash-box" style="margin-top:12px;"></div>
      `,
      footer: `
        <button class="btn btn-tonal" data-close-modal="1">Cancel</button>
        <button class="btn btn-primary" id="br-apply">Rename</button>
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
        toast("Batch rename complete", "success");
        loadFiles();
      } catch (err) { toast(err.message, "error"); }
    };
  }

  function openMoveCopyModal(paths, mode, sourceDriveId = state.activeDriveId) {
    const source = state.drives.find(d => d.id === sourceDriveId);
    if (!source) return toast("Source drive does not exist", "error");
    const destinations = state.drives.filter(d => d.id === sourceDriveId || d.type !== "open115");
    openModal({
      title: (mode === "move" ? "Move " : "Copy ") + paths.length + " items",
      body: `<div class="form-field"><label>Source drive</label><div>${esc(source.name)}</div></div>
        <div class="form-field"><label for="mc-drive">Destination drive</label><select id="mc-drive">${destinations.map(d => `<option value="${esc(d.id)}" ${d.id === sourceDriveId ? "selected" : ""}>${esc(d.name)} · ${esc(d.type)}</option>`).join("")}</select></div>
        <div class="form-field"><label for="mc-target">Destination folder (already exists)</label><input id="mc-target" value="${esc(sourceDriveId === state.activeDriveId ? state.currentPath : "/")}" placeholder="/Documents" /></div>
        <div id="mc-notice" class="cross-notice"></div>
        <label id="mc-confirm-label" class="cross-confirm hidden"><input id="mc-confirm" type="checkbox"> I confirm that after verifying the destination, the source can be moved to the recycle bin. </label>`,
      footer: '<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="mc-ok">Confirm</button>',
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
      notice.textContent = unsafeMove ? "Cross-drive moves currently require a local source; Use copy for other drives. " : cross ? "Cross-drive tasks appear in Transfers. Files and folders are supported, No overwrites; 115 direct connect is not a destination. S3 Per-file limit 5 GiB. " : "Use normal copy or move within the same drive. ";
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
          toast("Cross-drive tasks queued","success"); await loadActiveView();
        } else {
          await api(mode === "move" ? "/api/files/move" : "/api/files/copy", {method:"POST",json});
          closeModal(); state.selected.clear(); toast(mode === "move" ? "Move complete" : "Copy complete", "success"); await loadActiveView();
        }
      } catch(err) { toast(err.message,"error"); refresh(); }
    };
  }

  function openFileTagModal(paths) {
    const first = state.items.find(x => x.path === paths[0]);
    const current = new Set(first?.tags || []);
    openModal({
      title: "Set custom tags",
      body: `<div style="display:flex;flex-wrap:wrap;gap:10px;">
        ${state.tags.map(t => `<label style="display:inline-flex;align-items:center;gap:6px;padding:6px 12px;border-radius:99px;background:var(--surface-2);cursor:pointer;">
          <input type="checkbox" class="ft-chk" value="${esc(t.id)}" ${current.has(t.id) ? "checked" : ""} />
          <span class="tag-dot" style="background:${esc(t.color)}"></span>${esc(t.name)}
        </label>`).join("")}
      </div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="ft-save">Apply tags</button>`,
    });
    document.getElementById("ft-save").onclick = async () => {
      const tagIds = Array.from(document.querySelectorAll(".ft-chk:checked")).map(x => x.value);
      await api("/api/files/tags", { method: "POST", json: { driveId: state.activeDriveId, paths, tagIds } });
      closeModal();
      loadFiles();
      toast("Tags updated", "success");
    };
  }

  async function promptMkdir() {
    openModal({
      title: "New folder",
      body: `<div class="form-field"><label>Folder name</label><input id="mk-name" placeholder="New folder" autofocus /></div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="mk-ok">Create</button>`,
    });
    document.getElementById("mk-ok").onclick = async () => {
      const name = document.getElementById("mk-name").value.trim();
      if (!name) return;
      const p = state.currentPath === "/" ? "/" + name : state.currentPath + "/" + name;
      try {
        await api("/api/files/mkdir", { method: "POST", json: { driveId: state.activeDriveId, path: p } });
        closeModal();
        loadFiles();
        toast("Folder created: " + name, "success");
      } catch (err) { toast(err.message, "error"); }
    };
  }

  function promptRename(entry) {
    openModal({
      title: "Rename",
      body: `<div class="form-field"><label>New name</label><input id="rn-name" value="${esc(entry.name)}" /></div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="rn-ok">Save</button>`,
    });
    document.getElementById("rn-ok").onclick = async () => {
      const newName = document.getElementById("rn-name").value.trim();
      if (!newName || newName === entry.name) return closeModal();
      try {
        await api("/api/files/rename", { method: "POST", json: { driveId: state.activeDriveId, oldPath: entry.path, newName } });
        closeModal();
        loadFiles();
        toast("Rename successful", "success");
      } catch (err) { toast(err.message, "error"); }
    };
  }

  async function toggleStar(paths, starred) {
    await api("/api/files/star", { method: "POST", json: { driveId: state.activeDriveId, paths, starred } });
    loadFiles();
    toast(starred ? "Added to starred" : "Star removed", "success");
  }

  async function deletePaths(paths, permanent) {
    if(!paths.length)return;
    if(!confirm(permanent?"Permanently delete selected files?This cannot be undone. ":"Delete selected files?Drives with recycle-bin support can restore files, Other drives may delete permanently. "))return;
    try {
      await api("/api/files/delete", { method: "POST", json: { driveId: state.activeDriveId, paths, permanent } });
      state.selected.clear();
      toast(permanent ? "Permanently deleted" : "Moved to recycle bin", "success");
      loadFiles();
    } catch (err) { toast(err.message, "error"); }
  }

  function batchFeedback(result,requested,label){
    const count=result.transfers?.length||0, failures=result.failures||[];
    toast(label+": "+count+" tasks queued"+(failures.length?", "+failures.length+" not queued":""),failures.length?"error":"success");
    if(failures.length)openModal({title:"Batch transfer results",body:`<div class="cross-notice">${count} / ${requested} tasks queued. </div><div class="cd-table-scroll"><table class="file-table"><thead><tr><th>Files</th><th>Failure reason</th></tr></thead><tbody>${failures.map(f=>`<tr><td>${esc(f.file)}</td><td>${esc(window.CLOUDDECK_SYSTEM_MESSAGE(f.error))}</td></tr>`).join("")}</tbody></table></div>`,footer:'<button class="btn btn-primary" data-close-modal="1">Close</button>'});
    pollTransfers();
  }
  async function enqueueDownloads(paths) {
    if(!paths.length)return;
    if(paths.length>100){toast("Up to 100 files per batch","error");return;}
    const filePaths=paths;
    try {
      const result=await api("/api/transfers/download", { method:"POST",json:{driveId:state.activeDriveId,paths:filePaths} });
      batchFeedback(result,filePaths.length,"Download");
    }catch(err){if(err.data?.failures)batchFeedback(err.data,filePaths.length,"Download");else toast(err.message,"error");}
  }
  async function uploadFileList(fileList) {
    if (!fileList || !fileList.length) return;
    if(state.view!=="files"||state.category!=="all"||state.starredOnly||state.tagId||state.search){toast("Open the actual destination folder first","error");return;}
    if(fileList.length>100){toast("Up to 100 files per batch","error");return;}
    const targetDrive=state.activeDriveId,targetPath=state.currentPath;
    const fd=new FormData();fd.append("driveId",targetDrive);fd.append("path",targetPath);
    Array.from(fileList).forEach(f=>fd.append("files",f));
    try{
      const result=await api("/api/files/upload", { method: "POST", body: fd, timeoutMs: 15 * 60 * 1000 });
      batchFeedback(result,fileList.length,"Upload");
      if(state.view==="files"&&state.activeDriveId===targetDrive&&state.currentPath===targetPath)setTimeout(()=>{if(state.view==="files"&&state.activeDriveId===targetDrive&&state.currentPath===targetPath)loadFiles()},600);
    }catch(err){if(err.data?.failures)batchFeedback(err.data,fileList.length,"Upload");else toast("Upload failed: "+err.message,"error")}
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
      title: "New custom tag",
      body: `<div class="form-grid">
        <div class="form-field"><label>Tag name</label><input id="nt-name" placeholder="e.g.: Family album" /></div>
        <div class="form-field"><label>Color</label><input id="nt-color" type="color" value="#2563EB" style="padding:2px;" /></div>
      </div>`,
      footer: `<button class="btn btn-tonal" data-close-modal="1">Cancel</button><button class="btn btn-primary" id="nt-ok">Create</button>`,
    });
    document.getElementById("nt-ok").onclick = async () => {
      try {
        const res = await api("/api/tags", { method: "POST", json: { name: document.getElementById("nt-name").value, color: document.getElementById("nt-color").value } });
        state.tags.push(res.tag);
        closeModal();
        renderSidebar();
        toast("Tag created", "success");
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
