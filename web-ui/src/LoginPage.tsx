import { useEffect, useMemo, useState, type FormEvent } from "react";
import { ApiError, login, type LoginResult } from "./api";

// 和已确认原型里那条装饰性侧栏保持一致
// (docs/slices/01-login.md §2,已发布的 Artifact c076beec-...)。
const ZONE_FILLS = [100, 100, 100, 100, 100, 100, 100, 62, 0, 0, 0, 0, 0, 0, 0, 0];

type Alert = { kind: "danger" | "warning"; message: string } | null;

interface Props {
  onLoggedIn: (username: string, result: LoginResult) => void;
  // 会话校验请求网络错误时,App 会带着这个 prop 渲染登录页(见
  // docs/slices/03-session-restore.md §4 的"服务不可用"状态),复用登录页
  // 已有的错误展示,不新增视图。
  initialError?: ApiError;
}

export default function LoginPage({ onLoggedIn, initialError }: Props) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [passwordInvalid, setPasswordInvalid] = useState(false);
  const [errorCode, setErrorCode] = useState<string | null>(initialError?.code ?? null);
  const [errorMessage, setErrorMessage] = useState(initialError?.message ?? "");
  const [lockedUntil, setLockedUntil] = useState<Date | null>(null);
  const [remainingSeconds, setRemainingSeconds] = useState(0);

  useEffect(() => {
    if (!lockedUntil) return;
    const tick = () => {
      const secs = Math.max(0, Math.round((lockedUntil.getTime() - Date.now()) / 1000));
      setRemainingSeconds(secs);
    };
    tick();
    const id = setInterval(tick, 1000);
    return () => clearInterval(id);
  }, [lockedUntil]);

  const isLocked = lockedUntil !== null && remainingSeconds > 0;

  // 提示条的样式遵循已确认的原型:锁定和需改密提示渲染成"warning",
  // 其它都渲染成"danger"(docs/slices/01-login.md §2/§4)。
  const alertKind: Alert = useMemo(() => {
    if (isLocked) {
      const m = Math.floor(remainingSeconds / 60);
      const s = remainingSeconds % 60;
      const label = `${m}:${s < 10 ? "0" : ""}${s}`;
      return {
        kind: "warning",
        message: `登录失败次数过多，账号已临时锁定。请在 ${label} 后重试。`,
      };
    }
    if (!errorCode) return null;
    const kind = errorCode === "PASSWORD_RESET_REQUIRED" ? "warning" : "danger";
    return { kind, message: errorMessage };
  }, [isLocked, remainingSeconds, errorCode, errorMessage]);

  const canSubmit = username.trim() !== "" && password !== "" && !submitting && !isLocked;

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    if (!canSubmit) return;
    setSubmitting(true);
    setErrorCode(null);
    setPasswordInvalid(false);
    try {
      const trimmedUsername = username.trim();
      const result = await login(trimmedUsername, password);
      onLoggedIn(trimmedUsername, result);
      return;
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : new ApiError("NETWORK", "无法连接到服务器，请检查网络后重试。");
      handleError(apiErr);
    } finally {
      setSubmitting(false);
    }
  }

  function handleError(err: ApiError) {
    setErrorCode(err.code);
    switch (err.code) {
      case "INVALID_CREDENTIALS":
        setPassword("");
        setPasswordInvalid(true);
        setErrorMessage("用户名或密码不正确，请重新输入。");
        setLockedUntil(null);
        break;
      case "ACCOUNT_LOCKED":
        setPassword("");
        setLockedUntil(err.lockedUntil ? new Date(err.lockedUntil) : null);
        break;
      case "ACCOUNT_DISABLED":
        setPassword("");
        setErrorMessage("该账号已被停用，请联系管理员重新开通。");
        setLockedUntil(null);
        break;
      case "PASSWORD_RESET_REQUIRED":
        setPassword("");
        setErrorMessage("该账号需要先在服务器本机执行命令行设置密码。");
        setLockedUntil(null);
        break;
      case "INVALID_REQUEST":
        setErrorMessage("用户名或密码不能为空。");
        setLockedUntil(null);
        break;
      default:
        setErrorMessage(err.message || "无法连接到服务器，请检查网络后重试。");
        setLockedUntil(null);
    }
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

          <h2 className="headline">登录</h2>
          <p className="subline">使用你的账号访问管理功能与个人文件空间</p>

          {alertKind && (
            <div className={"alert " + alertKind.kind}>
              <span className="dot" />
              <div>{alertKind.message}</div>
            </div>
          )}

          <form onSubmit={handleSubmit} noValidate>
            <div className="field">
              <label htmlFor="username">用户名</label>
              <input
                id="username"
                type="text"
                autoComplete="username"
                placeholder="例如 admin"
                autoFocus
                disabled={submitting}
                value={username}
                onChange={(e) => setUsername(e.target.value)}
              />
            </div>
            <div className="field">
              <label htmlFor="password">密码</label>
              <input
                id="password"
                type="password"
                autoComplete="current-password"
                placeholder="请输入密码"
                disabled={submitting}
                className={passwordInvalid ? "is-invalid" : undefined}
                value={password}
                onChange={(e) => {
                  setPassword(e.target.value);
                  setPasswordInvalid(false);
                }}
              />
            </div>
            <button className="submit-btn" type="submit" disabled={!canSubmit}>
              {submitting ? (
                <>
                  <span className="spinner" aria-hidden="true" />
                  登录中…
                </>
              ) : (
                "登 录"
              )}
            </button>
          </form>

          <div className="trust-notes">
            <p>操作权限来自你的角色绑定，管理动作会写入审计记录。</p>
            <p>连续登录失败会临时限制该账号，提示信息不区分用户名是否存在。</p>
            <p>浏览器仅保存登录凭证，不会用于识别你的设备。</p>
          </div>
        </div>
      </div>
    </div>
  );
}
