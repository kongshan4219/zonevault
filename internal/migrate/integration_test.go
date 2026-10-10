package migrate

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"zonevault/internal/database"
)

func TestIntegrationMigrationPlan(t *testing.T) {
	base, err := EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	if len(base) != 20 || base[18].Name != "devices_registration" || base[19].Name != "s3_sync_publications" {
		t.Fatal("unexpected migration chain")
	}
	body := []byte(base[19].SQL)
	base = base[:19]
	fs := fstest.MapFS{}
	for _, m := range base {
		fs["sql/"+m.FileName] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	fs["sql/0018_s3_sync_publications.up.sql"] = &fstest.MapFile{Data: body}
	if _, err = LoadFS(fs); err == nil || !strings.Contains(err.Error(), "claimed by both") {
		t.Fatalf("duplicate not rejected: %v", err)
	} else {
		t.Log(err)
	}
	delete(fs, "sql/0018_s3_sync_publications.up.sql")
	fs["sql/0019_s3_sync_publications.up.sql"] = &fstest.MapFile{Data: body}
	source, err := LoadFS(fs)
	if err != nil {
		t.Fatal(err)
	}
	if len(source) != 20 {
		t.Fatal(len(source))
	}
	for _, mode := range []string{"empty", "main0017", "device0018", "rollback0019", "independent_sync0018"} {
		t.Run(mode, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "metadata.db")
			db, err := database.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			ctx := testCtx(t)
			prefix := 0
			switch mode {
			case "main0017", "rollback0019", "independent_sync0018":
				prefix = 18
			case "device0018":
				prefix = 19
			}
			if prefix > 0 {
				if _, err := (&Runner{DB: db, Source: source[:prefix]}).Run(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "independent_sync0018" {
				legacy := append([]Migration(nil), source[:18]...)
				m := source[19]
				m.Version = 18
				m.FileName = "0018_s3_sync_publications.up.sql"
				legacy = append(legacy, m)
				if _, err := (&Runner{DB: db, Source: legacy}).Run(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := (&Runner{DB: db, Source: source}).Run(ctx); !errors.Is(err, ErrChecksumMismatch) {
					t.Fatalf("ambiguous 0018 accepted: %v", err)
				}
				return
			}
			if mode == "rollback0019" {
				broken := replaceSQL(source, 19, source[19].SQL+"\nINSERT INTO deliberately_missing_table VALUES (1);")
				if _, err := (&Runner{DB: db, Source: broken}).Run(ctx); err == nil {
					t.Fatal("fault accepted")
				}
				var n int
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&n); err != nil || n != 18 {
					t.Fatal("ledger not rolled back", n, err)
				}
				if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name='registered'").Scan(&n); err != nil || n != 0 {
					t.Fatal("ALTER not rolled back", n, err)
				}
				mustNotExist(t, db, "s3_sync_publications")
			}
			r := &Runner{DB: db, Source: source}
			if _, err := r.Run(ctx); err != nil {
				t.Fatal(err)
			}
			var n int
			for q, want := range map[string]int{"SELECT COUNT(*) FROM schema_migrations": 20, "SELECT COUNT(*) FROM sqlite_schema WHERE type='table'": 18, "SELECT COUNT(*) FROM users": 1} {
				if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil || n != want {
					t.Fatal(q, n, err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db, err = database.Open(p)
			if err != nil {
				t.Fatal(err)
			}
			r.DB = db
			if _, err := r.Run(ctx); err != nil {
				t.Fatal("restart", err)
			}
			if _, err := r.Check(ctx); err != nil {
				t.Fatal("check", err)
			}
			if _, err := (&Runner{DB: db, Source: source[:18]}).Run(ctx); !errors.Is(err, ErrUnknownVersion) {
				t.Fatal("old binary did not fail closed", err)
			}
			t.Logf("%s: reopened SQLite, 20 migrations, 18 tables, seed unique, older binary refused", mode)
		})
	}
}

func TestIntegrationAfterFailTransactionSemantics(t *testing.T) {
	db, _ := newFixture(t)
	ctx := testCtx(t)
	if _, err := db.ExecContext(ctx, "CREATE TABLE fail_probe(id INTEGER); CREATE TRIGGER fail_after AFTER INSERT ON fail_probe BEGIN SELECT RAISE(FAIL,'probe'); END;"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO fail_probe VALUES(1)"); err == nil {
		t.Fatal("missing failure")
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM fail_probe").Scan(&n); err != nil || n != 1 {
		t.Fatal("autocommit probe", n, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO fail_probe VALUES(2)"); err == nil {
		t.Fatal("missing tx failure")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM fail_probe").Scan(&n); err != nil || n != 1 {
		t.Fatal("explicit rollback retained row", n, err)
	}
	t.Log("AFTER INSERT RAISE(FAIL): autocommit retained row; explicit transaction rollback removed its row")
}
