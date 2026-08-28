// 故意做成占位页(docs/slices/02-home-shell.md):后台管理本身还没有走过
// AGENTS.md §4 的原型确认流程,这里只提供一个真实可跳转的落地点,不承载任何
// 后台管理功能。和 docs/slices/01-login.md §3 决策 8 对首页的处理方式一致。
interface Props {
  onBack: () => void;
}

export default function AdminPlaceholder({ onBack }: Props) {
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

          <h2 className="headline">后台管理即将推出</h2>
          <p className="placeholder-note">
            存储设备、Zone 管理等后台功能还在设计中，会在后续切片里单独确认原型和交互。
          </p>

          <button className="submit-btn" type="button" onClick={onBack}>
            返回我的文件
          </button>
        </div>
      </div>
    </div>
  );
}
