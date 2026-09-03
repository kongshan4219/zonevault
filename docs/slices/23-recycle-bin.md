# 切片 23：回收站

状态：已验收，合并入 main。

已知问题（用户已确认暂时接受，留待后续切片/补丁修复）：先单独删除一个目录内的文件，
该文件正常出现在回收站里；之后再删除这个目录本身时，回收站列表会把这个文件"合并"进
目录的回收站条目里，不再单独显示（根因：`isTopOfTrash` 只按"父节点当前是否已删除"判断
顶层项，没有区分"和父节点同一次级联删除"与"更早独立删除"这两种情况）。

分支：`feature/slice-23-recycle-bin`

## 1. 可行性

**解决的问题。** 切片 08 起，删除文件/文件夹（`DELETE /api/v1/files/{id}` 及切片 22 的
批量删除）都是立即生效、无法挽回的操作——误删一个还在用的文件或文件夹，唯一的补救是
重新上传/重建，子目录结构和历史修改时间都找不回来。这是常见的误操作代价过高的场景，
加一层"先进回收站、可还原、也可以再彻底删除"的缓冲，是本切片要解决的问题。

**项目边界。** 仍在第 1 节"本地 Web 存储管理系统"边界内，是对已确认切片 08/22 删除交互
的延伸，不引入新技术栈、不新增管理入口、不新增网络依赖。

**方案选定：软删除，不是"移动到影子目录"。** 被删除的节点物理行不删除，只在 `files`
表打一个 `deleted_at` 时间戳标记（详见 §5），`parent_id` 原样保留——还原时不需要重新
判断"原来应该放回哪里"，直接清掉标记即可。之所以不用"移动到一个隐藏的.trash 目录"这类
方案，是因为那样会让回收站里的节点仍然参与目录树的唯一性校验、父子关系遍历等一整套
既有逻辑，需要额外过滤"是不是在.trash 下"，比一个独立的 `deleted_at` 字段侵入面更大。

**结论：做。** 原型见 §2。

## 2. 原型

在切片 08/20/21/22 确认的 `designs/zonevault/pages/front/all-files.html` 外壳基础上，
新增一个独立内容页 `designs/zonevault/pages/front/trash.html`，侧栏"回收站"导航项从
"即将开放"的禁用态改为可点击跳转。

**delete/批量删除对话框文案同步更新**（因为语义从"删除"变成了"移入回收站"）：

- 单条删除：`确定要删除 <名称> 吗？`，文件夹额外提示"这是一个文件夹，其中的所有文件和
  子文件夹都会一并移入回收站。"，新增提示行"删除后会移入回收站，可在回收站找回或彻底
  删除。"
- 批量删除：同样的措辞变化（"都会一并删除"→"都会一并移入回收站"），同样新增找回提示行。

**回收站页面（`trash.html`）：**

```
顶部栏：
  未选中任何项：标题区"回收站"图标 + 文字 + "共 N 项"标签。
  选中 ≥ 1 项：标题区换成选择工具条（关闭×/"已选择 N 项"/全选链接/"还原"次要按钮/
    "彻底删除"危险按钮），和 all-files.html 已确认的替换模式一致。
  右侧常驻一个危险态"清空回收站"按钮（不随选中状态变化，回收站为空时禁用）。
  分页控件只有"每页条数"下拉框（10/20/50/100/200，默认 20），没有 all-files.html 的
  "分页/无限滚动"开关——回收站条目一般不多，不需要无限滚动模式。

表格列：勾选框 / 名称 / 原路径 / 删除时间 / 操作（还原、彻底删除）。
  不显示"类型"/"大小"列——回收站更关心"这是什么、从哪删的、什么时候删的"，大小信息
  价值不大，且文件夹本身没有确定的"大小"。

还原：不弹确认框，点击后立即执行，成功后用页面内提示条展示"已将 <名称> 还原到原位置。"
  （批量："已将 N 项还原到原位置。"）——还原是可逆操作的逆操作，不需要二次确认。

彻底删除 / 批量彻底删除 / 清空回收站：三个都需要确认框，且都带不可撤销的红色加粗警示
  "此操作无法撤销，删除后将无法通过回收站找回。"（清空回收站是"...清空后将无法找回。"）。

空态："回收站是空的" / "被删除的文件和文件夹会出现在这里，可以随时还原，也可以彻底
  删除。"
错误态："回收站加载失败" / "请检查网络后重试。" + 重试按钮。
```

**原型确认结论：** 已确认（你的回复"已确认设计"），按本节设计进入字段与状态/接口/数据
步骤，未再提出调整。

## 3. 字段与状态

前端落地在新文件 `web-ui/src/pages/front/TrashPage.tsx`，不是在 `HomeShell.tsx` 里加一个
"回收站模式"，也不抽一个共享的 `<FrontLayout>` 让两者共用外壳——`AdminLayout.tsx` 已有的
"用户下拉直接复用 HomeShell 已确认的结构"这条注释说明代码库对侧栏外壳的既有做法是各
页面独立复制一份，这次延续同一先例。侧栏的上传按钮在回收站页面里禁用（带 `title` 提示
"回收站内不能上传，请先返回"全部文件""），沿用 HomeShell 里"批量下载功能开发中"同一个
禁用+提示的既有写法。

状态结构基本对齐切片 22 的 `selectedIds: Set<number>` 选中态模型（不做跨页多选，翻页/切
每页条数清空选中），但回收站页面简化掉了目录导航（没有面包屑、没有子目录下钻）和视图
切换（只有列表，没有网格视图）——回收站的条目本来就是"顶层项"的扁平列表（见 §4.1），
没有目录层级需要展示。

`GET /api/v1/admin/overview` 新增的 `trash` 字段（§4.2）用于后台看板的第 5 张 KPI 卡片
"回收站占用"，落地在 `AdminDashboardPage.tsx`，样式和既有 4 张卡片一致，零值态显示
"0 B" / "回收站是空的"。

## 4. 接口

完整契约见 `docs/HTTP_API.md` §7.7-§7.13（新增/变更部分）和 §8.1（看板新增字段），
本节只列要点，不重复完整的错误码表格：

### 4.1 既有删除接口语义变化（不改路径/响应形状）

- `DELETE /api/v1/files/{id}`（§7.7）、`POST /api/v1/files/batch/delete`（§7.9）：从物理
  删除改为软删除，只是给 `deleted_at` 赋值，`parent_id` 不变；文件夹递归软删除全部子孙。
  对调用方透明——响应码和响应体形状不变。

### 4.2 新增回收站接口

- `GET /api/v1/files/trash`（§7.10）：列出当前用户回收站的**顶层项**（一个节点的祖先如果
  也在回收站里，只在祖先那一级出现一次），按 `deletedAt` 倒序排列，支持
  `page`/`pageSize`。响应元素形状 `{id,name,type,sizeBytes,modifiedAt,deletedAt,
  parentPath}`，`parentPath` 是软删除那一刻所在目录的虚拟路径，根目录下是 `"/"`。
- `POST /api/v1/files/trash/restore`（§7.11）：把 `ids`（必须是回收站顶层项）还原回原
  位置，全部合法才生效；原位置已有同名节点时报 `409 DUPLICATE_NAME`。
- `POST /api/v1/files/trash/purge`（§7.12）：物理删除回收站里 `ids` 指定的项（连同子孙），
  不要求"顶层项"，天然幂等，不可撤销。
- `POST /api/v1/files/trash/empty`（§7.13）：无条件物理删除当前用户回收站的全部项。

### 4.3 `GET /api/v1/admin/overview` 新增 `trash` 字段（§8.1）

```json
"trash": { "itemCount": 4, "bytes": 20971520 }
```

全部用户回收站的合计占用，`itemCount` 计入文件夹和文件，`bytes` 只有文件类型节点贡献
非零值。

## 5. 数据

完整字段/索引定义见 `docs/SCHEMA.md` §3.6 `files` 表。本切片新增迁移
`0013_files_add_deleted_at.up.sql`：

```sql
ALTER TABLE `files`
  ADD COLUMN `deleted_at` DATETIME(3) NULL AFTER `modified_at`,
  ADD COLUMN `active_name` VARCHAR(255)
    GENERATED ALWAYS AS (CASE WHEN `deleted_at` IS NULL THEN `name` ELSE NULL END) STORED,
  DROP INDEX `uq_files_owner_parent_name`,
  ADD UNIQUE KEY `uq_files_owner_parent_active_name` (`owner_id`, `parent_id`, `active_name`);
```

`active_name` 是一个 `STORED GENERATED` 列，存活节点等于 `name`、已删除节点恒为
`NULL`——唯一键改用 `active_name` 而不是直接约束 `name`，是因为 MySQL 唯一索引里多个
`NULL` 互不判重：回收站里的节点不会再挡住原位置立刻创建/上传同名新节点。

`internal/files.Service` 新增/变更的方法：

```go
// Delete 改为软删除:只置 deleted_at,不删物理行;文件夹递归软删除全部子孙。
func (s *Service) Delete(ctx context.Context, ownerID, id uint64) *Error

// ListTrash 只返回顶层项(isTopOfTrash),按 deleted_at 倒序。
func (s *Service) ListTrash(ctx context.Context, ownerID uint64, page, pageSize int) ([]TrashEntry, int, *Error)

// Restore 要求全部是顶层项,全部合法才生效。
func (s *Service) Restore(ctx context.Context, ownerID uint64, ids []uint64) ([]Node, *Error)

// Purge 物理删除,不要求顶层项,天然幂等。
func (s *Service) Purge(ctx context.Context, ownerID uint64, ids []uint64) *Error

// EmptyTrash 物理删除该用户回收站的全部项。
func (s *Service) EmptyTrash(ctx context.Context, ownerID uint64) *Error
```

内存镜像（`s.nodes` map）继续保留回收站里的节点（不从内存里摘除），靠 `DeletedAt != nil`
在遍历目录树、校验重名等既有逻辑里过滤掉——这样还原时不需要重新从数据库加载节点。

`internal/httpapi/file_handlers.go` 新增 `handleListTrash`/`handleRestoreFiles`/
`handlePurgeFiles`/`handleEmptyTrash` 四个 handler。

GC 相关：回收站里的节点仍然引用着 `content_id`，浅/深 GC 的引用计数把它们当作"存活"
处理，不会提前回收底层 zone 内容——只有 `purge`/`empty` 物理删除这张表的行之后，底层
内容才真正失去引用，交由既有的浅/深 GC（切片 13/17）按既定节奏回收。本切片不改动 GC
逻辑本身。

## 6. 验收标准

- 单条/批量删除后，节点从"全部文件"列表消失、出现在回收站列表里，`parent_id`/
  `content_id` 不变；原位置可以立刻创建/上传同名新节点。
- 回收站列表只显示顶层项：删除一个非空文件夹后，回收站里只看到这个文件夹一行，不
  单独列出它内部的子文件/子文件夹。
- 还原顶层项：文件夹连同全部子孙一起从回收站消失、重新出现在原目录里；原位置若已被
  新建的同名节点占用，还原失败并报 `DUPLICATE_NAME`，回收站状态不变。
- 单独彻底删除回收站里的子孙节点（不通过其顶层祖先）能成功，不影响祖先仍在回收站里。
- 清空回收站后回收站列表为空、看板 `trash.itemCount`/`trash.bytes` 归零；对空回收站清空
  也返回成功。
- 看板"回收站占用"KPI 卡片能正确反映回收站当前占用，回收站为空时显示"0 B"/"回收站是
  空的"。
- 回收站页面的清空按钮在 `total === 0` 时禁用；分页/每页条数下拉框行为和 all-files.html
  已确认的分页控件一致。
- 切片 08/20/21/22 既有测试不因本次改动失败（软删除是既有 `Delete`/`BatchDelete` 语义的
  替换，调用方接口不变）。
- 全量 `go test ./...`（含 `internal/files`/`internal/httpapi`/`internal/zonewrite` 三处
  各自独立维护的迁移回放测试夹具）通过；`npm --prefix web-ui run build` 和
  `go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd` 通过。

确认以上实现符合预期后，我会把本文档状态更新为"已验收"，随其它变更一并提交。
