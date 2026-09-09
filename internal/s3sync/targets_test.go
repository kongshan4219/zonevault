package s3sync

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// newCRUDTestEnv 是比 newSyncTestEnv 更轻量的 fixture:CRUD 不碰内容/设备,
// 只需要 files/s3/s3sync 三个服务和一个已绑定的桶。
func newCRUDTestEnv(t *testing.T) (svc *Service, ownerID, bucketID uuid.UUID) {
	t.Helper()
	local := newStack(t, testEpoch)
	applyMigration(t, testDB(t), "s3_sync_targets", "s3_sync_targets", local.prefix)
	applyMigration(t, testDB(t), "s3_sync_targets_add_region", "s3_sync_targets", local.prefix)
	applyMigration(t, testDB(t), "s3_sync_baseline_entries", "s3_sync_baseline_entries", local.prefix)
	svc = &Service{
		DB: testDB(t), Files: local.files, UploadCache: local.uploadCache, ZoneWrite: local.zoneWrite, S3: local.s3,
		TargetsTable: local.prefix + "s3_sync_targets", BaselineTable: local.prefix + "s3_sync_baseline_entries",
		Now: func() time.Time { return testEpoch },
	}
	ownerID = uuid.New()
	folder, ferr := local.files.CreateFolder(context.Background(), ownerID, nil, "备份")
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	b, serr := local.s3.CreateBucket(context.Background(), ownerID, "backup-nas", folder.ID)
	if serr != nil {
		t.Fatalf("CreateBucket: %v", serr)
	}
	return svc, ownerID, b.ID
}

func validCreateInput(bucketID uuid.UUID) CreateTargetInput {
	return CreateTargetInput{
		BucketID: bucketID, Endpoint: "https://s3.example.com", RemoteBucket: "remote-bucket",
		AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret1234",
	}
}

func TestCreateTargetValidation(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)

	cases := []struct {
		name string
		in   CreateTargetInput
		want string
	}{
		{"missing bucketId", CreateTargetInput{Endpoint: "https://x", RemoteBucket: "b", AccessKeyID: "a", SecretAccessKey: "s"}, CodeInvalidRequest},
		{"bad endpoint scheme", CreateTargetInput{BucketID: bucketID, Endpoint: "ftp://x", RemoteBucket: "b", AccessKeyID: "a", SecretAccessKey: "s"}, CodeInvalidRequest},
		{"empty remoteBucket", CreateTargetInput{BucketID: bucketID, Endpoint: "https://x", RemoteBucket: "", AccessKeyID: "a", SecretAccessKey: "s"}, CodeInvalidRequest},
		{"remoteBucket too long", CreateTargetInput{BucketID: bucketID, Endpoint: "https://x", RemoteBucket: string(make([]byte, 64)), AccessKeyID: "a", SecretAccessKey: "s"}, CodeInvalidRequest},
		{"empty accessKeyId", CreateTargetInput{BucketID: bucketID, Endpoint: "https://x", RemoteBucket: "b", AccessKeyID: "", SecretAccessKey: "s"}, CodeInvalidRequest},
		{"empty secret", CreateTargetInput{BucketID: bucketID, Endpoint: "https://x", RemoteBucket: "b", AccessKeyID: "a", SecretAccessKey: ""}, CodeInvalidRequest},
		{"bucket not owned", CreateTargetInput{BucketID: uuid.New(), Endpoint: "https://x", RemoteBucket: "b", AccessKeyID: "a", SecretAccessKey: "s"}, CodeBucketNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ferr := svc.Create(context.Background(), ownerID, tc.in)
			if ferr == nil || ferr.Code != tc.want {
				t.Fatalf("Create(%s) error = %v, want code %s", tc.name, ferr, tc.want)
			}
		})
	}
}

func TestCreateTargetSucceedsAndBucketAlreadyHasTarget(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)

	created, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}
	if created.ID == uuid.Nil || created.SecretAccessKey != "secret1234" {
		t.Fatalf("created = %+v, want populated id/secret", created)
	}
	if created.LastSyncAt != nil || created.LastSyncFailed {
		t.Fatalf("created = %+v, want never-synced defaults", created)
	}

	_, ferr = svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr == nil || ferr.Code != CodeBucketAlreadyHasTarget {
		t.Fatalf("second Create error = %v, want %s", ferr, CodeBucketAlreadyHasTarget)
	}
}

func TestListTargetsIncludesBucketName(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)
	if _, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID)); ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	items, ferr := svc.List(context.Background(), ownerID)
	if ferr != nil {
		t.Fatalf("List: %v", ferr)
	}
	if len(items) != 1 || items[0].BucketName != "backup-nas" {
		t.Fatalf("items = %+v, want one target with bucketName=backup-nas", items)
	}

	otherItems, ferr := svc.List(context.Background(), uuid.New())
	if ferr != nil {
		t.Fatalf("List(other owner): %v", ferr)
	}
	if len(otherItems) != 0 {
		t.Fatalf("items for other owner = %+v, want empty", otherItems)
	}
}

func TestUpdateTargetKeepsSecretWhenBlank(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)
	created, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	updated, ferr := svc.Update(context.Background(), ownerID, created.ID, UpdateTargetInput{
		Endpoint: "https://new.example.com", RemoteBucket: "new-bucket", AccessKeyID: "AKIDNEW", SecretAccessKey: "",
	})
	if ferr != nil {
		t.Fatalf("Update: %v", ferr)
	}
	if updated.SecretAccessKey != "secret1234" {
		t.Fatalf("SecretAccessKey = %q, want unchanged original", updated.SecretAccessKey)
	}
	if updated.Endpoint != "https://new.example.com" || updated.RemoteBucket != "new-bucket" || updated.AccessKeyID != "AKIDNEW" {
		t.Fatalf("updated = %+v, want the other three fields changed", updated)
	}

	updated2, ferr := svc.Update(context.Background(), ownerID, created.ID, UpdateTargetInput{
		Endpoint: "https://new.example.com", RemoteBucket: "new-bucket", AccessKeyID: "AKIDNEW", SecretAccessKey: "rotated",
	})
	if ferr != nil {
		t.Fatalf("Update with new secret: %v", ferr)
	}
	if updated2.SecretAccessKey != "rotated" {
		t.Fatalf("SecretAccessKey = %q, want rotated", updated2.SecretAccessKey)
	}
}

// TestCreateAndUpdateTargetRegion 覆盖 §3.3 用户已确认补上的 region 字段:
// 留空按 us-east-1 处理,显式传值原样存储(和 secretAccessKey 的"留空=
// 不修改"不是同一种语义,region 每次都按传入值覆盖,见 UpdateTargetInput
// 的文档注释)。
func TestCreateAndUpdateTargetRegion(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)

	in := validCreateInput(bucketID)
	created, ferr := svc.Create(context.Background(), ownerID, in)
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}
	if created.Region != "us-east-1" {
		t.Fatalf("created.Region = %q, want default us-east-1 when left blank", created.Region)
	}

	updated, ferr := svc.Update(context.Background(), ownerID, created.ID, UpdateTargetInput{
		Endpoint: in.Endpoint, RemoteBucket: in.RemoteBucket, Region: "ap-northeast-1", AccessKeyID: in.AccessKeyID, SecretAccessKey: "",
	})
	if ferr != nil {
		t.Fatalf("Update: %v", ferr)
	}
	if updated.Region != "ap-northeast-1" {
		t.Fatalf("updated.Region = %q, want ap-northeast-1", updated.Region)
	}

	// 再传空字符串,应该恢复成默认值(和 secretAccessKey 不同,不是"保留
	// 上一次的值")。
	updated2, ferr := svc.Update(context.Background(), ownerID, created.ID, UpdateTargetInput{
		Endpoint: in.Endpoint, RemoteBucket: in.RemoteBucket, Region: "", AccessKeyID: in.AccessKeyID, SecretAccessKey: "",
	})
	if ferr != nil {
		t.Fatalf("Update(blank region): %v", ferr)
	}
	if updated2.Region != "us-east-1" {
		t.Fatalf("updated2.Region = %q, want us-east-1 after blanking out", updated2.Region)
	}

	other, ferr := svc.Create(context.Background(), ownerID, CreateTargetInput{
		BucketID: bucketID2ForRegionTest(t, svc, ownerID), Endpoint: "https://s3.example.com", RemoteBucket: "remote-bucket-2",
		Region: "eu-central-1", AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret1234",
	})
	if ferr != nil {
		t.Fatalf("Create(explicit region): %v", ferr)
	}
	if other.Region != "eu-central-1" {
		t.Fatalf("other.Region = %q, want eu-central-1", other.Region)
	}
}

// bucketID2ForRegionTest 建第二个桶,供 TestCreateAndUpdateTargetRegion 验证
// "显式传入的 region 原样存储"这条路径不用复用第一个已经占用的桶。
func bucketID2ForRegionTest(t *testing.T, svc *Service, ownerID uuid.UUID) uuid.UUID {
	t.Helper()
	folder, ferr := svc.Files.CreateFolder(context.Background(), ownerID, nil, "备份2")
	if ferr != nil {
		t.Fatalf("CreateFolder: %v", ferr)
	}
	b, serr := svc.S3.CreateBucket(context.Background(), ownerID, "backup-nas-2", folder.ID)
	if serr != nil {
		t.Fatalf("CreateBucket: %v", serr)
	}
	return b.ID
}

func TestUpdateTargetNotOwnedReturnsNotFound(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)
	created, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}
	_, ferr = svc.Update(context.Background(), uuid.New(), created.ID, UpdateTargetInput{
		Endpoint: "https://x", RemoteBucket: "b", AccessKeyID: "a", SecretAccessKey: "s",
	})
	if ferr == nil || ferr.Code != CodeTargetNotFound {
		t.Fatalf("Update(wrong owner) error = %v, want %s", ferr, CodeTargetNotFound)
	}
}

func TestDeleteTargetRemovesBaselineRows(t *testing.T) {
	svc, ownerID, bucketID := newCRUDTestEnv(t)
	created, ferr := svc.Create(context.Background(), ownerID, validCreateInput(bucketID))
	if ferr != nil {
		t.Fatalf("Create: %v", ferr)
	}

	baselineID := uuid.New()
	if _, err := testDB(t).ExecContext(testCtx(t), "INSERT INTO `"+svc.BaselineTable+"` (id, target_id, object_key, local_md5, remote_etag, updated_at) VALUES (?, ?, ?, ?, ?, NOW(3))",
		baselineID[:], created.ID[:], "a.txt", "abc", "\"abc\""); err != nil {
		t.Fatalf("seed baseline row: %v", err)
	}

	if ferr := svc.Delete(context.Background(), ownerID, created.ID); ferr != nil {
		t.Fatalf("Delete: %v", ferr)
	}

	var count int
	if err := testDB(t).QueryRowContext(testCtx(t), "SELECT COUNT(*) FROM `"+svc.BaselineTable+"` WHERE target_id = ?", created.ID[:]).Scan(&count); err != nil {
		t.Fatalf("count baseline rows: %v", err)
	}
	if count != 0 {
		t.Fatalf("baseline row count = %d, want 0 after delete", count)
	}

	if ferr := svc.Delete(context.Background(), ownerID, created.ID); ferr == nil || ferr.Code != CodeTargetNotFound {
		t.Fatalf("second Delete error = %v, want %s", ferr, CodeTargetNotFound)
	}
}
