package s3

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCreateCredentialGeneratesAccessKeyAndSecret(t *testing.T) {
	s := newTestService(t, testEpoch)
	cred, secret, err := s.CreateCredential(context.Background(), uuid.New(), "备份服务器")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if !strings.HasPrefix(cred.AccessKeyID, accessKeyIDPrefix) {
		t.Fatalf("AccessKeyID = %q, want prefix %q", cred.AccessKeyID, accessKeyIDPrefix)
	}
	if len(secret) != secretAccessKeyBytes*2 {
		t.Fatalf("len(secret) = %d, want %d (hex-encoded %d random bytes)", len(secret), secretAccessKeyBytes*2, secretAccessKeyBytes)
	}
	if cred.Note != "备份服务器" {
		t.Fatalf("Note = %q, want 备份服务器", cred.Note)
	}
	if cred.LastUsedAt != nil {
		t.Fatalf("LastUsedAt = %v, want nil for a brand new credential", cred.LastUsedAt)
	}
}

func TestCreateCredentialAllowsEmptyNote(t *testing.T) {
	s := newTestService(t, testEpoch)
	cred, _, err := s.CreateCredential(context.Background(), uuid.New(), "  ")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if cred.Note != "" {
		t.Fatalf("Note = %q, want empty after trimming whitespace-only input", cred.Note)
	}
}

func TestCreateCredentialRejectsNoteTooLong(t *testing.T) {
	s := newTestService(t, testEpoch)
	long := strings.Repeat("a", maxCredentialNoteLength+1)
	if _, _, err := s.CreateCredential(context.Background(), uuid.New(), long); err == nil || err.Code != CodeInvalidRequest {
		t.Fatalf("err = %v, want CodeInvalidRequest", err)
	}
}

func TestListCredentialsOrdersByCreatedAtDescAndExcludesSecret(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner := uuid.New()
	if _, _, err := s.CreateCredential(context.Background(), owner, "第一个"); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	later := testEpoch.Add(time.Hour)
	s.Now = func() time.Time { return later }
	if _, _, err := s.CreateCredential(context.Background(), owner, "第二个"); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}

	items, err := s.ListCredentials(context.Background(), owner)
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(items))
	}
	if items[0].Note != "第二个" || items[1].Note != "第一个" {
		t.Fatalf("order = [%q, %q], want newest first", items[0].Note, items[1].Note)
	}
}

func TestListCredentialsOnlyReturnsOwnUser(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner1, owner2 := uuid.New(), uuid.New()
	if _, _, err := s.CreateCredential(context.Background(), owner1, "用户1的密钥"); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if _, _, err := s.CreateCredential(context.Background(), owner2, "用户2的密钥"); err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	items, err := s.ListCredentials(context.Background(), owner1)
	if err != nil {
		t.Fatalf("ListCredentials: %v", err)
	}
	if len(items) != 1 || items[0].Note != "用户1的密钥" {
		t.Fatalf("items = %+v, want only user 1's credential", items)
	}
}

func TestRevokeCredentialRemovesRow(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner := uuid.New()
	cred, _, err := s.CreateCredential(context.Background(), owner, "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if err := s.RevokeCredential(context.Background(), owner, cred.ID); err != nil {
		t.Fatalf("RevokeCredential: %v", err)
	}
	items, lerr := s.ListCredentials(context.Background(), owner)
	if lerr != nil {
		t.Fatalf("ListCredentials: %v", lerr)
	}
	if len(items) != 0 {
		t.Fatalf("items = %v, want empty after revoke", items)
	}
}

func TestRevokeCredentialRejectsOtherUsersCredential(t *testing.T) {
	s := newTestService(t, testEpoch)
	cred, _, err := s.CreateCredential(context.Background(), uuid.New(), "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	if err := s.RevokeCredential(context.Background(), uuid.New(), cred.ID); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestRevokeCredentialRejectsMissingID(t *testing.T) {
	s := newTestService(t, testEpoch)
	if err := s.RevokeCredential(context.Background(), uuid.New(), uuid.New()); err == nil || err.Code != CodeNotFound {
		t.Fatalf("err = %v, want CodeNotFound", err)
	}
}

func TestLookupForAuthFindsCredential(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner := uuid.New()
	cred, secret, err := s.CreateCredential(context.Background(), owner, "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	id, userID, gotSecret, found, lerr := s.LookupForAuth(context.Background(), cred.AccessKeyID)
	if lerr != nil {
		t.Fatalf("LookupForAuth: %v", lerr)
	}
	if !found {
		t.Fatalf("found = false, want true")
	}
	if id != cred.ID || userID != owner || gotSecret != secret {
		t.Fatalf("LookupForAuth = (%s, %s, %q), want (%s, %s, %q)", id, userID, gotSecret, cred.ID, owner, secret)
	}
}

func TestLookupForAuthMissingReturnsNotFoundWithoutError(t *testing.T) {
	s := newTestService(t, testEpoch)
	_, _, _, found, err := s.LookupForAuth(context.Background(), "AKZVNOSUCHKEY0000")
	if err != nil {
		t.Fatalf("LookupForAuth: %v", err)
	}
	if found {
		t.Fatalf("found = true, want false for an unknown access key id")
	}
}

func TestTouchLastUsedUpdatesTimestamp(t *testing.T) {
	s := newTestService(t, testEpoch)
	owner := uuid.New()
	cred, _, err := s.CreateCredential(context.Background(), owner, "")
	if err != nil {
		t.Fatalf("CreateCredential: %v", err)
	}
	later := testEpoch.Add(30 * time.Minute)
	s.Now = func() time.Time { return later }
	if err := s.TouchLastUsed(context.Background(), cred.ID); err != nil {
		t.Fatalf("TouchLastUsed: %v", err)
	}
	items, lerr := s.ListCredentials(context.Background(), owner)
	if lerr != nil {
		t.Fatalf("ListCredentials: %v", lerr)
	}
	if len(items) != 1 || items[0].LastUsedAt == nil || !items[0].LastUsedAt.Equal(later) {
		t.Fatalf("items = %+v, want LastUsedAt = %v", items, later)
	}
}
