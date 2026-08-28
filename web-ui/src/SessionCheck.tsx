// 应用启动时的会话校验过渡态(docs/slices/03-session-restore.md §2)。校验机制
// 本身是无感的(浏览器自动带现有 Cookie),这个视图只是那几百毫秒到几秒网络
// 往返期间的占位,刻意保持极简:全屏背景 + 一个加载圆圈,不放品牌区、不放文案。
export default function SessionCheck() {
  return (
    <div className="session-check-stage">
      <span className="spinner spinner-lg" role="status" aria-label="正在校验登录状态" />
    </div>
  );
}
