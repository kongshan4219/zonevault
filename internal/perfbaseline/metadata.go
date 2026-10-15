package perfbaseline

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"
)

type seedNode struct{ ID, Parent, Name, Type string }
type dataset struct {
	Root    string
	Nodes   []seedNode
	Files   []seedNode
	Parents []string
	Content string
}

func (f *fixture) seed(ctx context.Context, count int, layout string, pool object) (dataset, error) {
	var d dataset
	if e := f.stop(); e != nil {
		return d, e
	}
	db, e := f.offlineDB()
	if e != nil {
		return d, e
	}
	defer db.Close()
	var content uuid.UUID
	poolID := uuid.MustParse(pool.ID)
	if e = db.QueryRowContext(ctx, "SELECT content_id FROM files WHERE id=?", poolID[:]).Scan(&content); e != nil {
		return d, e
	}
	d.Content = content.String()
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return d, e
	}
	defer tx.Rollback()
	stmt, e := tx.PrepareContext(ctx, "INSERT INTO files (id,owner_id,parent_id,name,type,size_bytes,content_id,created_at,modified_at) VALUES(?,?,?,?,?,?,?,?,?)")
	if e != nil {
		return d, e
	}
	defer stmt.Close()
	owner := uuid.MustParse(f.owner)
	now := time.Now().UTC().UnixMilli()
	add := func(parent, name, typ string) (string, error) {
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("zvperf/"+parent+"/"+name))
		p := uuid.Nil
		if parent != "" {
			p = uuid.MustParse(parent)
		}
		var c any
		var size int64
		if typ == "file" {
			c = content[:]
			size = pool.Size
		}
		_, e := stmt.ExecContext(ctx, id[:], owner[:], p[:], name, typ, size, c, now, now-int64(len(d.Nodes)%1000)*1000)
		n := seedNode{id.String(), parent, name, typ}
		d.Nodes = append(d.Nodes, n)
		if typ == "file" {
			d.Files = append(d.Files, n)
		} else {
			d.Parents = append(d.Parents, n.ID)
		}
		return id.String(), e
	}
	d.Root, e = add("", "dataset", "folder")
	if e != nil {
		return d, e
	}
	parents := []string{d.Root}
	if layout != "flat" {
		depth := 4
		if layout == "deep8" {
			depth = 8
		}
		if layout == "deep32" {
			depth = 32
		}
		parents = nil
		for b := 0; b < (count+999)/1000; b++ {
			p := d.Root
			for j := 1; j < depth; j++ {
				p, e = add(p, fmt.Sprintf("branch-%03d-depth-%02d", b, j), "folder")
				if e != nil {
					return d, e
				}
			}
			parents = append(parents, p)
		}
	}
	for i := 0; i < count; i++ {
		p := parents[(i/1000)%len(parents)]
		if _, e = add(p, fmt.Sprintf("item-%06d", i), "file"); e != nil {
			return d, e
		}
	}
	if e = tx.Commit(); e != nil {
		return d, e
	}
	if e = db.Close(); e != nil {
		return d, e
	}
	if e = writeJSON(filepath.Join(f.dir, "dataset.json"), d); e != nil {
		return d, e
	}
	return d, f.start(ctx)
}
func (f *fixture) verifyDataset(ctx context.Context, d dataset) error {
	byParent := map[string]map[string]seedNode{}
	for _, n := range d.Nodes {
		if n.Parent == "" {
			continue
		}
		if byParent[n.Parent] == nil {
			byParent[n.Parent] = map[string]seedNode{}
		}
		byParent[n.Parent][n.Name] = n
	}
	for p, want := range byParent {
		got, e := f.clients[1].list(ctx, p)
		if e != nil {
			return e
		}
		if len(got) != len(want) {
			return fmt.Errorf("dataset pagination count: %d != %d", len(got), len(want))
		}
		seen := map[string]bool{}
		for _, n := range got {
			w, ok := want[n.Name]
			if !ok || w.ID != n.ID || w.Type != n.Type || seen[n.ID] {
				return fmt.Errorf("dataset pagination identity mismatch")
			}
			seen[n.ID] = true
		}
	}
	var search struct {
		Items []node
		Total int
	}
	if e := f.clients[1].json(ctx, "GET", "/api/v1/files/search?q=item-&pageSize=200", nil, 200, &search); e != nil {
		return e
	}
	if search.Total != len(d.Files) {
		return fmt.Errorf("search count %d != %d", search.Total, len(d.Files))
	}
	expected := map[string]seedNode{}
	for _, n := range d.Nodes {
		expected[n.ID] = n
	}
	seenSearch := map[string]bool{}
	for page := 1; ; page++ {
		if page > 1 {
			if e := f.clients[1].json(ctx, "GET", "/api/v1/files/search?q=item-&pageSize=200&page="+strconv.Itoa(page), nil, 200, &search); e != nil {
				return e
			}
		}
		if len(search.Items) == 0 && len(seenSearch) < len(d.Files) {
			return fmt.Errorf("search pagination made no progress")
		}
		for _, n := range search.Items {
			want, ok := expected[n.ID]
			if !ok || want.Type != "file" || seenSearch[n.ID] || n.Name != want.Name || n.Type != "file" || n.ParentID == nil || *n.ParentID != want.Parent {
				return fmt.Errorf("search identity/parent mismatch")
			}
			path := want.Name
			for p := want.Parent; p != ""; p = expected[p].Parent {
				path = expected[p].Name + "/" + path
			}
			if n.Path != filepath.Dir("/"+path) {
				return fmt.Errorf("search path mismatch: %s", n.Path)
			}
			seenSearch[n.ID] = true
		}
		if len(seenSearch) == len(d.Files) {
			break
		}
	}
	if e := f.clients[2].json(ctx, "GET", "/api/v1/files/search?q=item-&pageSize=200", nil, 200, &search); e != nil {
		return e
	}
	if search.Total != 0 {
		return fmt.Errorf("cross-account metadata leak")
	}
	db, e := f.readDB()
	if e != nil {
		return e
	}
	defer db.Close()
	var n int
	owner := uuid.MustParse(f.owner)
	content := uuid.MustParse(d.Content)
	if e = db.QueryRowContext(ctx, "SELECT count(*) FROM files WHERE owner_id=? AND name LIKE 'item-%' AND content_id=?", owner[:], content[:]).Scan(&n); e != nil {
		return e
	}
	if n != len(d.Files) {
		return fmt.Errorf("seed content references mismatch")
	}
	return writeJSON(filepath.Join(f.dir, "dataset-integrity.json"), map[string]any{"nodes": len(d.Nodes), "fileReferences": n, "pagination": "all expected names, IDs and types matched", "searchTotal": n, "crossAccountMatches": 0, "contentPoolReadBack": true})
}
func (f *fixture) metadataScenario(ctx context.Context, s scenario, result map[string]any) error {
	pool := objectsFor("metadata-pool", 4096, 1, false)
	if e := f.prepare(ctx, pool, f.clients[1]); e != nil {
		return e
	}
	if e := f.verify(ctx, pool, f.clients[1]); e != nil {
		return e
	}
	sentinel := objectsFor("sentinel", 4096, 32, false)
	if e := f.prepare(ctx, sentinel, f.clients[2]); e != nil {
		return e
	}
	if e := f.verify(ctx, sentinel, f.clients[2]); e != nil {
		return e
	}
	d, e := f.seed(ctx, s.Files, s.Layout, pool[0])
	if e != nil {
		return e
	}
	if e = f.verifyDataset(ctx, d); e != nil {
		return e
	}
	parent := d.Files[len(d.Files)/2].Parent
	pages := 1
	if s.Layout == "flat" {
		pages = (s.Files + 49) / 50
	} else {
		pages = 20
	}
	match := map[int]string{1000: "item-00000", 10000: "item-0000", 100000: "item-000"}[s.Files]
	paths := []string{"/api/v1/files?parentId=" + url.QueryEscape(parent) + "&pageSize=50&page=1", "/api/v1/files?parentId=" + parent + "&pageSize=50&page=" + strconv.Itoa(max(1, pages/2)), "/api/v1/files?parentId=" + parent + "&pageSize=50&page=" + strconv.Itoa(pages), "/api/v1/files?parentId=" + parent + "&pageSize=200&page=1", "/api/v1/files/search?q=definitely-absent&pageSize=50", "/api/v1/files/search?q=" + match + "&pageSize=50", "/api/v1/files/search?q=item-&pageSize=50", "/api/v1/files/" + d.Files[len(d.Files)-1].ID + "/location"}
	ops := []string{"list-first", "list-middle", "list-last", "list-boundary-200", "search-zero", "search-one-percent", "search-many", "location"}
	base := "/api/v1/files?parentId=" + parent + "&pageSize=50"
	paths = append(paths, base+"&sortBy=size&sortDir=desc", base+"&sortBy=modified&sortDir=desc", base+"&type=file&search=item-", base+"&type=folder")
	ops = append(ops, "sort-size", "sort-modified", "filter-file-search", "filter-folder")
	order := []int{1, 4, 16}
	rotation := (max(1, f.opt.trial) - 1) % 3
	order = append(order[rotation:], order[:rotation]...)
	for _, concurrency := range order {
		for _, phase := range []string{"warmup", "measure"} {
			duration := 30 * time.Second
			if phase == "measure" {
				duration = 120 * time.Second
			}
			start := time.Now()
			e = parallel(ctx, concurrency, 1<<30, func(i int) error {
				if time.Since(start) >= duration {
					return errWindowDone
				}
				return f.clients[1].metadata(ctx, paths[i%len(paths)], fmt.Sprintf("%s-c%d", ops[i%len(ops)], concurrency), phase, 0)
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if e != nil && !onlyWindowDone(e) {
				return e
			}
		}
	}
	result["metadataFiles"] = s.Files
	return f.verifyDataset(ctx, d)
}

// 窗口结束使用专门哨兵，执行器收到后立即结束当前工作协程。
var errWindowDone = fmt.Errorf("measurement window complete")

func onlyWindowDone(e error) bool {
	if e == nil || e == errWindowDone {
		return true
	}
	if j, ok := e.(interface{ Unwrap() []error }); ok {
		for _, x := range j.Unwrap() {
			if !onlyWindowDone(x) {
				return false
			}
		}
		return true
	}
	return false
}
