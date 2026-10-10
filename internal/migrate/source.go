// migrate 包负责创建和校验 ZoneVault 的数据库 schema。
//
// 每张表的建表或改表都是 sqlite/sql/ 目录下一个独立的文件,命名为 NNNN_<name>.up.sql,
// 编译进二进制。数据库会记录自己跑过哪些文件以及每个文件的 SHA-256,这样启动
// 时就能判断即将使用的 schema 是否还和这次构建里的 SQL 一致。
//
// 版本 0000 负责创建记账表本身，与其它待执行版本一起在同一事务内提交。
package migrate

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strconv"
)

//go:embed sqlite/sql/*.up.sql
var embedded embed.FS

// sourceDir 是迁移文件所在的目录,不管是嵌入的 FS 还是测试传入的 fs.FS 都用
// 这个名字。
const sourceDir = "sql"

// fileNamePattern 是唯一允许的迁移文件命名形式。
var fileNamePattern = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.up\.sql$`)

// Migration 对应一个 NNNN_<name>.up.sql 文件。
type Migration struct {
	Version  uint64
	Name     string
	FileName string
	SQL      string
	Checksum string // SQL 内容的小写十六进制 SHA-256
}

// EmbeddedSource 返回编译进这个二进制的迁移集合。
func EmbeddedSource() ([]Migration, error) {
	source, err := fs.Sub(embedded, "sqlite")
	if err != nil {
		return nil, err
	}
	return LoadFS(source)
}

// LoadFS 读取 fsys 的 sql 目录下的每一个迁移文件,按版本号排序。版本号必须从
// 0000 开始连续递增,不允许缺号或重号;任何不符合命名规则的文件都是错误,不会
// 被静默跳过。
func LoadFS(fsys fs.FS) ([]Migration, error) {
	entries, err := fs.ReadDir(fsys, sourceDir)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sourceDir, err)
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s holds no migration files", sourceDir)
	}

	out := make([]Migration, 0, len(entries))
	claimed := make(map[uint64]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			return nil, fmt.Errorf("%s/%s: subdirectories are not allowed", sourceDir, name)
		}
		match := fileNamePattern.FindStringSubmatch(name)
		if match == nil {
			return nil, fmt.Errorf("%s/%s: name must be NNNN_<name>.up.sql", sourceDir, name)
		}
		version, err := strconv.ParseUint(match[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s/%s: %w", sourceDir, name, err)
		}
		if prev, dup := claimed[version]; dup {
			return nil, fmt.Errorf("version %04d is claimed by both %s and %s", version, prev, name)
		}
		claimed[version] = name

		body, err := fs.ReadFile(fsys, path.Join(sourceDir, name))
		if err != nil {
			return nil, fmt.Errorf("read %s/%s: %w", sourceDir, name, err)
		}
		sum := sha256.Sum256(body)
		out = append(out, Migration{
			Version:  version,
			Name:     match[2],
			FileName: name,
			SQL:      string(body),
			Checksum: hex.EncodeToString(sum[:]),
		})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	for i, m := range out {
		if m.Version != uint64(i) {
			return nil, fmt.Errorf("%s: versions must run from 0000 without gaps, expected %04d", m.FileName, i)
		}
	}
	return out, nil
}
