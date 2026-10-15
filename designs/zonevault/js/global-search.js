/* 全局搜索交互原型。所有请求延迟和目标变化均为内存模拟，不访问产品 API。
   推荐方案、假设与确认范围：docs/design/global-search-navigation.md。 */
function initGlobalSearchPrototype(bridge) {
  const tree = bridge.tree;
  const esc = bridge.escape;
  const input = document.getElementById("globalSearchInput");
  const panel = document.getElementById("globalSearchPanel");
  const clear = document.getElementById("globalSearchClearBtn");
  const root = document.createElement("section");
  root.id = "searchResultsView";
  root.className = "search-results-view";
  root.dataset.screenLabel = "全局搜索结果";
  root.hidden = true;
  const returnBar = document.createElement("div");
  returnBar.className = "search-return-bar";
  returnBar.id = "searchReturnBar";
  returnBar.hidden = true;
  const filter = document.getElementById("filterRow");
  filter.before(root, returnBar);
  const topLabel = document.createElement("div");
  topLabel.className = "search-top-label";
  topLabel.textContent = "全部文件 / 搜索结果";
  document.getElementById("breadcrumb").after(topLabel);
  let state = { mode: "browse", q: "", page: 1, size: 50, status: "ready", context: null, origin: null };
  let quickEpoch = 0, resultEpoch = 0, navigationEpoch = 0;
  let quickTimer, resultTimer, navigationTimer;
  let mutedNavigation = false, quickStatus = "ready", fault = "", notice = "", noticeKind = "";
  const missing = new Set();
  let moved = false, pendingMissing = null;
  const startupURL = new URL(location.href);
  const startupState = history.state?.zvSearchPrototype || (window.parent !== window ? window.parent.history.state?.zvSearchPrototype : null);
  const prototypeScenario = startupURL.searchParams.get("scenario") || "root";

  function matches(q) {
    q = q.trim().toLowerCase();
    if (!q) return [];
    return Object.values(tree).filter(n => n.id !== "root" && !missing.has(n.id) && n.name.toLowerCase().includes(q)).sort((a, b) => {
      if (a.type !== b.type) return a.type === "folder" ? -1 : 1;
      return a.name < b.name ? -1 : a.name > b.name ? 1 : a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
    });
  }
  function icon(n) { return bridge.icon(n.type); }
  function setDraft(q) { input.value = q; clear.style.display = q ? "" : "none"; }
  function closeQuick() { quickEpoch++; clearTimeout(quickTimer); panel.classList.remove("is-open"); }
  function invalidateNavigation() { navigationEpoch++; clearTimeout(navigationTimer); }
  function invalidateResults() { resultEpoch++; clearTimeout(resultTimer); }
  function saveHistory(replace) {
    const data = { ...state, folder: bridge.snapshot() };
    const url = new URL(location.href);
    ["view", "q", "page", "pageSize", "folder"].forEach(k => url.searchParams.delete(k));
    if (state.mode === "results") {
      url.searchParams.set("view", "search"); url.searchParams.set("q", state.q);
      url.searchParams.set("page", state.page); url.searchParams.set("pageSize", state.size);
    } else if (data.folder.id !== "root") url.searchParams.set("folder", data.folder.id);
    history[replace ? "replaceState" : "pushState"]({ zvSearchPrototype: data }, "", url);
    if (window.parent !== window) window.parent.postMessage({ type: "zv-search-prototype-history", snapshot: data }, location.origin);
  }
  function setMode(mode) {
    state.mode = mode;
    document.body.dataset.searchMode = mode;
    root.hidden = mode !== "results";
    if (window.parent !== window) window.parent.postMessage({ type: "zv-search-prototype", results: mode === "results" }, location.origin);
    renderReturn();
  }
  function renderReturn() {
    document.body.toggleAttribute("data-search-context", !!state.context);
    returnBar.hidden = state.mode !== "browse" || !state.context;
    if (!state.context) return;
    returnBar.innerHTML = '<button type="button" data-search-action="return">← 返回搜索结果</button><span class="return-query">“' + esc(state.context.q) + '” · 第 ' + state.context.page + ' 页</span><button type="button" class="exit-search" data-search-action="exit">结束搜索</button>';
  }
  function quickMarkup() {
    const q = input.value.trim();
    if (!q) { closeQuick(); return; }
    let html = '<div class="quick-caption"><span>在全部文件中搜索</span><kbd>Enter 查看全部 · Esc 收起</kbd></div>';
    if (quickStatus === "loading") html += '<div class="global-search-empty" role="status">搜索中…</div>';
    else if (quickStatus === "error") html += '<div class="global-search-error" role="alert">搜索失败，请重试。<br><button type="button" class="btn btn-secondary" data-search-action="retry-quick">重试</button></div>';
    else {
      const found = matches(q);
      if (!found.length) html += '<div class="global-search-empty">没有找到匹配的内容</div>';
      html += found.slice(0, 8).map(n => '<button type="button" class="global-search-result' + (n.type === "folder" ? ' is-folder' : '') + '" data-search-open="' + n.id + '">' + icon(n) + '<span class="global-search-result-text"><span class="global-search-result-name">' + esc(n.name) + '</span><span class="global-search-result-path">' + esc(bridge.parentPath(n.id)) + '</span></span></button>').join("");
      html += '<button type="button" class="global-search-more" data-search-action="submit"><span>查看全部 ' + found.length + ' 项结果</span><span aria-hidden="true">→</span></button>';
    }
    if (quickStatus !== "ready") html += '<button type="button" class="global-search-more" data-search-action="submit">查看全部结果 <span aria-hidden="true">→</span></button>';
    panel.innerHTML = html;
    panel.classList.add("is-open");
  }
  function quick(q, phase) {
    invalidateNavigation(); closeQuick(); setDraft(q);
    quickStatus = phase || "ready"; quickMarkup();
  }
  function onInput() {
    invalidateNavigation(); closeQuick(); clear.style.display = input.value ? "" : "none";
    if (!input.value.trim()) return;
    quickStatus = "loading"; quickMarkup();
    const epoch = quickEpoch;
    quickTimer = setTimeout(() => { if (epoch !== quickEpoch) return; quickStatus = "ready"; quickMarkup(); }, 450);
  }
  function statusMarkup(title, text, action, label) {
    return '<div class="search-status" role="status">' + bridge.icon("file") + '<h2>' + title + '</h2><p>' + text + '</p><div class="search-status-actions"><button type="button" class="btn btn-secondary" data-search-action="' + action + '">' + label + '</button><button type="button" class="btn btn-ghost" data-search-action="exit">返回文件浏览</button></div></div>';
  }
  function renderResults() {
    const found = matches(state.q), total = found.length, pages = Math.max(1, Math.ceil(total / state.size));
    const queryTitle = state.q ? '“' + esc(state.q) + '”' : '搜索全部文件';
    let html = '<header class="search-heading"><div><div class="search-eyebrow">全部文件中的名称匹配</div><h1>' + queryTitle + '</h1><p>点击文件夹进入目录，点击文件打开所在目录。</p></div><div class="search-heading-actions"><button type="button" class="btn btn-secondary" data-search-action="clear-query">清除搜索</button><button type="button" class="btn btn-secondary" data-search-action="exit">退出搜索</button></div></header>';
    if (notice) html += '<div class="search-notice" data-kind="' + noticeKind + '" role="status"><span>' + esc(notice) + '</span>' + (noticeKind === "pending" ? '' : fault === "network" ? '<button type="button" class="btn btn-secondary" data-search-action="retry-open">重试打开</button>' : '<button type="button" class="btn btn-secondary" data-search-action="refresh">刷新结果</button>') + '</div>';
    html += '<div class="panel-card">';
    if (!state.q) html += statusMarkup("输入名称，查找全部文件", "搜索当前账号的文件与文件夹，不包括回收站。", "focus", "输入关键词");
    else if (state.status === "loading") html += '<div class="search-summary" role="status">正在搜索 “' + esc(state.q) + '”… · 第 ' + state.page + ' 页</div>' + Array.from({length: 6}, () => '<div class="search-skeleton"><span></span><span></span><span></span></div>').join("");
    else if (state.status === "error") html += statusMarkup("搜索失败", "暂时无法加载结果，关键词与页码已保留。请检查连接后重试。", "retry", "重试搜索");
    else if (!total) html += statusMarkup("没有找到匹配的内容", '共 0 项。试试更短的名称，或清除 “' + esc(state.q) + '” 重新搜索。', "clear-query", "清除搜索");
    else {
      const start = (state.page - 1) * state.size;
      html += '<div class="search-summary"><strong>共 ' + total + ' 项结果</strong><span>文件夹优先 · 名称升序</span></div><div class="search-table-wrap"><table class="search-table"><thead><tr><th>名称</th><th>类型</th><th>所在目录</th><th>操作</th></tr></thead><tbody>';
      html += found.slice(start, start + state.size).map(n => '<tr data-result-id="' + n.id + '"><td><button type="button" class="search-file-link' + (n.type === "folder" ? ' is-folder' : '') + '" data-search-open="' + n.id + '">' + icon(n) + '<span>' + esc(n.name) + '</span></button></td><td class="search-type">' + (n.type === "folder" ? '文件夹' : '文件') + '</td><td class="search-parent-path">' + esc(bridge.parentPath(n.id)) + '</td><td><button type="button" class="search-open" data-search-open="' + n.id + '">' + (n.type === "folder" ? '进入文件夹' : '打开所在目录') + '</button></td></tr>').join("");
      html += '</tbody></table></div><footer class="search-pager"><div class="search-pager-group"><span>第 ' + (start + 1) + '–' + Math.min(start + state.size, total) + ' 项，共 ' + total + ' 项</span><select class="page-size-select" id="searchPageSize" aria-label="搜索结果每页条数">' + [10,20,50,100,200].map(n => '<option value="' + n + '"' + (n === state.size ? ' selected' : '') + '>' + n + ' 条/页</option>').join("") + '</select></div><nav class="search-pager-group" aria-label="搜索结果分页"><button type="button" class="pager-btn" data-search-page="' + (state.page - 1) + '"' + (state.page === 1 ? ' disabled' : '') + '>上一页</button>';
      for (let p = 1; p <= pages; p++) {
        if (pages > 7 && p !== 1 && p !== pages && Math.abs(p-state.page) > 1) { if (p === 2 || p === pages-1) html += '<span>…</span>'; continue; }
        html += '<button type="button" class="pager-btn' + (p === state.page ? ' is-active' : '') + '" data-search-page="' + p + '" aria-label="第 ' + p + ' 页"' + (p === state.page ? ' aria-current="page"' : '') + '>' + p + '</button>';
      }
      html += '<button type="button" class="pager-btn" data-search-page="' + (state.page + 1) + '"' + (state.page === pages ? ' disabled' : '') + '>下一页</button></nav></footer>';
    }
    html += '</div>';
    root.innerHTML = html;
  }
  function loadResults(hold) {
    invalidateResults(); invalidateNavigation(); closeQuick(); setMode("results");
    state.status = state.q ? "loading" : "ready"; renderResults();
    if (!state.q || hold) return;
    const epoch = resultEpoch;
    resultTimer = setTimeout(() => {
      if (epoch !== resultEpoch || state.mode !== "results") return;
      state.status = "ready";
      const maxPage = Math.max(1, Math.ceil(matches(state.q).length / state.size));
      if (state.page > maxPage) { state.page = maxPage; notice = "结果数量已更新，已返回最后一个有效页。"; noticeKind = ""; saveHistory(true); }
      renderResults();
      if (state.context && state.context.scroll) root.querySelector(".search-table-wrap")?.scrollTo(0, state.context.scroll);
    }, 420);
  }
  function submit(q, page, size) {
    if (!state.origin) state.origin = bridge.snapshot();
    state.q = q.trim(); state.page = page || 1; state.size = size || state.size;
    state.context = null; notice = ""; fault = ""; setDraft(state.q);
    loadResults(); saveHistory();
  }
  function clearDraft() { closeQuick(); invalidateNavigation(); setDraft(""); }
  function exit() {
    const origin = state.origin;
    reset(); mutedNavigation = true; bridge.restore(origin || {id:"root"}); mutedNavigation = false;
    saveHistory();
  }
  let lastTarget = null;
  function openResult(id) {
    const node = tree[id];
    if (!node) return;
    lastTarget = id;
    if (!state.origin) state.origin = bridge.snapshot();
    if (state.mode === "results") state.context = {q:state.q,page:state.page,size:state.size,scroll:root.querySelector(".search-table-wrap")?.scrollTop || 0};
    else if (input.value.trim()) state.context = {q:input.value.trim(),page:1,size:state.size,scroll:0};
    invalidateNavigation(); closeQuick(); invalidateResults();
    const epoch = navigationEpoch;
    notice = "正在确认 “" + node.name + "” 的最新位置…"; noticeKind = "pending";
    if (state.mode === "results") renderResults(); else bridge.alert("info", esc(notice));
    navigationTimer = setTimeout(() => {
      if (epoch !== navigationEpoch) return;
      if (fault === "missing" || missing.has(id)) {
        pendingMissing = id; notice = "该项目已删除或不再可访问。刷新搜索结果后继续查找。"; noticeKind = "error";
        // 保留原结果状态；刷新后才从模拟搜索集合移除该项。
        if (state.mode === "results") renderResults(); else bridge.alert("danger", esc(notice) + ' <button type="button" class="btn btn-secondary" data-search-action="submit">查看全部结果</button>');
        return;
      }
      if (fault === "network") { notice = "暂时无法确认项目位置，请重试。"; noticeKind = "error"; if (state.mode === "results") renderResults(); else bridge.alert("danger", esc(notice)); return; }
      if (fault === "moved") {
        moveDemoTarget();
        notice = "位置或名称已更新，已打开最新位置。";
      } else notice = node.type === "file" ? "已进入 “" + node.name + "” 所在目录。" : "";
      setMode("browse"); clearDraft(); mutedNavigation = true;
      bridge.navigate(node.type === "folder" ? node.id : node.parent || "root"); mutedNavigation = false;
      if (notice) bridge.alert("info", esc(notice));
      renderReturn(); saveHistory();
    }, 500);
  }
  function onDirectoryChange() {
    if (mutedNavigation) return;
    invalidateNavigation(); invalidateResults(); closeQuick(); setMode("browse");
    bridge.alert(null, "");
    // 父页面调用前尚未更新目录，下一事件循环记录完成后的快照。
    queueMicrotask(() => saveHistory());
  }
  function reset() {
    invalidateNavigation(); invalidateResults(); clearDraft();
    fault = ""; notice = ""; noticeKind = ""; missing.clear(); pendingMissing = null;
    if (moved) {
      tree["search-deep"].children = tree["search-deep"].children.filter(id => id !== "search-target");
      tree["search-revised"].children = tree["search-revised"].children.filter(id => id !== "search-target");
      tree["search-deep"].children.unshift("search-target");
      tree["search-target"].parent = "search-deep"; tree["search-target"].name = "架构总览.png"; moved = false;
    }
    state = { mode:"browse", q:"", page:1, size:50, status:"ready", context:null, origin:null };
    bridge.alert(null, "");
    setMode("browse");
  }
  function seed() {
    if (tree["search-target"]) return;
    function folder(id,name,parent) { tree[id]={id,name,type:"folder",parent,children:[]}; tree[parent].children.push(id); }
    folder("search-design","存储设计","q3");
    folder("search-deep","图稿","search-design");
    folder("search-revised","定稿","projdocs");
    folder("search-folder-a","架构评审","projdocs");
    folder("search-folder-b","架构资料","q3");
    folder("search-folder-c","架构设计","search-design");
    tree["search-target"] = {id:"search-target",name:"架构总览.png",type:"file",parent:"search-deep",size:"1.8 MB",modified:"2026-10-12 14:30"};
    tree["search-deep"].children.push("search-target");
    // 连同既有“架构图.png”构成 127 项，用于审阅跨页与总数。
    const parents = ["projdocs","q3","search-deep","search-folder-a","search-folder-b","search-folder-c"];
    for (let i=1;i<=122;i++) {
      const id="search-file-"+String(i).padStart(3,"0"), parent=parents[i%parents.length];
      tree[id]={id,name:"架构方案-"+String(i).padStart(3,"0")+[".md",".pdf",".png"][i%3],type:"file",parent,size:"128 KB",modified:"2026-10-12 09:00"};
      tree[parent].children.push(id);
    }
  }
  function moveDemoTarget() {
    if (moved) return;
    tree["search-deep"].children = tree["search-deep"].children.filter(id => id !== "search-target");
    tree["search-revised"].children.push("search-target");
    tree["search-target"].parent="search-revised"; tree["search-target"].name="架构总览-v2.png"; moved=true;
  }
  function scene(key) {
    bridge.reset(); seed(); mutedNavigation=true; bridge.navigate("root"); mutedNavigation=false;
    state.origin=bridge.snapshot(); state.q="架构"; state.page=1; state.size=50; setDraft("架构");
    if (key === "quick") { quick("架构"); saveHistory(true); return; }
    if (key === "quick-loading" || key === "quick-error") { quick("架构", key === "quick-loading" ? "loading" : "error"); saveHistory(true); return; }
    if (key === "page-two") state.page=2;
    if (key === "empty") { state.q="不存在的设计稿"; setDraft(state.q); }
    if (key === "blank") { state.q=""; setDraft(""); }
    setMode("results"); state.status=key === "loading" ? "loading" : key === "error" ? "error" : "ready";
    renderResults(); saveHistory(true);
    if (["deep","moved","missing","network"].includes(key)) { fault=key === "deep" ? "" : key; openResult("search-target"); }
  }
  const scenes = [
    ["quick","快速搜索"],["results","全部结果"],["page-two","第 2 页"],["deep","完整路径"],
    ["loading","加载中"],["blank","空查询"],["empty","无结果"],["error","搜索失败"],
    ["moved","移动 / 改名"],["missing","目标不可用"],["network","定位失败"],
    ["quick-loading","快速加载"],["quick-error","快速失败"]
  ].map(([key,label]) => ({key:"search-"+key,label,apply:()=>scene(key)}));
  function onAction(action) {
    if (action === "submit") { if (input.value.trim()) submit(input.value); }
    else if (action === "exit") exit();
    else if (action === "focus") input.focus();
    else if (action === "clear-query") { submit(""); input.focus(); }
    else if (action === "retry-quick") onInput();
    else if (action === "retry" || action === "refresh") { if (pendingMissing) missing.add(pendingMissing); pendingMissing=null; fault=""; notice=""; loadResults(); }
    else if (action === "retry-open") { fault=""; openResult(lastTarget); }
    else if (action === "return" && state.context) {
      const context=state.context; state.q=context.q; state.page=context.page; state.size=context.size;
      notice=""; fault=""; setDraft(state.q); loadResults(); saveHistory();
    }
  }
  document.addEventListener("click", e => {
    const open=e.target.closest("[data-search-open]");
    if (open) { openResult(open.dataset.searchOpen); return; }
    const action=e.target.closest("[data-search-action]");
    if (action) { onAction(action.dataset.searchAction); return; }
    const page=e.target.closest("[data-search-page]");
    if (page && !page.disabled) { state.page=Number(page.dataset.searchPage); state.context=null; notice=""; loadResults(); saveHistory(); }
  });
  document.addEventListener("change", e => {
    if (e.target.id !== "searchPageSize") return;
    state.size=Number(e.target.value); state.page=1; state.context=null; notice=""; loadResults(); saveHistory();
  });
  document.addEventListener("mousedown", e => {
    if (!document.getElementById("globalSearch").contains(e.target)) closeQuick();
  });
  input.addEventListener("keydown", e => {
    if (e.key === "Enter" && !e.isComposing) { e.preventDefault(); onAction("submit"); }
    if (e.key === "Escape") { closeQuick(); e.stopPropagation(); }
  });
  window.addEventListener("popstate", e => {
    if (!e.state?.zvSearchPrototype) return;
    invalidateNavigation(); invalidateResults(); closeQuick(); notice=""; fault="";
    state={...e.state.zvSearchPrototype}; setDraft(state.q);
    if (state.mode === "results") loadResults();
    else { setMode("browse"); mutedNavigation=true; bridge.restore(state.folder); mutedNavigation=false; }
  });
  window.addEventListener("pagehide", () => { invalidateNavigation(); invalidateResults(); closeQuick(); });
  const bar=document.querySelector(".proto-bar"), toggle=document.createElement("button");
  toggle.type="button"; toggle.className="proto-btn search-review-toggle"; toggle.textContent="隐藏场景";
  toggle.addEventListener("click",()=>{ const scenesEl=document.getElementById("scenarios"); scenesEl.hidden=!scenesEl.hidden; toggle.textContent=scenesEl.hidden?"显示场景":"隐藏场景"; });
  bar.append(toggle);
  return { quick, onInput, clearDraft, closeQuick, openResult, onDirectoryChange, reset, scenes,
    isResults:()=>state.mode === "results",
    restoreURL() {
      const params=startupURL.searchParams, saved=startupState;
      if (!prototypeScenario.startsWith("search-")) return;
      if (saved) { invalidateNavigation(); invalidateResults(); state={...saved}; seed(); setDraft(state.q); if (state.mode === "results") loadResults(); else { setMode("browse"); mutedNavigation=true; bridge.restore(saved.folder); mutedNavigation=false; } saveHistory(true); }
      else if (params.get("view") === "search") submit(params.get("q") || "", Math.max(1, Number(params.get("page")) || 1), [10,20,50,100,200].includes(Number(params.get("pageSize"))) ? Number(params.get("pageSize")) : 50);
    }
  };
}
