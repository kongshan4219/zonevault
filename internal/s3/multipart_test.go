package s3

import (
	"testing"

	"github.com/google/uuid"
)

func TestCreateAndGetMultipartUpload(t *testing.T) {
	svc := newTestService(t, testEpoch)
	userID, bucketID := uuid.New(), uuid.New()

	created, err := svc.CreateMultipartUpload(testCtx(t), userID, bucketID, "big/file.bin")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	if created.ID == uuid.Nil {
		t.Fatal("CreateMultipartUpload: ID is nil")
	}

	got, found, err := svc.GetMultipartUpload(testCtx(t), created.ID)
	if err != nil {
		t.Fatalf("GetMultipartUpload: %v", err)
	}
	if !found {
		t.Fatal("GetMultipartUpload: not found")
	}
	if got.UserID != userID || got.BucketID != bucketID || got.Key != "big/file.bin" {
		t.Errorf("got = %+v, want UserID=%s BucketID=%s Key=%q", got, userID, bucketID, "big/file.bin")
	}
}

func TestGetMultipartUploadUnknownIDNotFound(t *testing.T) {
	svc := newTestService(t, testEpoch)
	_, found, err := svc.GetMultipartUpload(testCtx(t), uuid.New())
	if err != nil {
		t.Fatalf("GetMultipartUpload: %v", err)
	}
	if found {
		t.Error("found = true, want false for an unknown UploadId")
	}
}

func TestPutPartAndGetPart(t *testing.T) {
	svc := newTestService(t, testEpoch)
	upload, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "key")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}

	if err := svc.PutPart(testCtx(t), upload.ID, 1, "5eb63bbbe01eeed093cb22bb8f5acdc3", 1024); err != nil {
		t.Fatalf("PutPart: %v", err)
	}

	part, found, err := svc.GetPart(testCtx(t), upload.ID, 1)
	if err != nil {
		t.Fatalf("GetPart: %v", err)
	}
	if !found {
		t.Fatal("GetPart: not found")
	}
	if part.MD5 != "5eb63bbbe01eeed093cb22bb8f5acdc3" || part.SizeBytes != 1024 {
		t.Errorf("part = %+v, want md5/size to match what was put", part)
	}
}

// TestPutPartOverwritesSamePartNumber 覆盖 docs/slices/
// 39-s3-multipart-upload.md §3.1:S3 允许在 Complete/Abort 之前重新上传
// 同一个分段号,覆盖而不是产生第二行。
func TestPutPartOverwritesSamePartNumber(t *testing.T) {
	svc := newTestService(t, testEpoch)
	upload, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "key")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	if err := svc.PutPart(testCtx(t), upload.ID, 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 100); err != nil {
		t.Fatalf("PutPart(1st): %v", err)
	}
	if err := svc.PutPart(testCtx(t), upload.ID, 1, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", 200); err != nil {
		t.Fatalf("PutPart(2nd): %v", err)
	}

	part, found, err := svc.GetPart(testCtx(t), upload.ID, 1)
	if err != nil {
		t.Fatalf("GetPart: %v", err)
	}
	if !found || part.MD5 != "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb" || part.SizeBytes != 200 {
		t.Errorf("part = %+v (found=%v), want the 2nd upload to have replaced the 1st", part, found)
	}

	parts, err := svc.ListParts(testCtx(t), upload.ID)
	if err != nil {
		t.Fatalf("ListParts: %v", err)
	}
	if len(parts) != 1 {
		t.Errorf("len(parts) = %d, want 1 (overwrite must not create a second row)", len(parts))
	}
}

func TestListPartsReturnsAllPartsOfOneUpload(t *testing.T) {
	svc := newTestService(t, testEpoch)
	upload, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "key")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	other, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "other-key")
	if err != nil {
		t.Fatalf("CreateMultipartUpload(other): %v", err)
	}
	for i := 1; i <= 3; i++ {
		if err := svc.PutPart(testCtx(t), upload.ID, i, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", uint64(i)); err != nil {
			t.Fatalf("PutPart(%d): %v", i, err)
		}
	}
	if err := svc.PutPart(testCtx(t), other.ID, 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1); err != nil {
		t.Fatalf("PutPart(other): %v", err)
	}

	parts, err := svc.ListParts(testCtx(t), upload.ID)
	if err != nil {
		t.Fatalf("ListParts: %v", err)
	}
	if len(parts) != 3 {
		t.Fatalf("len(parts) = %d, want 3 (must not include the other upload's part)", len(parts))
	}
}

func TestDeleteMultipartUploadRemovesUploadAndParts(t *testing.T) {
	svc := newTestService(t, testEpoch)
	upload, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "key")
	if err != nil {
		t.Fatalf("CreateMultipartUpload: %v", err)
	}
	if err := svc.PutPart(testCtx(t), upload.ID, 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1); err != nil {
		t.Fatalf("PutPart: %v", err)
	}

	if err := svc.DeleteMultipartUpload(testCtx(t), upload.ID); err != nil {
		t.Fatalf("DeleteMultipartUpload: %v", err)
	}

	if _, found, err := svc.GetMultipartUpload(testCtx(t), upload.ID); err != nil || found {
		t.Errorf("GetMultipartUpload after delete: found=%v err=%v, want not found", found, err)
	}
	if parts, err := svc.ListParts(testCtx(t), upload.ID); err != nil || len(parts) != 0 {
		t.Errorf("ListParts after delete: %v (err=%v), want empty", parts, err)
	}
}

// TestResetAllMultipartUploadsClearsEverything 覆盖 docs/slices/
// 39-s3-multipart-upload.md §3.3:重启清空全部会话,不区分是谁的。
func TestResetAllMultipartUploadsClearsEverything(t *testing.T) {
	svc := newTestService(t, testEpoch)
	u1, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "a")
	if err != nil {
		t.Fatalf("CreateMultipartUpload(1): %v", err)
	}
	u2, err := svc.CreateMultipartUpload(testCtx(t), uuid.New(), uuid.New(), "b")
	if err != nil {
		t.Fatalf("CreateMultipartUpload(2): %v", err)
	}
	if err := svc.PutPart(testCtx(t), u1.ID, 1, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 1); err != nil {
		t.Fatalf("PutPart: %v", err)
	}

	if err := svc.ResetAllMultipartUploads(testCtx(t)); err != nil {
		t.Fatalf("ResetAllMultipartUploads: %v", err)
	}

	for _, id := range []uuid.UUID{u1.ID, u2.ID} {
		if _, found, err := svc.GetMultipartUpload(testCtx(t), id); err != nil || found {
			t.Errorf("GetMultipartUpload(%s) after reset: found=%v err=%v, want not found", id, found, err)
		}
	}
	if parts, err := svc.ListParts(testCtx(t), u1.ID); err != nil || len(parts) != 0 {
		t.Errorf("ListParts(%s) after reset: %v (err=%v), want empty", u1.ID, parts, err)
	}
}
