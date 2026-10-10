package auth

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestSQLiteAuthenticationRejectsStalePasswordAndRechecksState(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "member", Password: "original-password"})
	svc := newService(db, prefix, time.Now().UTC())
	cfg, err := svc.resolve()
	if err != nil {
		t.Fatal(err)
	}
	ctx := testCtx(t)
	var oldHash string
	if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT password_hash FROM `%susers` WHERE id = ?", prefix), id[:]).Scan(&oldHash); err != nil {
		t.Fatal(err)
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte("changed-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("UPDATE `%susers` SET password_hash = ? WHERE id = ?", prefix), string(newHash), id[:]); err != nil {
		t.Fatal(err)
	}
	if _, loginErr := loginWithHash(ctx, cfg, "member", oldHash, true); loginErr == nil || !errors.Is(loginErr.Err, errPasswordChanged) {
		t.Fatalf("stale login: %v", loginErr)
	}
	if err := changePasswordWithHash(ctx, cfg, id, "token", oldHash, "must-not-be-written"); err == nil || !errors.Is(err.Err, errPasswordChanged) {
		t.Fatalf("stale change: %v", err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("UPDATE `%susers` SET state = ? WHERE id = ?", prefix), StateDisabled, id[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := loginWithHash(ctx, cfg, "member", string(newHash), true); err == nil || err.Code != CodeAccountDisabled {
		t.Fatalf("disabled during password calculation: %v", err)
	}
	var count int
	if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM `%ssessions`", prefix)).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected sessions: %d %v", count, err)
	}
}

func TestSQLiteConcurrentLoginFailuresDoNotLoseCounts(t *testing.T) {
	db, prefix := newFixture(t)
	id := insertUser(t, db, prefix, seedUser{Username: "member", Password: "correct-password"})
	svc := newService(db, prefix, time.Now().UTC())
	ctx := testCtx(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.Login(ctx, "member", "wrong-password")
			if err == nil || (err.Code != CodeInvalidCredentials && err.Code != CodeAccountLocked) {
				t.Errorf("concurrent login: %v", err)
			}
		}()
	}
	wg.Wait()
	failed, locked, _ := userRow(t, db, prefix, id)
	if failed != 5 || !locked.Valid {
		t.Fatalf("failure count/lock: %d %+v", failed, locked)
	}
}

func TestSQLiteUsernameSearchPreservesCaseAndWildcards(t *testing.T) {
	db, prefix := newFixture(t)
	for _, name := range []string{"Alice", "alice", "中文甲", "中文乙", "a*b", "a?b", "a[b", "a%b", "a_b"} {
		insertUser(t, db, prefix, seedUser{Username: name, Password: "password"})
	}
	svc := newService(db, prefix, time.Now().UTC())
	for query, count := range map[string]int{"Alice": 1, "alice": 1, "中文_": 2, "中文%": 2, "a*b": 1, "a?b": 1, "a[b": 1, `a\%b`: 1, `a\_b`: 1} {
		result, err := svc.ListUsers(testCtx(t), ListUsersParams{Query: query, ViewerIsSuperAdmin: true})
		if err != nil || result.Total != count {
			t.Errorf("query %q: %+v %v", query, result, err)
		}
	}
}
