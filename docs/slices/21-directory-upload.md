# 切片 21：目录上传

状态：原型已确认；字段/接口/数据设计随本文档一并提出，等待你确认后进入实现。
分支：`feature/slice-21-directory-upload`

## 1. 可行性

**解决的问题。** 现有"上传"只能挑选若干个平铺的文件（`web-ui/src/pages/front/useUpload.ts`
的 `startUploads(files)`，`<input type="file" multiple>`），选不了一整棵目录树。真实场景里
用户经常要整体上传一个项目文件夹、一份归档目录，逐级新建子文件夹再一个个挑文件传，操作
成本很高。

**项目边界。** 仍是"本地 Web 存储管理系统"里文件管理交互的自然延伸，不引入新技术栈、不新
增管理入口、不新增网络依赖。

**方案对比与决策：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 触发入口 | 侧栏"上传"按钮悬浮出下拉菜单，"上传文件"（沿用现有多选文件）/"上传目录"（浏览器原生目录选择器 `webkitdirectory`，一次只能整体选中一个目录）两个独立入口 | **进入某个目录后多选其中的文件/子目录一起传**——和已有的"上传文件"多选功能本质重复，还会模糊"整体上传一棵目录树"与"分别上传几个文件"的边界，用户很难预判后果 |
| 2 | 目录树内部（非根）出现同名冲突的处理粒度 | 和普通文件失败同等对待：只影响这一个子节点（子目录或文件），其余分支继续；不单独设计一套恢复流程 | **为"目录内部冲突"单独设计错误态和恢复交互**——否掉：新建的根目录内部全是全新创建的层级，正常操作路径下这个场景基本不可达，只有并发竞态才会触发，叠加一套专门的复杂度换不来实际收益 |
| 3 | 单文件失败的隔离粒度 | 只有失败的那一个文件行标记错误+可重试，目录树里其它文件、其它子目录继续上传，不中断也不回滚已成功的部分 | **一个文件出错就整体标记这次目录上传失败**——否掉：和现有多文件上传"每个文件独立失败"的既有行为不一致，大目录里一次网络抖动没理由拖累其它几百个文件 |
| 4 | 并发度 | 限流并发，同一时刻最多 3~4 个文件在传 | **全部文件一次性并发发起**——否掉：容易瞬间打满浏览器并发连接数和服务端 `upload_cache` 准入配额（`CACHE_BUSY`），大目录场景体验更差。**完全串行**——否掉：文件数一多，总耗时不必要地拉长，和现有多文件上传给人的"并行"预期不符 |

**本切片不做**（明确排除）：

- 断点续传/分片上传——现有单文件上传本身就不支持，不在这轮引入。
- 上传前对整个目录做大小/文件数预校验或限制——服务端现有的 `CACHE_BUSY` 准入控制已经兜
  底，前端不重复设限。
- 拖拽整个目录到页面上传——浏览器 `DataTransferItem`/`FileSystemEntry` 读取目录树的方式
  和 `<input webkitdirectory>` 不同，需要额外适配；本轮只做文件选择器入口，拖拽留到有明确
  需求时再评估。

**结论：做。**

## 2. 原型

沿用切片 02 确认的侧栏外壳（`designs/zonevault/pages/front/index.html`）和切片 08 起的文
件列表容器（`designs/zonevault/pages/front/all-files.html`），本轮改动：

- 侧栏"上传"按钮改为悬浮下拉菜单（`#uploadMenu`/`#uploadDropdown`），"上传文件"
  `#uploadFileItem` 触发既有的 `zvTriggerUpload`，新增"上传目录" `#uploadDirItem` 触发新
  增的 `zvTriggerDirectoryUpload`。
- `all-files.html` 新增隐藏的 `<input type="file" id="uploadDirInput" webkitdirectory
  multiple>`，选中目录后在上传浮层里渲染成一棵树：目录节点可点击行（`data-dir-row`）钻
  取查看下一层，浮层顶部出现"返回上一级"（`#uploadPanelBackBtn`/`#uploadPanelBackName`），
  和现有面包屑手感一致；文件节点复用现有单文件上传行的视觉（进度、状态、重试按钮）。
- 根目录名冲突：整个上传项在浮层里显示为一行错误态，文案"该目录下已存在同名文件或文件
  夹"，不展开任何子节点（`all-files.html:1462/1867` 等处的 demo 数据 `errNode`/`failed`）。

已用原生 CDP（`cdp-test.mjs`，Node 内置 WebSocket/fetch，无外部依赖）做过真实鼠标交互验
证，非模拟事件：

- 悬浮 `#uploadMenu` → 下拉菜单 `display` 从 `none` 变为可见；点击"上传目录"只触发
  `zvTriggerDirectoryUpload`，不会误触发 `zvTriggerUpload`。
- 点击"子部门"目录行 → 浮层钻取进去，返回按钮文案变成"子部门"；点击返回 → 回到上一层，
  文案变回"季度总结"，且只显示当前层的行。

2026-09-02 已确认，进入字段与状态/接口/数据设计。

## 3. 字段与状态

新增一棵目录上传树的前端状态，和 `useUpload.ts` 现有的扁平 `uploads: UploadItem[]` 并列
存在、不改动其内部逻辑——文件真正的上传/轮询仍然走现成的 `runUpload`/`retryUpload`，树只
是在此之上加了一层"目录如何分组展示、文件的 `targetFolderId` 从哪来"的编排：

```ts
interface DirUploadNode {
  type: "file" | "dir";
  name: string;
  uploadKey?: string;      // type === "file" 时有效，关联 useUpload 里同一个 UploadItem.key，
                             // 展示态（hashing/uploading/instant/writing/done/error/unknown）
                             // 完全复用现有状态机，这里不重复存一份
  status?: "error";         // type === "dir" 时有效；只有"这个目录本身创建失败"这一种需要
                             // 单独标记的情形，未失败的目录节点没有独立状态，是否"完成"由
                             // 子节点聚合得出
  errorText?: string;
  children: DirUploadNode[];
}
```

- 聚合的"N/M 项""已完成"：递归数 `children` 里的叶子文件节点总数，及其中
  `uploadKey` 对应的 `UploadItem.status` 为 `done`/`instant` 的数量，不单独存字段。
- 一个目录节点建失败（`status: "error"`）→ 它整棵子树都拿不到 `parentId`，不会再对其任何
  后代发起请求；根节点失败即对应 §1 决策 2 里"整个上传项失败"。
- 非根目录节点建失败，只影响这一个子树，其它分支（已经解析出 `parentId` 的兄弟目录/文
  件）继续正常处理，对应 §1 决策 2/3。
- 重试：
  - 根节点 `status === "error"` → 重试＝对整棵目录树重新发起一次（等价于重新选一次同一
    个目录）。
  - 某个文件节点错误 → 重试＝直接调用该文件已有的 `retryUpload`（`useUpload.ts:128-130`），
    因为它的 `targetFolderId` 早就解析成功，不需要重新建目录。
  - 某个非根目录节点错误（只有并发竞态下才可能出现，见 §1 决策 2）→ 重试＝只从这一级重
    新发起"建这个子目录 + 处理它的后代"，不重建已经成功的祖先目录。

## 4. 接口

**不新增接口。** 现有 `POST /api/v1/files/folders`（§7.2）和整套单文件上传流程
（`POST /upload` §7.3、`POST /upload/commit` §7.4、`GET /files` 落地轮询）已经够用，前端
对应的 `createFolder`/`uploadFile`/`uploadLanded`（`web-ui/src/api/files.ts:46/156/151`）
也都已存在。目录上传是纯前端编排：

1. 选中目录后，`FileList` 里每个 `File` 自带 `webkitRelativePath`（如
   `"季度总结/子部门/报告.docx"`）。前端从所有路径里提取出全部唯一目录路径（含根），按
   路径深度从浅到深依次调用 `POST /folders`，用一个 `path -> id` 的 Map 缓存已解析出的每
   一级真实 `id`，避免同一目录被重复创建；根目录那次调用的 `parentId` 是当前正在浏览的
   目录。
2. 根目录那次调用 `409 DUPLICATE_NAME` → 整棵树转入 §3 的根节点错误态，不再对这棵树下任
   何内容发起任何请求。
3. 非根目录创建 `409`（正常操作下不可达，见 §1 决策 2）→ 只把这一个子树标记为错误，继续
   处理其它已解析出 `parentId` 的分支。
4. 每个文件在其所属目录的 `id` 解析出来后，直接喂给 `useUpload` 现成的上传管线（本质就是
   `uploadFile` 加落地轮询，`useUpload.ts:67-114`），新增一个简单的并发池控制同一时刻最多
   3~4 个文件在传（只改调用方一次性 kick off 几个 `runUpload`，不改 `useUpload` 内部逻
   辑）。

## 5. 数据

**不新增/不修改任何表或字段，也不新增/修改任何 Go 后端代码。** 纯前端编排，服务端视角看
到的仍然是若干次 `POST /folders` + `POST /upload` 调用，和用户手动一级一级建目录、再逐个
挑文件上传产生的请求序列没有区别。
