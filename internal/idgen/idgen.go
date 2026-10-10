// idgen 包统一生成 ZoneVault 各表主键使用的 UUID。所有主键改用 UUIDv7 之后
// (原自增 BIGINT 方案的取舍见分支 chore/uuid-primary-keys 的提交记录),新
// 生成的 id 一律经过这里,不在各业务包里各自调用 uuid.NewV7。
package idgen

import "github.com/google/uuid"

// New 生成一个新的 UUIDv7 主键，高位保留毫秒时间戳。
// 数据库使用 16 字节 BLOB，按 UUID 标准字节序存储，不进行字段重排。
func New() uuid.UUID {
	return uuid.Must(uuid.NewV7())
}
