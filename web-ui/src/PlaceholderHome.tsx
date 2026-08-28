import { useState } from "react";
import { logout } from "./api";

// 故意做成占位页(docs/slices/01-login.md §3 决策 8):不承载任何产品设计
// 意图。真正的落地页会在后续切片里单独走原型确认。
interface Props {
  onLoggedOut: () => void;
}

export default function PlaceholderHome({ onLoggedOut }: Props) {
  const [loggingOut, setLoggingOut] = useState(false);

  async function handleLogout() {
    setLoggingOut(true);
    try {
      await logout();
    } finally {
      onLoggedOut();
    }
  }

  return (
    <div className="stage">
      <div className="card-wrap">
        <div className="panel">
          <div className="brand-row">
            <div className="brand-mark">Z</div>
            <div className="brand-text">
              <h1>ZoneVault</h1>
              <p>Host-Managed SMR / ZBD 存储管理控制台</p>
            </div>
          </div>

          <h2 className="headline">登录成功</h2>
          <p className="placeholder-note">
            这是一个临时占位页面，真正的主页设计将在后续切片中确认。
          </p>

          <button className="submit-btn" type="button" disabled={loggingOut} onClick={handleLogout}>
            {loggingOut ? "登出中…" : "登出"}
          </button>
        </div>
      </div>
    </div>
  );
}
