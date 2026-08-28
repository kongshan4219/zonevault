/* 每个原型页面共用的小工具：状态场景切换条。页面自己定义 scenarios（key/label/apply），
   这里只管按钮渲染和高亮切换,不关心具体页面的 DOM 结构。 */
function initScenarioBar(container, scenarios, initialKey) {
  var buttons = {};

  scenarios.forEach(function (s) {
    var btn = document.createElement("button");
    btn.type = "button";
    btn.className = "proto-btn";
    btn.textContent = s.label;
    btn.addEventListener("click", function () {
      activate(s.key);
    });
    container.appendChild(btn);
    buttons[s.key] = btn;
  });

  function activate(key) {
    var scenario = scenarios.filter(function (s) {
      return s.key === key;
    })[0];
    if (!scenario) return;
    Object.keys(buttons).forEach(function (k) {
      buttons[k].classList.toggle("is-active", k === key);
    });
    scenario.apply();
  }

  activate(initialKey || scenarios[0].key);
  return { activate: activate };
}
