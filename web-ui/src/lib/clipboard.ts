// HTTP 下 Clipboard API 不可用，用用户点击触发的兼容复制路径。
// 只在实际复制成功时返回 true，避免把失败显示成“已复制”。
export async function copyText(value: string): Promise<boolean> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(value);
      return true;
    } catch {
      // 权限被拒绝时继续尝试传统复制。
    }
  }
  const active = document.activeElement;
  const input = document.createElement("textarea");
  input.value = value;
  input.style.cssText = "position:fixed;left:-9999px;top:0";
  document.body.appendChild(input);
  try {
    input.select();
    return document.execCommand("copy");
  } catch {
    return false;
  } finally {
    input.remove();
    if (active instanceof HTMLElement) active.focus({ preventScroll: true });
  }
}
