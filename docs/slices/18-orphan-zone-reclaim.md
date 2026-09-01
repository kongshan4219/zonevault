# 切片 18：孤儿 zone 回收

状态：验收通过
分支：`feature/slice-18-orphan-zone-reclaim`

## 1. 可行性

**解决的问题。** 切片 [17-deep-gc](17-deep-gc.md) 验收后，用户报告真实设备上出现"删除所有
文件后仍有一个 zone 显示部分写入，但数据库已经没有任何记录"的现象。定位到根因：深 GC 第一步
账本清理（`reclaimDeadContentLedger`）曾经丢弃它返回的 `touched` 集合，没有像浅 GC 一样对
清理后已空的 zone 立即做 `zoneIsEmpty`→`resetZone` 收尾——这个 bug 本身已经在切片 17 分支
内当次修复（commit `7662384`），但它揭示了一个更根本的缺口：**现有的浅 GC/深 GC 全部只从
DB 侧发现"要清理什么"，从不反向核对物理层**。只要未来出现任何类似的账本先于物理被清空的
路径（不管是已知 bug 的其它变种，还是崩溃时序、人工介入），这个 zone 就会永久卡在"真实磁盘
占着字节、DB 零记录、任何现有代码路径都发现不了"的状态，只能靠人工写一次性诊断脚本才能定位
——这次就是这么处理真实 zone 13（`/mnt/smr/sda/seq/13`，194,932,736 字节，DB 零记录）的。
本切片把这套临时诊断手法变成系统自带、可重复使用的核对机制，并顺带收回 zone 13 本身。

**项目边界。** 复用既有 `zonewrite` 包（`gc.go`/`usage.go`/`deepgc.go`）和已验收的深 GC
接口/UI，不引入新技术栈、新管理入口、新系统级依赖，符合 CLAUDE.md 第 1 节。

**方案对比与决策（2026-09-01，对话中确认）：**

| # | 决策点 | 选定方案 | 被否方案与理由 |
| :-- | :--- | :--- | :--- |
| 1 | 发现之后怎么处理 | **复用深 GC 现有的"查询候选→执行"两步入口**，孤儿 zone 无声混进候选池，不新增管理入口 | 独立新建"孤儿 zone 核对"管理入口（查询+执行两步，仿深 GC 模式）：会让后台多出一套几乎重复的 UI/API，和"孤儿字节本质上就是深 GC 要处理的对象"这一事实不符；只读诊断报告（不做任何回收动作）：不算"处理"，管理员仍要手动 SSH truncate，没有解决用户提出的诉求 |
| 2 | 检测方法 | **逐 zone 精确对比**：每个 zone 上 `zone_content_segments`（不分 `pending`/`committed`、不分是否还有存活引用）的 `MAX(offset+length)`，按写入对齐边界（`seqWriteAlignment()`）向上取整，得到"DB 认为这个 zone 应该用到多少字节"；真实物理大小超过这个数，超出部分即孤儿字节 | 聚合总量对比（`SUM(zone_contents.size_bytes)` vs 全设备物理占用总和，用户最初的想法）：`size_bytes` 是逻辑字节数、不含 O_DIRECT 对齐补零，即使系统完全健康也会有天然差值，没法和真正的孤儿字节区分开；而且只能得出"这台设备上有问题"，定位不到具体 zone，没法直接喂给按 zone 操作的候选池/执行逻辑 |
| 3 | 候选范围 | **覆盖所有存在孤儿字节的 zone**：不管是"整 zone 全孤儿"（DB 高水位=0，如 zone 13）还是"前段有活数据、只有尾部是孤儿字节"的混合情况，都算候选 | 只处理"整 zone 全孤儿"（本切片可行性讨论初版曾提出的更保守范围）：用户明确要求扩大到全部孤儿情况；复核后发现混合情况执行阶段不需要任何额外代码——`migrateZoneSegments` 已经会把 DB 认识的活段搬走，剩下不管是不是孤儿字节，Reset 时一并清零，收窄范围反而没有工程收益 |
| 4 | 候选是否受阈值限制 | 孤儿字节**无条件**进候选池，不受管理员填的存活率阈值限制 | 套用和"已写满低存活率"候选同一套阈值过滤：孤儿字节是 DB 完全不知情的确定性浪费空间，不是"值不值得搬"的经济权衡，不应该因为阈值设置偏保守就被过滤掉 |
| 5 | 候选排序 | 孤儿 zone 作为独立分组排在**最前面**（组内仍按存活字节从少到多），其后是原有的"已写满、低存活率"候选 | 混入现有"存活字节从少到多"统一排序、不单独分组：对于零存活字节的纯孤儿 zone 结果一样（天然排最前），但对"有一定存活字节的混合孤儿 zone"会和普通低存活率候选混排，不满足用户明确提出的"孤儿优先"要求 |
| 6 | UI/交互 | **完全无变化**，管理员对"这批候选里有没有孤儿"无感——同一个候选数字、同一套状态机、同一个执行按钮，阈值输入框语义不变（只对非孤儿候选起过滤作用） | 候选列表标注"孤儿"来源：需要新字段、新前端渲染分支，且管理员不需要知道这个区分就能做出"要不要执行"的决策，不新增信息量 |

**结论：做。**

## 2. 原型

不新增、不修改任何 UI 交互，完全复用切片 [17-deep-gc](17-deep-gc.md) §2 已确认的深 GC
原型——候选区数字口径变宽了（可能包含孤儿 zone），但视觉状态、状态机、九个场景一个都不变。
决策 6 已经明确"管理员无感"，没有需要新走一遍 `/design` 的界面改动。

## 3. 字段与状态

不新增前端状态、不新增状态机，沿用切片 17 §3.1 的 `DeepGcCandidateState`/`DeepGcRunState`
原样。

### 3.1 候选池计算（相对切片 17 §3.2 的扩展，替换而非新增查询）

单条 SQL 同时算出两个聚合，替换原来只算 `live_bytes` 的查询：

```sql
SELECT s.zone,
       SUM(CASE WHEN c.status = 'committed'
                  AND EXISTS (SELECT 1 FROM files f WHERE f.content_id = c.id)
                THEN s.length ELSE 0 END) AS live_bytes,
       MAX(s.offset + s.length)          AS high_water
FROM zone_content_segments s
JOIN zone_contents c ON c.id = s.content_id
WHERE c.device_id = ?
GROUP BY s.zone
```

`live_bytes` 口径不变（只数已提交且仍有存活引用的段），驱动原有"已写满、低存活率"候选；
`high_water` 刻意不加 `status`/存活性过滤——只要 DB 里存在任何一行 segment 落在这个偏移
范围，这段物理空间就"被认领过"，不算孤儿：哪怕内容已逻辑死亡但账本还没清理（那是"低存活率"
概念在管，不是"孤儿"概念），哪怕是正在写入中途的 `pending` 行（候选查询接口不加锁，可能
撞上正在写的 zone，这样处理不会把"正常写入中"误判成孤儿，和 §3.6 一致的只读容忍精神）。

对设备上每个非空闲 zone（`scanZoneWriteProgress` 扫出的 `partialZones ∪ fullZones`，见
§5.1）：

```
expected  = alignUp(high_water[zone], alignment)   // zone 没有任何 segment 行时 high_water=0
hasOrphan = physicalSize[zone] > expected
isFullLow = zone ∈ fullZones && live_bytes[zone]*100 < threshold*zoneSizeBytes
候选      = hasOrphan || isFullLow
```

排序：`hasOrphan` 分组在前（决策 5），组内按 `live_bytes` 升序；`hasOrphan=false` 的候选
（即原有"已写满低存活率"）排在后面，同样按 `live_bytes` 升序；存活字节相同时按 zone 编号
稳定排序（沿用切片 17 既有 tie-break）。

`estimatedBytes` 口径不变：候选数 × `zoneSizeBytes`（回收拿回的是整个 zone 的容量，和之前
一致，与候选是不是孤儿无关）。

### 3.2 执行阶段（零改动，确认结论）

`RunDeepGC` 第 3 步的 `migrateZoneSegments`（搬走 DB 认识的活段）+ `zoneIsEmpty` +
`resetZone` 组合不需要任何代码改动就能正确处理孤儿候选：孤儿 zone 要么零活段（直接判定
已空、Reset），要么有活段但同时有孤儿尾部（活段搬完之后，不管物理上还剩多少孤儿字节，
Reset 时一并清零）。第 1 步的账本清理（`reclaimDeadContentLedger`）和随后的
`touched`→`zoneIsEmpty`→`resetZone` 收尾逻辑（切片 17 验收后修复的那部分）原样保留。

## 4. 接口

**零接口改动。** 完全复用切片 17 §4 已确认的两个接口（`GET
/api/v1/admin/gc/deep/candidates`、`POST /api/v1/admin/gc/deep/run`），请求/响应形状、
鉴权级别（`requireSuperAdmin`）、错误码表都不变。唯一变化是候选池的计算口径（§3.1），
不是接口契约的一部分。

`docs/HTTP_API.md` §11.1 目前的文字描述"已写满的 zone 存活率低于这个阈值"需要在验收通过
后同步改成"已写满、低存活率的 zone，以及任何存在孤儿字节的 zone（不受阈值限制）"，按
CLAUDE.md 第 3 节的约定，回写留到验收通过时统一做。

## 5. 数据

**零 schema 改动**，复用 [SCHEMA.md §3.4/3.6/3.7/3.8](../SCHEMA.md)
`devices`/`files`/`zone_contents`/`zone_content_segments` 四张表现有列，不新增列、不新增
表、不写 migration 文件。

### 5.1 `internal/zonewrite/usage.go`

`scanZoneWriteProgress` 的 `partial` 从纯计数改成也返回 `partialZones []uint64`（和切片
17 给 `fullZones` 做过的同类改动一致）——孤儿检测需要遍历"已写满 ∪ 部分写入"的全部 zone
编号，不能像原来只看 `fullZones`。`ZoneUsage()` 唯一调用点相应改成
`PartialZones: len(partialZones)`，不改变 `GET /api/v1/admin/zones/usage` 的响应行为。

### 5.2 `internal/zonewrite/deepgc.go`

`deepGCCandidateZones` 按 §3.1 重写：SQL 换成同时查 `live_bytes`+`high_water`；入参从
只接受 `fullZones` 改成同时接受 `fullZones`/`partialZones`；候选判定和排序按 §3.1 的
`hasOrphan`/`isFullLow` 逻辑重写。`DeepGCCandidates`/`RunDeepGC` 的调用点相应改成同时传入
两个 zone 集合。对齐边界复用已有的 `seqWriteAlignment()`/`alignUp`（`alloc.go`），不新增
常量。

### 5.3 测试

`internal/zonewrite/deepgc_test.go` 新增用例：零存活整 zone 孤儿在"部分写入"分类下也被
候选（真实 zone 13 场景的合成复现）；混合"有活段+孤儿尾部"的 zone 执行后活段被搬走、孤儿
字节被清零；孤儿候选不受阈值限制（阈值设成 1 时孤儿依然出现）；候选排序孤儿分组在前。

## 6. 实现与验收

验收标准：真实 `/mnt/smr/sda/seq/13`（194,932,736 字节，DB 零记录）作为黑盒验收对象——
管理员在后台查询深 GC 候选时 zone 13 第一次出现在数字里，点击"执行深度回收"后被真正
Reset（物理归零），全程通过已有深 GC 面板完成，不需要任何额外操作，验证决策 6"无感"成立。
