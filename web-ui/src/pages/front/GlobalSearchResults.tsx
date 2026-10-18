import { useEffect, useRef, useState } from "react";
import { searchFiles, type GlobalSearchOutcome, type GlobalSearchResult } from "../../api/files";
import { SearchEntryIcon } from "./GlobalSearchBox";
import { SEARCH_PAGE_SIZES } from "./searchNavigation";

export default function GlobalSearchResults({ q, page, pageSize, scrollY, pageAdjusted, onPage, onClear, onExit, onOpen, onScroll }: {
  q: string; page: number; pageSize: number; scrollY: number; pageAdjusted: boolean;
  onPage: (page: number, pageSize: number, corrected?: boolean) => void; onClear: () => void; onExit: () => void;
  onOpen: (r: GlobalSearchResult) => void; onScroll: (top: number) => void;
}) {
  const [result, setResult] = useState<GlobalSearchOutcome>({ items: [], total: 0 });
  const [status, setStatus] = useState<"loading" | "loaded" | "error">(q ? "loading" : "loaded");
  const [retry, setRetry] = useState(0);
  const epoch = useRef(0), scroll = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const request = ++epoch.current;
    if (!q) return;
    setStatus("loading"); setResult({ items: [], total: 0 });
    searchFiles(q, page, pageSize).then(data => {
      if (request !== epoch.current) return;
      const last = Math.max(1, Math.ceil(data.total / pageSize));
      if (page > last) { if (pageAdjusted) setStatus("error"); else onPage(last, pageSize, true); return; }
      setResult(data); setStatus("loaded");
    }).catch(() => { if (request === epoch.current) setStatus("error"); });
    return () => { ++epoch.current; };
    // URL 变化会重新挂载，重试只更新请求轮次。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [retry]);
  useEffect(() => { if (status === "loaded" && scroll.current) scroll.current.scrollTop = scrollY; }, [status, scrollY]);
  const pages = Math.max(1, Math.ceil(result.total / pageSize));
  const pageNumbers = Array.from(new Set([1, page - 1, page, page + 1, pages])).filter(n => n > 0 && n <= pages).sort((a,b) => a-b);
  return <section className="search-results-view" aria-label="全部搜索结果">
    <div className="search-heading"><div><span className="search-eyebrow">我的文件 / 全局搜索</span><h1>{q ? `“${q}”的搜索结果` : "搜索全部文件"}</h1><p>在你的全部文件与文件夹中按名称查找</p></div>
      <div className="search-heading-actions">{q && <button className="btn btn-secondary" onClick={onClear}>清空搜索</button>}<button className="btn btn-secondary" onClick={onExit}>退出搜索</button></div>
    </div>
    <div className="panel-card table-card">
      <div className="search-summary"><span>{q && status === "loaded" ? <><strong>共 {result.total} 项</strong> · 文件夹优先，名称升序</> : "文件夹优先，名称升序"}</span><label>每页 <select className="page-size-select" aria-label="搜索每页条数" value={pageSize} onChange={e => onPage(1, Number(e.target.value))}>{SEARCH_PAGE_SIZES.map(n => <option key={n} value={n}>{n} 条</option>)}</select></label></div>
      {!q ? <div className="search-status"><h2>输入名称，开始搜索</h2><p>使用顶部搜索框输入关键字，按 Enter 查看全部结果。</p></div>
        : status === "loading" ? <div className="search-status" role="status"><span className="spinner" /><h2>正在搜索…</h2><p>正在查找与“{q}”匹配的文件和文件夹。</p></div>
        : status === "error" ? <div className="search-status" role="alert"><h2>搜索暂时失败</h2><p>查询与页码已保留，请检查网络后重试。</p><button className="btn btn-secondary" onClick={() => pageAdjusted ? onPage(page, pageSize) : setRetry(v => v+1)}>重试搜索</button></div>
        : result.total === 0 ? <div className="search-status"><h2>没有找到匹配的内容</h2><p>试试更短的关键字，或检查名称是否正确。</p><button className="btn btn-secondary" onClick={onClear}>清空搜索</button></div>
        : <><div className="search-table-wrap" ref={scroll} onScroll={e => onScroll(e.currentTarget.scrollTop)}><table className="search-table"><thead><tr><th>名称</th><th>类型</th><th>所在位置</th><th>操作</th></tr></thead><tbody>{result.items.map(r => <tr key={r.id} data-id={r.id}>
          <td><button className={"search-file-link" + (r.type === "folder" ? " is-folder" : "")} onClick={() => onOpen(r)}><SearchEntryIcon folder={r.type === "folder"} /><span>{r.name}</span></button></td><td className="search-type">{r.type === "folder" ? "文件夹" : "文件"}</td><td className="search-parent-path">{r.path === "/" ? "全部文件" : `全部文件${r.path}`}</td><td><button className="search-open" onClick={() => onOpen(r)}>{r.type === "folder" ? "进入文件夹" : "打开所在位置"} →</button></td>
        </tr>)}</tbody></table></div>
        <div className="search-pager"><span className="search-pager-group">第 {(page-1)*pageSize+1}–{Math.min(page*pageSize,result.total)} 项，共 {result.total} 项</span><div className="search-pager-group"><button className="pager-btn" disabled={page <= 1} onClick={() => onPage(page-1,pageSize)}>上一页</button>
          {pageNumbers.map((n,i) => <span key={n}>{i>0 && n>pageNumbers[i-1]+1 && <span className="pager-ellipsis">…</span>}<button className={"pager-btn"+(n===page?" is-active":"")} aria-label={`第 ${n} 页`} aria-current={n===page?"page":undefined} disabled={n===page} onClick={() => onPage(n,pageSize)}>{n}</button></span>)}
          <button className="pager-btn" disabled={page>=pages} onClick={() => onPage(page+1,pageSize)}>下一页</button></div></div></>}
    </div>
  </section>;
}
