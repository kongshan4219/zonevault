# 切片 52：Web 下载补 `ETag`

状态：验收通过，已合并 `main`。

Web 下载、预览与分享内容根据已有 MD5 下发 ETag，与 S3 内容校验器一致。

## 1. 设计依据

内容 MD5 已保存在 `zone_contents` 并用于 S3 ETag，Web 下载与分享复用同值可以支持条件请求，
无需新增字段或重读整份内容。使用带双引号的小写 MD5 强校验器，预览与下载 URL 各自缓存。
历史 MD5 为空时不下发 ETag；不补算，避免隐藏的设备读放大，也不引入与 S3 不同的 ID 校验器。

## 2. 接口

当前接口契约：[7. 文件管理接口(`/api/v1/files/*`)](../http-api/07-files.md)、[15. S3 原生协议端点(独立监听器,非 `/api/v1/`)](../http-api/15-s3-protocol.md)、[16. 分享内容访问(独立路由,非 `/api/v1/`)](../http-api/16-shared-content.md)。

## 3. 实现

认证下载和 `writeSharedFileContent` 都在 ServeContent 之前设置非空 MD5 的 ETag。
token 与有效期先于内容条件请求检查：撤销/过期后带旧 ETag 也必须得到 404，而不是 304。
不额外改变 Cache-Control；有 MD5 的 If-None-Match/If-Match/If-Range 行为见当前接口。

## 4. 验收标准

### 4.1 内容响应与条件请求

1. 认证下载、`?disposition=inline` 预览、公开链接/文件分享/文件夹分享里的文件，响应头都带
   `ETag: "<md5>"`，值与同一份内容走 S3 `GetObject` 拿到的完全相同。
2. 带 `If-None-Match: "<上一次拿到的 ETag>"` 重新请求得到 `304` 且无响应体；值不匹配时得到
   `200` 完整内容。
3. `If-Match` 匹配时正常返回、不匹配时 `412`；`If-Range` 带匹配的 ETag + `Range` 得到 `206`，
   不匹配时退化成 `200` 完整内容。
4. 不带任何条件头的请求、Range 请求（含多段、越界 `416`）行为与[切片 28](28-range-reads.md)
   验收时一致。
5. AGENTS.md §7 门禁：`internal/httpapi` 包测试 → 全量 `make test`，并同步检查
   `docs/HTTP_API.md`。

## 5. 维护约束与验证边界

用户真实服务端协议脚本验收 23/23 通过。真实浏览器缓存复用、历史 `md5 IS NULL` 内容分支尚未单独实测；有 MD5 的 Web/S3 ETag 同值。

[当前接口](../HTTP_API.md) · [当前表结构](../SCHEMA.md) · [返回切片目录](README.md)
