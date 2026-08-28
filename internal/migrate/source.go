// Package migrate creates and verifies the ZoneVault database schema.
//
// Every table is created or altered by a standalone file under sql/, named
// NNNN_<name>.up.sql and compiled into the binary. The database records which
// of those files it has run together with each file's SHA-256, so startup can
// tell whether the schema it is about to use still matches the SQL shipped in
// this build.
//
// Version 0000 is special: it creates the bookkeeping table itself, so it runs
// unconditionally and is idempotent.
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

//go:embed sql/*.up.sql
var embedded embed.FS

// sourceDir is the directory holding migration files, in the embedded FS and
// in any fs.FS a test supplies.
const sourceDir = "sql"

// fileNamePattern is the only accepted migration file name form.
var fileNamePattern = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.up\.sql$`)

// Migration is one NNNN_<name>.up.sql file.
type Migration struct {
	Version  uint64
	Name     string
	FileName string
	SQL      string
	Checksum string // lowercase hex SHA-256 of SQL
}

// EmbeddedSource returns the migration set compiled into this binary.
func EmbeddedSource() ([]Migration, error) {
	return LoadFS(embedded)
}

// LoadFS reads every migration under the sql directory of fsys, ordered by
// version. Versions must run from 0000 upwards without gaps or duplicates, and
// any file that does not match the naming rule is an error rather than
// something to skip quietly.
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
