# ZoneVault 数据库表结构

运行时元数据库固定为 SQLite。这里索引当前结构；SQLite 切换的验收结论见[切换设计与验收](slices/54-sqlite-metadata.md#3-测试与验收)，逐表细节按需阅读。

## 1. 通用约定

[查看本章](schema/conventions.md)。

## 2. 变更方式

[查看本章](schema/changes.md)。

## 3. 表

- [3.1 `schema_migrations`](schema/schema_migrations.md)
- [3.2 `users`](schema/users.md)
- [3.3 `sessions`](schema/sessions.md)
- [3.4 `devices`](schema/devices.md)
- [3.5 `upload_tasks`](schema/upload_tasks.md)
- [3.6 `files`](schema/files.md)
- [3.7 `zone_contents`](schema/zone_contents.md)
- [3.8 `zone_content_segments`](schema/zone_content_segments.md)
- [3.9 `trashed_files`](schema/trashed_files.md)
- [3.10 `failure_messages`](schema/failure_messages.md)
- [3.11 `s3_credentials`](schema/s3_credentials.md)
- [3.12 `buckets`](schema/buckets.md)
- [3.13 `file_shares`](schema/file_shares.md)
- [3.14 `s3_sync_targets`](schema/s3_sync_targets.md)
- [3.15 `s3_sync_baseline_entries`](schema/s3_sync_baseline_entries.md)
- [3.16 `s3_multipart_uploads`](schema/s3_multipart_uploads.md)
- [3.17 `s3_multipart_parts`](schema/s3_multipart_parts.md)
- [3.18 `s3_sync_publications`](schema/s3_sync_publications.md)

## 4. 启动时的校验

[查看本章](schema/startup.md)。

[返回文档目录](README.md)
