// docs/slices/24-write-failure-notifications.md:写入/落地失败静默丢弃时给
// 触发失败的用户一个前台可见的消息通知。挂在外壳侧栏品牌行,被 HomeShell.tsx
// 和 TrashPage.tsx 各自渲染一份(两者是独立组件,不共享布局,原型阶段的取舍
// 见 docs/slices/24-write-failure-notifications.md §2)。自成一体地管理自己
// 的开合/加载状态,父组件不需要关心。
import { useEffect, useRef, useState } from "react";
import { clearMessages, listMessages, markAllMessagesRead, type FailureMessage } from "../api/messages";

function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleString();
}

export default function FailureMessages() {
  const [messages, setMessages] = useState<FailureMessage[]>([]);
  const [unreadCount, setUnreadCount] = useState(0);
  const [open, setOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let cancelled = false;
    listMessages()
      .then((result) => {
        if (cancelled) return;
        setMessages(result.items);
        setUnreadCount(result.unreadCount);
      })
      .catch(() => {
        // 拉取失败静默忽略:这是锦上添花的可见性补充,不值得在页面上再引入
        // 一条独立的错误提示,下次挂载/刷新会重试。
      });
    return () => {
      cancelled = true;
    };
  }, []);

  useEffect(() => {
    function onDocClick(e: MouseEvent) {
      if (menuRef.current && !menuRef.current.contains(e.target as Node)) {
        setOpen(false);
      }
    }
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === "Escape") setOpen(false);
    }
    document.addEventListener("click", onDocClick);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("click", onDocClick);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, []);

  function toggleOpen() {
    setOpen((wasOpen) => {
      const next = !wasOpen;
      if (next && unreadCount > 0) {
        setUnreadCount(0);
        markAllMessagesRead().catch(() => {
          // 标记已读失败不影响已经清零的角标观感,下次拉取列表会用服务端
          // 的真实 read 状态纠正。
        });
      }
      return next;
    });
  }

  async function handleClear() {
    try {
      await clearMessages();
      setMessages([]);
    } catch {
      // 清空失败没有专门的错误态设计(第 2 节原型未覆盖),留给用户重试点击。
    }
  }

  return (
    <div className="msg-menu" ref={menuRef}>
      <button
        className={"msg-trigger" + (open ? " is-open" : "")}
        type="button"
        aria-haspopup="true"
        aria-expanded={open}
        aria-label="失败消息通知"
        onClick={(e) => {
          e.stopPropagation();
          toggleOpen();
        }}
      >
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9"></path>
          <path d="M13.73 21a2 2 0 0 1-3.46 0"></path>
        </svg>
        {unreadCount > 0 && <span className="msg-badge">{unreadCount > 99 ? "99+" : unreadCount}</span>}
      </button>

      <div className={"msg-dropdown" + (open ? " is-open" : "")} role="menu">
        <div className="msg-dropdown-header">
          <span>失败消息</span>
          <button className="msg-clear-btn" type="button" disabled={messages.length === 0} onClick={handleClear}>
            清空
          </button>
        </div>
        <div className="msg-list">
          {messages.length === 0 ? (
            <div className="msg-empty">没有失败消息</div>
          ) : (
            messages.map((m) => (
              <div className="msg-item" key={m.id}>
                <div className="msg-item-path">{m.kind === "sync_failure" ? m.detail : m.path}</div>
                <div className="msg-item-row">
                  <span className="msg-item-text">
                    {m.kind === "sync_failure" ? "自动同步失败，请前往“同步”页面查看详情" : "上传失败，请重新上传"}
                  </span>
                  <span className="msg-item-time">{formatTime(m.createdAt)}</span>
                </div>
              </div>
            ))
          )}
        </div>
      </div>
    </div>
  );
}
