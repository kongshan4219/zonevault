import { useChangePasswordForm } from "./useChangePasswordForm";

// 用户下拉菜单里的"修改密码"弹窗(docs/slices/19-web-change-password.md
// §2/§3):复用现有 dialog-mask/dialog-panel/form-field 样式,和"新建文件夹"/
// "移动"弹窗同一套交互模式。

interface Props {
  onClose: () => void;
}

export default function ChangePasswordDialog({ onClose }: Props) {
  const form = useChangePasswordForm(() => {});

  function handleDismiss() {
    if (form.submitting) return;
    onClose();
  }

  return (
    <div
      className="dialog-mask is-open"
      onClick={(e) => {
        if (e.target === e.currentTarget) handleDismiss();
      }}
    >
      <div className="dialog-panel">
        <div className="dialog-head">
          <h2 className="dialog-title">修改密码</h2>
          <button type="button" className="dialog-close" aria-label="关闭" disabled={form.submitting} onClick={handleDismiss}>
            ×
          </button>
        </div>

        {form.success ? (
          <>
            <div className="dialog-body">
              <div className="alert success">
                <span className="dot" />
                <div>密码已修改，你在其它设备/浏览器上的登录已经退出，只保留当前这次登录。</div>
              </div>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-primary" onClick={onClose}>
                好的
              </button>
            </div>
          </>
        ) : (
          <>
            <div className="dialog-body">
              <div className="form-field">
                <label htmlFor="changePwCurrent">当前密码</label>
                <input
                  id="changePwCurrent"
                  type="password"
                  autoComplete="current-password"
                  autoFocus
                  disabled={form.submitting}
                  className={form.currentInvalid ? "is-invalid" : undefined}
                  value={form.currentPassword}
                  onChange={(e) => form.setCurrentPassword(e.target.value)}
                />
                {form.currentError && <p className="form-field-error">{form.currentError}</p>}
              </div>
              <div className="form-field">
                <label htmlFor="changePwNew">新密码</label>
                <input
                  id="changePwNew"
                  type="password"
                  autoComplete="new-password"
                  disabled={form.submitting}
                  className={form.newInvalid ? "is-invalid" : undefined}
                  value={form.newPassword}
                  onChange={(e) => form.setNewPassword(e.target.value)}
                />
                {form.newError && <p className="form-field-error">{form.newError}</p>}
              </div>
              <div className="form-field">
                <label htmlFor="changePwConfirm">确认新密码</label>
                <input
                  id="changePwConfirm"
                  type="password"
                  autoComplete="new-password"
                  disabled={form.submitting}
                  className={form.confirmInvalid ? "is-invalid" : undefined}
                  value={form.confirmPassword}
                  onChange={(e) => form.setConfirmPassword(e.target.value)}
                />
                {form.confirmError && <p className="form-field-error">{form.confirmError}</p>}
              </div>
              {form.topError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{form.topError}</div>
                </div>
              )}
              <p className="form-hint">改密后，你在其它设备/浏览器上的登录会被自动退出。</p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={form.submitting} onClick={handleDismiss}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={!form.canSubmit} onClick={form.submit}>
                {form.submitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    提交中…
                  </>
                ) : (
                  "确认修改"
                )}
              </button>
            </div>
          </>
        )}
      </div>
    </div>
  );
}
