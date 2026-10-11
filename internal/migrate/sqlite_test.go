package migrate

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
)

func TestSQLiteBaselineCreatesCurrentSchemaAndAdmin(t *testing.T) {
	db, _ := newFixture(t)
	source, err := EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	runner := &Runner{DB: db, Source: source}
	status, err := runner.Run(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	if !status.Bootstrapped || len(status.Applied) != len(source) {
		t.Fatalf("status: %+v", status)
	}
	var id uuid.UUID
	var hash string
	var admin, mustChange bool
	if err := db.QueryRowContext(testCtx(t), "SELECT id, password_hash, is_admin, must_change_password FROM users WHERE username='admin'").Scan(&id, &hash, &admin, &mustChange); err != nil {
		t.Fatal(err)
	}
	if id.Version() != 7 || id.Variant() != uuid.RFC4122 || !admin || mustChange || bcrypt.CompareHashAndPassword([]byte(hash), []byte("admininit")) != nil {
		t.Fatal("admin seed does not match existing login contract")
	}
	var tables int
	if err := db.QueryRowContext(testCtx(t), "SELECT count(*) FROM sqlite_schema WHERE type='table'").Scan(&tables); err != nil || tables != 18 {
		t.Fatalf("tables: %d %v", tables, err)
	}
	if _, err := runner.Run(testCtx(t)); err != nil {
		t.Fatalf("repeat bootstrap: %v", err)
	}
	var total int
	if err := db.QueryRowContext(testCtx(t), "SELECT count(*) FROM users").Scan(&total); err != nil || total != 1 {
		t.Fatalf("duplicate seed: %d %v", total, err)
	}
	ctx := context.Background()
	owner, root := uuid.New(), uuid.Nil
	insert := "INSERT INTO files (id, owner_id, parent_id, name, type, size_bytes, created_at, modified_at) VALUES (?, ?, ?, ?, 'folder', ?, ?, ?)"
	newID := uuid.New()
	if _, err := db.ExecContext(ctx, insert, newID[:], owner[:], root[:], "文件夹", 0, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   []byte
		name string
		size any
	}{
		{[]byte{1}, "bad-id", 0},
		{newID[:], "文件夹", 0},
		{uuid.Nil[:], "negative", -1},
		{uuid.Nil[:], "invalid-type", "not an integer"},
		{uuid.Nil[:], "overflow", ^uint64(0)},
	} {
		if _, err := db.ExecContext(ctx, insert, tc.id, owner[:], root[:], tc.name, tc.size, time.Now(), time.Now()); err == nil {
			t.Errorf("accepted invalid row %s", tc.name)
		}
	}
	// 根目录唯一性不能被不同 UUID 绕过。
	newID = uuid.New()
	if _, err := db.ExecContext(ctx, insert, newID[:], owner[:], root[:], "文件夹", 0, time.Now(), time.Now()); err == nil {
		t.Fatal("duplicate root folder")
	}
}

func TestDeviceRegistrationMigrationPreservesExistingIdentity(t *testing.T) {
	db, _ := newFixture(t)
	source, err := EmbeddedSource()
	if err != nil {
		t.Fatal(err)
	}
	if len(source) < 19 || source[18].Name != "devices_registration" {
		t.Fatal("update upgrade fixture for new migration")
	}
	old := source[:18] // main 的 0000–0017，不能以末项推断旧库版本。
	if _, err := (&Runner{DB: db, Source: old}).Run(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if _, err := db.ExecContext(testCtx(t), "INSERT INTO devices (id,device_id,device_path,capacity_bytes,zone_size_bytes,nr_zones,max_open_zones,logical_block_size,registered_at) VALUES (?, 'synthetic-wwid','synthetic-path',1,1,1,1,1,0)", id[:]); err != nil {
		t.Fatal(err)
	}
	runner := &Runner{DB: db, Source: source}
	if _, err := runner.Run(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	var got uuid.UUID
	var registered bool
	if err := db.QueryRowContext(testCtx(t), "SELECT id,registered FROM devices WHERE device_id='synthetic-wwid'").Scan(&got, &registered); err != nil {
		t.Fatal(err)
	}
	if got != id || !registered {
		t.Fatalf("upgraded identity=%s registered=%v", got, registered)
	}
	if _, err := runner.Run(testCtx(t)); err != nil {
		t.Fatal(err)
	}
}
