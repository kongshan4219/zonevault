-- 切片 06：取消登记保留身份，重新登记复用既有 UUID 与内容关联。
ALTER TABLE `devices` ADD COLUMN `registered` INTEGER NOT NULL DEFAULT 1 CHECK (`registered` IN (0, 1));
