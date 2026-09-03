# 切片 23：回收站

状态：§1-§3（可行性/原型/字段与状态）已验收，合并入 main；§4/§5（接口/数据）经历了
两轮补丁式修复后被整体推翻重做，第二版设计（独立 `trashed_files` 表）待用户黑盒验收。

分支：`feature/slice-23-recycle-bin`（原型/首版实现）→
`fix/recycle-bin-trash-merge-display`（补丁 1，已合并 main）→
`fix/recycle-bin-purge-preserves-independent-content`（补丁 2，已放弃，未合并）→
`fix/recycle-bin-trashed-files-table`（第二版设计，本次）。

## 0. 修订记录

**原始 bug**：先单独删除一个目录内的文件，该文件正常出现在回收站里；之后再删除这个目录
本身时，回收站列表会把这个文件"合并"进目录的回收站条目里，不再单独显示。

**补丁 1（`isTopOfTrash` 时间戳比较，已合并 main）**：根因是 `isTopOfTrash` 只按"父节点
当前是否已删除"判断顶层项，没有区分"和父节点同一次级联删除"与"更早独立删除"。改成比较
节点自己的 `deleted_at` 和父节点的 `deleted_at`,只有二者相等（同一次级联操作打的标记）
才算被父节点"吞并"。这个补丁修好了 §6 描述的最初症状。

**补丁 2（祖先链保留 + 幽灵清理，已放弃）**：补丁 1 合并后发现新的一类问题——彻底删除一个
目录时，如果子树里混着独立更早删除的子孙，直接级联物理删除会把子孙需要的祖先链一起清空,
子孙的 `parentPath` 就断了。尝试的方案是彻底删除/还原时都要保留或按需清空这条"幽灵祖先
链"，并配套处理"祖先链本身在列表里要不要显示"的一系列边界情况（空壳文件夹隐藏规则、还原
时父目录仍在回收站的悬空引用等）。实现完成、超过十个新测试全部通过后，判断这类"软删除 +
共享父子结构"的模型天然会不断长出这类边界情况，本身不是实现细节的 bug，而是数据模型选型
的问题，**放弃这个方向**。

**第二版设计（独立 `trashed_files` 表，本次）**：回收站不再和 `files` 表共享父子结构。
`files` 表只装存活节点；删除即把节点物理移出 `files` 表，子树里的每个文件各自在独立的
`trashed_files` 表里写一行，记录完整路径字符串、删除时间、内容 id 等，不维护任何父子
关系。同一次删除动作产生的行共享同一个 `batch_id`，前台按 `batch_id` 分组合并显示；还原
按每一行存的路径重新在 `files` 表里建出目录结构。这样"回收站里混着独立删除的子孙"这整类
问题（合并显示、还原悬空引用、彻底删除的祖先保留、幽灵祖先清理）在数据模型上就不存在——
每一次删除动作产生的记录天然互不干扰，不需要在实现层面反复打补丁维持一致性。详见 §4/§5。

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

完整契约见 `docs/HTTP_API.md` §7.7/§7.9-§7.13（第二版设计已更新）和 §8.1（看板新增
字段），本节只列要点，不重复完整的错误码表格：

### 4.1 既有删除接口语义变化(不改路径/响应形状)

- `DELETE /api/v1/files/{id}`(§7.7)、`POST /api/v1/files/batch/delete`(§7.9):把节点
  连同子树物理从 `files` 表移出;子树里的文件各自在 `trashed_files` 写一行,文件夹本身
  不留痕迹。递归删除一个内容全空的文件夹不产生任何回收站行——这个文件夹删除后既不在
  回收站列表出现,也无法还原,是这版设计接受的代价。对调用方透明——响应码和响应体形状
  不变。

### 4.2 新增回收站接口

- `GET /api/v1/files/trash`(§7.10):按 `batch_id` 分组列出当前用户回收站,同一次删除
  动作产生的多行文件合并显示成一条,按 `deletedAt` 倒序排列,支持 `page`/`pageSize`。
  响应元素形状 `{id,name,type,sizeBytes,modifiedAt,deletedAt,parentPath}`,`id` 就是
  `batch_id`,`parentPath` 是删除那一刻所在目录的虚拟路径,根目录下是 `"/"`。
- `POST /api/v1/files/trash/restore`(§7.11):把 `ids`(即 `batch_id`)对应的记录按各自
  存的完整路径重新在 `files` 表建出目录结构,全部合法才生效;路径上任何一段冲突或最终
  位置已有同名节点时报 `409 DUPLICATE_NAME`。还原出来的是全新的节点行,`id` 和删除前
  不是同一个。
- `POST /api/v1/files/trash/purge`(§7.12):物理删除回收站里 `ids`(即 `batch_id`)指定
  的批次,天然幂等,不可撤销。
- `POST /api/v1/files/trash/empty`(§7.13):无条件物理删除当前用户回收站的全部行。

### 4.3 `GET /api/v1/admin/overview` 新增 `trash` 字段(§8.1)

```json
"trash": { "itemCount": 4, "bytes": 20971520 }
```

全部用户回收站的合计占用,`itemCount` 是分组后的批次数(按 `batch_id` 去重,和 §4.2 的
展示粒度一致),`bytes` 是全部行 `size_bytes` 求和。

## 5. 数据

完整字段/索引定义见 `docs/SCHEMA.md` §3.6 `files`、§3.9 `trashed_files`。第二版设计的
迁移序列(按顺序执行):

- `0013_files_add_deleted_at.up.sql` / `0015_files_drop_soft_delete.up.sql`:第一版
  软删除方案加的 `deleted_at`/`active_name` 列在这一版被撤销,`files` 表唯一键换回直接
  约束 `name`——`files` 表重新回到"只装存活节点"的单一形态。
- `0014_trashed_files.up.sql`:新增独立的 `trashed_files` 表,字段见 `docs/SCHEMA.md`
  §3.9(`owner_id`、`batch_id`、`content_id`、`size_bytes`、`modified_at`、`full_path`、
  `origin_parent_path`、`entry_type`、`display_name`、`deleted_at`)。

`internal/files.Service` 的核心方法(签名見 `internal/files/files.go`):

```go
// Delete/BatchDelete:把节点连同子树物理移出 files 表,子树里的文件各自写一行
// trashed_files,写入和物理删除绑在同一个 SQL 事务里。
func (s *Service) Delete(ctx context.Context, ownerID, id uint64) *Error
func (s *Service) BatchDelete(ctx context.Context, ownerID uint64, ids []uint64) *Error

// Restore:按 full_path 逐级重建目录结构,全部合法才生效,整个过程在一个事务里。
func (s *Service) Restore(ctx context.Context, ownerID uint64, ids []uint64) ([]Node, *Error)

// PurgeDeleted/EmptyTrash:物理删除 trashed_files 里匹配的行,天然幂等。
func (s *Service) PurgeDeleted(ctx context.Context, ownerID uint64, ids []uint64) *Error
func (s *Service) EmptyTrash(ctx context.Context, ownerID uint64) *Error

// ListTrash:按 batch_id 分组,folder 类型合并成一条。
func (s *Service) ListTrash(ctx context.Context, ownerID uint64, params ListTrashParams) ([]TrashEntry, int, *Error)
```

`Service` 内存镜像从一张 `nodes` map 变成两张:`nodes map[uint64]Node`(只有存活节点)
和 `trash map[uint64]TrashRow`(`trashed_files` 的镜像,以 trash 表自己的行 id 为键,
`BatchID` 是分组用的字段,和 `nodes` 的 id 空间不是一回事)。这是这个包第一次引入
`*sql.Tx`——`trashOne`(Delete/BatchDelete)和 `Restore` 需要多条语句一起成功或一起
作废,不能像其它方法那样依赖单条语句的隐式提交。

`internal/httpapi/file_handlers.go` 的 `handleListTrash`/`handleRestoreFiles`/
`handlePurgeFiles`/`handleEmptyTrash` 四个 handler 不需要改动——`TrashEntry` 的字段
形状(`ID,Name,Type,SizeBytes,ModifiedAt,DeletedAt,ParentPath`)和 handler 侧已经在用
的响应结构正好对应。

GC 相关:回收站里的文件虽然已经从 `files` 表移出,`trashed_files` 里的行仍然引用着
`content_id`,`ContentIDsInUse()` 同时扫描两张表,浅/深 GC 的引用计数把它们当作"存活"
处理,不会提前回收——只有 `purge`/`empty` 物理删除 `trashed_files` 的行之后,底层内容
才真正失去引用,交由既有的浅/深 GC(切片 13/17)按既定节奏回收。本切片不改动 GC 算法
本身。

## 6. 验收标准（第二版设计）

- 单条/批量删除后，节点从 files 表物理消失、"全部文件"列表看不到；非空文件夹删除后，
  回收站列表只看到这个文件夹一条合并显示的记录，不单独列出内部的子文件；原位置可以
  立刻创建/上传同名新节点。
- 删除一个递归下来完全没有文件的空文件夹后，回收站列表和看板占用都不出现任何痕迹
  （已知代价，用户已确认接受）。
- **回归验证**：先单独删除一个目录内的文件，该文件正常出现在回收站；之后再删除这个
  目录本身（目录里还有其它文件跟着一起删除），目录应该作为另一条独立记录出现，不会
  把之前那条文件记录合并/顶掉；还原目录也不会把这个独立更早删除的文件一起救回来——
  这是本次架构重做要修复的原始 bug，§0 记录的两轮补丁都未能干净地解决它。
- 还原：按记录的完整路径重新建出目录结构，即使原目录/中间层级已经被物理清空（无论是
  因为先被单独删除、还是被清空之后作为空壳一起删除）依然能正确重建；同一次请求里多个
  批次共享的祖先路径只建一次，不重复建。原位置/重建路径上有冲突时整批失败并报
  `DUPLICATE_NAME`，回收站状态不变（已插入的行也要回滚）。
- 彻底删除一个批次不影响回收站里其它独立的批次。
- 清空回收站后回收站列表为空、看板 `trash.itemCount`/`trash.bytes` 归零；对空回收站清空
  也返回成功。
- 看板"回收站占用"KPI 卡片能正确反映回收站当前占用（按 `batch_id` 分组计数），回收站
  为空时显示"0 B"/"回收站是空的"。
- 回收站页面的清空按钮在 `total === 0` 时禁用；分页/每页条数下拉框行为和 all-files.html
  已确认的分页控件一致（前端组件本身未改动，接口响应形状不变）。
- GC 引用计数（`ContentIDsInUse`）覆盖 `trashed_files` 里的行，回收站内容不会被浅/深
  GC 提前回收。
- `internal/files`/`internal/httpapi` 全量测试通过（对 `config.json` 配置的真实 MySQL，
  `zvtest_` 前缀隔离）；`go build -buildvcs=false -o build/zonevaultd ./cmd/zonevaultd`
  通过。前端未改动，不需要重新构建 `web-ui`。

确认以上实现符合预期后，我会把本文档状态更新为"已验收"，随其它变更一并提交。
