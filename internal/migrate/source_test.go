package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"testing/fstest"
)

func TestEmbeddedSourceIsWellFormed(t *testing.T) {
	source, err := EmbeddedSource()
	if err != nil {
		t.Fatalf("EmbeddedSource: %v", err)
	}
	if len(source) == 0 {
		t.Fatal("no migrations are embedded")
	}
	for i, m := range source {
		if m.Version != uint64(i) {
			t.Errorf("source[%d].Version = %d, want %d", i, m.Version, i)
		}
		if m.SQL == "" {
			t.Errorf("%s is empty", m.FileName)
		}
		sum := sha256.Sum256([]byte(m.SQL))
		if want := hex.EncodeToString(sum[:]); m.Checksum != want {
			t.Errorf("%s checksum = %s, want %s", m.FileName, m.Checksum, want)
		}
	}

	// Version 0000 must create the bookkeeping table, because Runner applies it
	// unconditionally to bootstrap everything else.
	first := source[0]
	if first.Name != DefaultTableName {
		t.Errorf("first migration = %s, want %s", first.FileName, DefaultTableName)
	}
	if !strings.Contains(first.SQL, "CREATE TABLE IF NOT EXISTS `"+DefaultTableName+"`") {
		t.Errorf("%s does not create %s idempotently:\n%s", first.FileName, DefaultTableName, first.SQL)
	}
}

func mapFS(files map[string]string) fstest.MapFS {
	out := fstest.MapFS{}
	for name, body := range files {
		out[sourceDir+"/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return out
}

func TestLoadFSOrdersByVersion(t *testing.T) {
	source, err := LoadFS(mapFS(map[string]string{
		"0002_second.up.sql":      "SELECT 2;",
		"0000_bookkeeping.up.sql": "SELECT 0;",
		"0001_first.up.sql":       "SELECT 1;",
	}))
	if err != nil {
		t.Fatalf("LoadFS: %v", err)
	}
	var got []string
	for _, m := range source {
		got = append(got, m.FileName)
	}
	want := "0000_bookkeeping.up.sql,0001_first.up.sql,0002_second.up.sql"
	if strings.Join(got, ",") != want {
		t.Errorf("order = %v, want %s", got, want)
	}
	if source[1].Name != "first" {
		t.Errorf("Name = %q, want %q", source[1].Name, "first")
	}
}

func TestLoadFSRejectsMalformedSets(t *testing.T) {
	cases := map[string]map[string]string{
		"gap in versions": {
			"0000_a.up.sql": "SELECT 0;",
			"0002_c.up.sql": "SELECT 2;",
		},
		"does not start at zero": {
			"0001_a.up.sql": "SELECT 1;",
		},
		"duplicate version": {
			"0000_a.up.sql":     "SELECT 0;",
			"0000_a.up.sql.bak": "SELECT 0;",
		},
		"unnumbered file": {
			"0000_a.up.sql": "SELECT 0;",
			"notes.md":      "hello",
		},
		"down migration": {
			"0000_a.up.sql":   "SELECT 0;",
			"0001_a.down.sql": "DROP TABLE a;",
		},
		"uppercase name": {
			"0000_Users.up.sql": "SELECT 0;",
		},
		"short version prefix": {
			"000_a.up.sql": "SELECT 0;",
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadFS(mapFS(files)); err == nil {
				t.Fatal("LoadFS succeeded, want an error")
			}
		})
	}
}

func TestLoadFSRejectsEmptyDirectory(t *testing.T) {
	if _, err := LoadFS(fstest.MapFS{sourceDir + "/.keep": &fstest.MapFile{}}); err == nil {
		t.Fatal("LoadFS succeeded on a directory with no migrations, want an error")
	}
}
