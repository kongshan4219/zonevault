# 切片 29：文件公开链接

状态：已由[切片 33](33-file-share-links.md)替代。

## 1. 当前范围

公开访问文件的能力保留，授权方式使用独立 token；旧 `is_public` 列和 `/public/files/{id}`
入口已经移除。当前实现不依赖可枚举的文件 ID 作为分享能力。

### 1.5 内容类型与展示

公开内容仅对安全预览白名单 inline，文本强制 `text/plain`；HTML/SVG 与未知类型下载。
当前规则见[预览白名单](35-file-preview/state.md#32-预览白名单前后端各自维护一份必须保持一致)
与[匿名内容接口](../http-api/16-shared-content.md)。


## 2. 交互与状态

文件分享可设有效期、撤销或重新生成，见[切片 33](33-file-share-links.md)。
目录分享与浏览见[切片 34](34-folder-share-links.md)。


## 3. 维护依据

匿名内容走独立公开路由，先检查 token、有效期及目标状态，再处理内容条件请求。
撤销或过期必须优先于旧 ETag 的缓存验证，不能返回 304 绕过失效检查。


## 4. 接口

[分享管理](../http-api/07-files.md)与[匿名内容访问](../http-api/16-shared-content.md)。

### 4.3 匿名内容

旧公开文件路由已移除，当前使用[分享内容接口](../http-api/16-shared-content.md)。

## 5. 数据

迁移 0035 将原公开文件转为永久 token 分享并删除 `files.is_public`，当前结构见
[`file_shares`](../schema/file_shares.md)。


## 6. 回归要点

检查未授权、失效、撤销和目标删除；内容读取沿用[Range](28-range-reads.md)与[ETag](52-web-download-etag.md)。

[返回切片目录](README.md)
