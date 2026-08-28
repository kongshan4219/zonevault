// 设备与 Zone 的占位视图(docs/slices/04-admin-console.md §2):真实可达的
// 导航目标,不是禁用态死链接——沿用 02-home-shell.md §3 决策 3 的先例,顶层
// 入口点击后要有真实反应。存储后端(Host-Managed SMR/ZBD、zonefs)就绪之后
// 单独确认这个页面的原型和交互。
export default function DevicesComingSoon() {
  return (
    <div>
      <div className="page-header">
        <div>
          <h1 className="page-title">设备与 Zone</h1>
          <p className="page-subtitle">Host-Managed SMR/ZBD 设备与 zonefs 挂载管理</p>
        </div>
      </div>

      <div className="coming-soon">
        <div className="coming-soon-badge">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <ellipse cx="12" cy="6" rx="8" ry="3"></ellipse>
            <path d="M4 6v6c0 1.66 3.58 3 8 3s8-1.34 8-3V6"></path>
            <path d="M4 12v6c0 1.66 3.58 3 8 3s8-1.34 8-3v-6"></path>
          </svg>
        </div>
        <h3>设备与 Zone 管理即将推出</h3>
        <p>存储后端（Host-Managed SMR/ZBD、zonefs）还未实现，设备登记与 Zone 状态管理会在存储后端就绪之后单独确认原型和交互。</p>
      </div>
    </div>
  );
}
