import { useState, type FormEvent } from "react";
import { logout } from "../api/auth";
import { useChangePasswordForm } from "./useChangePasswordForm";

// 强制改密全屏页(docs/slices/19-web-change-password.md §1/§2):
// mustChangePassword=true 时 App 不挂载 <BrowserRouter> 的路由树,直接渲染
// 这个独占页面,和 LoginPage 是同一层级的分支。视觉沿用 LoginPage 的卡片
// 布局。
const ZONE_FILLS = [100, 100, 100, 100, 100, 100, 100, 62, 0, 0, 0, 0, 0, 0, 0, 0];

interface Props {
  onChanged: () => void;
  onLoggedOut: () => void;
}

export default function ForcedChangePassword({ onChanged, onLoggedOut }: Props) {
  const [loggingOut, setLoggingOut] = useState(false);
  const form = useChangePasswordForm(onChanged);

  async function handleLogout() {
    setLoggingOut(true);
    await logout();
    onLoggedOut();
  }

  function handleSubmit(e: FormEvent) {
    e.preventDefault();
    form.submit();
  }

  return (
    <div className="stage">
      <div className="card-wrap">
        <div className="zone-rail" aria-hidden="true">
          {ZONE_FILLS.map((pct, i) => (
            <div key={i} className={"zone-band" + (pct > 0 && pct < 100 ? " is-active" : "")}>
              <i style={{ width: `${pct}%` }} />
            </div>
          ))}
        </div>

        <div className="panel">
          <div className="brand-row">
            <div className="brand-mark">Z</div>
            <div className="brand-text">
              <h1>ZoneVault</h1>
              <p>Host-Managed SMR / ZBD 存储管理控制台</p>
            </div>
          </div>

          {form.success ? (
            <>
              <h2 className="headline">密码已更新</h2>
              <p className="subline">
                <span className="spinner" aria-hidden="true" /> 正在进入系统…
              </p>
            </>
          ) : (
            <>
              <h2 className="headline">需要先设置新密码</h2>
              <p className="subline">
                管理员刚刚重置了你的密码，请设置一个只有你自己知道的新密码后继续。在此之前，除了登出，其它任何功能都无法使用。
              </p>

              {form.topError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{form.topError}</div>
                </div>
              )}

              <form onSubmit={handleSubmit} noValidate>
                <div className="field">
                  <label htmlFor="fcpCurrentPassword">当前密码</label>
                  <input
                    id="fcpCurrentPassword"
                    type="password"
                    autoComplete="current-password"
                    autoFocus
                    disabled={form.submitting}
                    className={form.currentInvalid ? "is-invalid" : undefined}
                    value={form.currentPassword}
                    onChange={(e) => form.setCurrentPassword(e.target.value)}
                  />
                  {form.currentError && <p className="field-error">{form.currentError}</p>}
                </div>
                <div className="field">
                  <label htmlFor="fcpNewPassword">新密码</label>
                  <input
                    id="fcpNewPassword"
                    type="password"
                    autoComplete="new-password"
                    disabled={form.submitting}
                    className={form.newInvalid ? "is-invalid" : undefined}
                    value={form.newPassword}
                    onChange={(e) => form.setNewPassword(e.target.value)}
                  />
                  {form.newError && <p className="field-error">{form.newError}</p>}
                </div>
                <div className="field">
                  <label htmlFor="fcpConfirmPassword">确认新密码</label>
                  <input
                    id="fcpConfirmPassword"
                    type="password"
                    autoComplete="new-password"
                    disabled={form.submitting}
                    className={form.confirmInvalid ? "is-invalid" : undefined}
                    value={form.confirmPassword}
                    onChange={(e) => form.setConfirmPassword(e.target.value)}
                  />
                  {form.confirmError && <p className="field-error">{form.confirmError}</p>}
                </div>
                <button className="submit-btn" type="submit" disabled={!form.canSubmit}>
                  {form.submitting ? (
                    <>
                      <span className="spinner" aria-hidden="true" />
                      提交中…
                    </>
                  ) : (
                    "确认修改"
                  )}
                </button>
              </form>

              <div className="trust-notes">
                <p>改密后，你在其它设备/浏览器上的登录会被自动退出。</p>
              </div>
              <button type="button" className="exit-link" disabled={form.submitting || loggingOut} onClick={handleLogout}>
                {loggingOut ? "正在登出…" : "不是你要用的账号？登出切换"}
              </button>
            </>
          )}
        </div>
      </div>
    </div>
  );
}
