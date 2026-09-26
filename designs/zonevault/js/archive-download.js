/* 切片 53 的交互演示；只使用传入的虚拟节点，不请求接口，也不生成 ZIP。
   复用现有文件页，避免把真实传输状态或后端字段提前写进原型。 */
function createArchiveDownloadPrototype(options) {
  var mask = document.getElementById("archiveDownloadDialog");
  var panel = mask.querySelector(".dialog-panel");
  var title = document.getElementById("archiveDownloadTitle");
  var name = document.getElementById("archiveDownloadName");
  var caption = document.getElementById("archiveDownloadCaption");
  var items = document.getElementById("archiveDownloadItems");
  var emptyNote = document.getElementById("archiveDownloadEmpty");
  var status = document.getElementById("archiveDownloadStatus");
  var mark = document.getElementById("archiveDownloadMark");
  var statusTitle = document.getElementById("archiveDownloadStatusTitle");
  var description = document.getElementById("archiveDownloadDescription");
  var secondary = document.getElementById("archiveDownloadSecondary");
  var primary = document.getElementById("archiveDownloadPrimary");
  var closeButton = document.getElementById("archiveDownloadClose");
  var nodes = [];
  var phase = "";
  var errorKind = "";
  var timer = null;
  var returnFocus = null;

  var errors = {
    device: {
      title: "存储设备暂时不可用",
      message: "无法读取所选文件。请稍后重试；如果问题持续，请联系管理员检查设备。",
      action: "重试",
    },
    missing: {
      title: "所选项目已发生变化",
      message: "部分文件或文件夹已被移走或删除。请刷新列表后重新选择。此次没有开始下载。",
      action: "刷新列表",
    },
    network: {
      title: "无法连接到服务器",
      message: "未能完成下载前的检查。请检查网络连接后重试。",
      action: "重试",
    },
    session: {
      title: "登录已过期",
      message: "请重新登录后，再选择需要下载的文件。此次没有开始下载。",
      action: "前往登录",
    },
  };

  function clearTimer() {
    if (timer !== null) window.clearTimeout(timer);
    timer = null;
  }

  function render() {
    name.textContent = nodes.length === 1 ? nodes[0].name + ".zip" : "ZoneVault-所选文件.zip";
    var folderCount = nodes.filter(function (node) { return node.type === "folder"; }).length;
    caption.textContent = nodes.length === 1 && folderCount === 1
      ? "整个文件夹 · 保留目录层级"
      : "已选择 " + nodes.length + " 项 · 合为一个 ZIP 文件";
    items.innerHTML = nodes.map(function (node) {
      var kind = node.type === "folder" ? "文件夹及全部内容" : "文件";
      return '<li>' + options.icon(node.type) + '<span class="archive-item-name">' +
        options.escape(node.name) + '</span><span class="archive-item-kind">' + kind + "</span></li>";
    }).join("");
    var isEmpty = nodes.length === 1 && folderCount === 1 && nodes[0].children.length === 0;
    emptyNote.hidden = !folderCount;
    emptyNote.textContent = isEmpty
      ? "这个文件夹是空的。ZIP 中会保留它的名称，解压后仍是一个空文件夹。"
      : "文件夹内的所有内容都会包含在 ZIP 中，包括子文件夹和空文件夹。";

    status.className = "archive-status is-" + phase;
    primary.hidden = phase === "preparing";
    secondary.hidden = phase === "handed-off";
    primary.disabled = false;
    if (phase === "preparing") {
      title.textContent = "正在准备下载";
      mark.innerHTML = '<span class="spinner" aria-hidden="true"></span>';
      statusTitle.textContent = "正在检查所选内容…";
      description.textContent = "准备好后将交给浏览器下载。此时可以取消。";
      secondary.textContent = "取消准备";
      closeButton.setAttribute("aria-label", "取消准备下载");
    } else if (phase === "handed-off") {
      title.textContent = "下载已交给浏览器";
      mark.textContent = "↓";
      statusTitle.textContent = "请在浏览器下载列表查看进度";
      description.textContent = "关闭此窗口不会取消下载。如果浏览器提示失败，请回到文件列表重新发起。";
      primary.textContent = "知道了";
      closeButton.setAttribute("aria-label", "关闭下载提示");
    } else {
      var error = errors[errorKind] || errors.network;
      title.textContent = "未能开始下载";
      mark.textContent = "!";
      statusTitle.textContent = error.title;
      description.textContent = error.message;
      secondary.textContent = "返回列表";
      primary.textContent = error.action;
      closeButton.setAttribute("aria-label", "关闭下载错误");
    }
  }

  function show(nextNodes, nextPhase, nextError) {
    clearTimer();
    if (!mask.classList.contains("is-open")) returnFocus = document.activeElement;
    nodes = nextNodes.slice();
    phase = nextPhase;
    errorKind = nextError || "";
    render();
    mask.classList.add("is-open");
    document.querySelector(".page-wrap").inert = true;
    (phase === "preparing" ? secondary : primary).focus();
  }

  function start(nextNodes) {
    if (!nextNodes.length) return;
    show(nextNodes, "preparing");
    // 模拟准备过程。真实实现须依据检查与下载启动结果，不能用定时器判断成功。
    timer = window.setTimeout(function () {
      timer = null;
      show(nodes, "handed-off");
    }, 2500);
  }

  function close() {
    clearTimer();
    if (!mask.classList.contains("is-open")) return;
    mask.classList.remove("is-open");
    document.querySelector(".page-wrap").inert = false;
    if (returnFocus && returnFocus.isConnected) returnFocus.focus();
    phase = "";
  }

  primary.addEventListener("click", function () {
    if (phase === "handed-off") { close(); return; }
    if (errorKind === "session") { close(); options.login(); return; }
    if (errorKind === "missing") { close(); options.refresh(); return; }
    // 错误场景中的重试模拟网络或设备已经恢复。
    start(nodes);
  });
  secondary.addEventListener("click", close);
  closeButton.addEventListener("click", close);
  mask.addEventListener("click", function (event) { if (event.target === mask) close(); });
  mask.addEventListener("keydown", function (event) {
    if (event.key === "Escape") { event.preventDefault(); close(); return; }
    if (event.key !== "Tab") return;
    var buttons = Array.prototype.filter.call(panel.querySelectorAll("button"), function (button) {
      return !button.hidden && !button.disabled;
    });
    var first = buttons[0];
    var last = buttons[buttons.length - 1];
    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
    else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
  });

  return { start: start, show: show, close: close };
}
