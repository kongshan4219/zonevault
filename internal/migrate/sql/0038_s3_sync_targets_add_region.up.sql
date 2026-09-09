ALTER TABLE `s3_sync_targets`
  ADD COLUMN `region` VARCHAR(64) NOT NULL DEFAULT 'us-east-1'
  COMMENT 'SigV4 签名区域(实现阶段发现的缺口,用户已确认补上,见 docs/slices/36-s3-bucket-sync.md §6):留空按 us-east-1 处理,MinIO/Ceph RGW 等自建服务通常忽略该值,真实 AWS S3 非 us-east-1 的桶需按实际区域填写'
  AFTER `remote_bucket`;
