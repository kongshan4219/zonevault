import { useEffect, useRef, useState } from "react";
import { searchFiles, type GlobalSearchResult, type GlobalSearchOutcome } from "../../api/files";

export function SearchEntryIcon({ folder = false }: { folder?: boolean }) {
  return <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    {folder ? <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V7z" /> : <><path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" /><polyline points="14 2 14 8 20 8" /></>}
  </svg>;
}

export default function GlobalSearchBox({ initialQuery, onSubmit, onOpen, onIntent }: {
  initialQuery: string; onSubmit: (q: string) => void;
  onOpen: (item: GlobalSearchResult, q: string) => void; onIntent: () => void;
}) {
  const [draft, setDraft] = useState(initialQuery);
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState<"loading" | "loaded" | "error">("loaded");
  const [result, setResult] = useState<GlobalSearchOutcome>({ items: [], total: 0 });
  const epoch = useRef(0), timer = useRef<number | undefined>(undefined), box = useRef<HTMLDivElement>(null);
  function invalidate() { ++epoch.current; window.clearTimeout(timer.current); }
  function close() { invalidate(); setOpen(false); }
  function request(q: string) {
    invalidate(); const requestId = epoch.current;
    setOpen(true); setStatus("loading"); setResult({ items: [], total: 0 });
    searchFiles(q).then(data => { if (requestId === epoch.current) { setResult(data); setStatus("loaded"); } })
      .catch(() => { if (requestId === epoch.current) setStatus("error"); });
  }
  function submit() { if (draft.trim()) { close(); onSubmit(draft.trim()); } }
  useEffect(() => () => { ++epoch.current; window.clearTimeout(timer.current); }, []);
  useEffect(() => {
    if (!open) return;
    function outside(e: MouseEvent) { if (!box.current?.contains(e.target as Node)) close(); }
    document.addEventListener("mousedown", outside);
    return () => document.removeEventListener("mousedown", outside);
  }, [open]);
  return <div className="global-search" ref={box}>
    <div className="search-box">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" aria-hidden="true"><circle cx="10.5" cy="10.5" r="6.5" /><path d="m16 16 5 5" /></svg>
      <input type="text" aria-label="搜索全部文件" placeholder="搜索全部文件" autoComplete="off" value={draft}
        aria-expanded={open} aria-controls="quick-search-results"
        onFocus={() => { if (draft.trim()) request(draft); }}
        onChange={e => {
          const q = e.target.value; invalidate(); onIntent(); setDraft(q); setResult({ items: [], total: 0 });
          setOpen(!!q.trim()); setStatus("loading");
          if (q.trim()) timer.current = window.setTimeout(() => request(q), 300);
        }}
        onKeyDown={e => {
          if (e.key === "Escape") close();
          if (e.key === "Enter" && !e.nativeEvent.isComposing) { e.preventDefault(); submit(); }
        }} />
      {draft && <button type="button" className="search-clear" aria-label="清除全局搜索输入" onClick={() => { close(); onIntent(); setDraft(""); }}>×</button>}
    </div>
    {open && <div id="quick-search-results" className="global-search-panel is-open" aria-label="快速搜索结果">
      <div className="quick-caption"><span>快速搜索 · 最多 8 项</span><span>Enter 查看全部</span></div>
      {status === "loading" ? <div className="global-search-empty" role="status">搜索中…</div>
        : status === "error" ? <div className="global-search-error" role="alert">搜索失败，请重试。<br /><button className="btn btn-secondary" onClick={() => request(draft)}>重试快速搜索</button></div>
        : <>{result.items.length === 0 && <div className="global-search-empty">没有找到匹配的内容</div>}
          {result.items.map(r => <button type="button" key={r.id} className={"global-search-result" + (r.type === "folder" ? " is-folder" : "")} onClick={() => { close(); onOpen(r, draft.trim()); }}>
            <SearchEntryIcon folder={r.type === "folder"} /><span className="global-search-result-text"><span className="global-search-result-name">{r.name}</span><span className="global-search-result-path">{r.path}</span></span>
          </button>)}
          <button type="button" className="global-search-more" aria-label={`查看全部 ${result.total} 项结果`} onClick={submit}><span>查看全部 {result.total} 项结果</span><span>→</span></button>
        </>}
    </div>}
  </div>;
}
