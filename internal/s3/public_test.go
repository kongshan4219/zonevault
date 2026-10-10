package s3

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPublicReadDefaultsInSQLiteBaseline(t *testing.T) {
	s := newTestService(t, time.Now())
	owner := uuid.New()
	root := mustFolder(t, s.Files, owner, nil, "图片")
	b, err := s.CreateBucket(context.Background(), owner, "images", root.ID)
	if err != nil || b.PublicRead {
		t.Fatalf("default public read: %+v %v", b, err)
	}
	var enabled bool
	if err := s.DB.QueryRowContext(context.Background(), fmt.Sprintf("SELECT public_read FROM `%s` WHERE id = ?", s.BucketsTable), b.ID[:]).Scan(&enabled); err != nil || enabled {
		t.Fatalf("persisted public read: %v %v", enabled, err)
	}
}

func TestPublicReadPersistenceOwnershipAndConcurrency(t *testing.T) {
	s := newTestService(t, time.Now())
	ctx := context.Background()
	owner := uuid.New()
	root := mustFolder(t, s.Files, owner, nil, "图片")
	b, err := s.CreateBucket(ctx, owner, "images", root.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.PublicRead {
		t.Fatal("新桶不应公开")
	}
	for _, enabled := range []bool{false, true, true, false, false, true} {
		if err := s.SetPublicRead(ctx, owner, b.ID, enabled); err != nil {
			t.Fatal(err)
		}
		fresh := *s
		got, found, err := fresh.GetBucketByName(ctx, b.Name)
		if err != nil || !found || got.PublicRead != enabled {
			t.Fatalf("持久状态: %+v %v", got, err)
		}
	}
	for _, id := range []uuid.UUID{b.ID, uuid.New()} {
		if err := s.SetPublicRead(ctx, uuid.New(), id, false); err == nil || err.Code != CodeNotFound {
			t.Fatalf("越权或缺失桶: %v", err)
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(enabled bool) {
			defer wg.Done()
			if err := s.SetPublicRead(ctx, owner, b.ID, enabled); err != nil {
				t.Error(err)
			}
		}(i%2 == 0)
	}
	wg.Wait()
	if err := s.SetPublicRead(ctx, owner, b.ID, false); err != nil {
		t.Fatal(err)
	}
	items, listErr := s.ListBuckets(ctx, owner)
	if listErr != nil || len(items) != 1 || items[0].PublicRead {
		t.Fatalf("列表状态: %+v %v", items, listErr)
	}
	// 更新与解绑并发；无论谁先获取锁，最终都不能复活已解绑的桶。
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := s.SetPublicRead(ctx, owner, b.ID, true); err != nil && err.Code != CodeNotFound {
			t.Error(err)
		}
	}()
	if err := s.DeleteBucket(ctx, owner, b.ID); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := s.SetPublicRead(ctx, owner, b.ID, true); err == nil || err.Code != CodeNotFound {
		t.Fatalf("已解绑更新: %v", err)
	}
	rebound, err := s.CreateBucket(ctx, owner, b.Name, root.ID)
	if err != nil || rebound.PublicRead {
		t.Fatalf("重新绑定: %+v %v", rebound, err)
	}
}
