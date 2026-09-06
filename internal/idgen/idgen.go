// idgen 包统一生成 ZoneVault 各表主键使用的 UUID。所有主键改用 UUIDv7 之后
// (原自增 BIGINT 方案的取舍见分支 chore/uuid-primary-keys 的提交记录),新
// 生成的 id 一律经过这里,不在各业务包里各自调用 uuid.NewV7。
package idgen

import "github.com/google/uuid"

// New 生成一个新的 UUIDv7 主键。UUIDv7 的高位是毫秒级时间戳,同一批新插入的
// 行在 BINARY(16) 主键上天然递增,避免随机 UUID(v4)当聚簇主键时常见的
// InnoDB 插入性能下降和页分裂问题;数据库里仍然按标准 RFC 4122 字节序存 16
// 字节原始值,不用 MySQL UUID_TO_BIN 的 swap_flag 优化(那是给 v1 这种时间戳
// 不在最高位的版本用的,v7 不需要)。
func New() uuid.UUID {
	return uuid.Must(uuid.NewV7())
}
