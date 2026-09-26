// 本文件实现切片 53 的准备检查与原生浏览器 ZIP 下载，两阶段共用一个接口。
package httpapi

import (
	"archive/zip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/files"
	"zonevault/internal/zonewrite"
)

const maxArchiveRequestBytes = 1 << 20

type archiveRequest struct {
	Phase    string      `json:"phase"`
	ParentID *uuid.UUID  `json:"parentId"`
	IDs      []uuid.UUID `json:"ids"`
	Snapshot string      `json:"snapshot,omitempty"`
}

type archiveItem struct {
	ID   uuid.UUID      `json:"id"`
	Name string         `json:"name"`
	Type files.NodeType `json:"type"`
}

type archivePrepared struct {
	ArchiveName string        `json:"archiveName"`
	Snapshot    string        `json:"snapshot"`
	Items       []archiveItem `json:"items"`
}

func (s *Server) handleArchiveFiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	userID, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	req, ok := parseArchiveRequest(w, r)
	if !ok {
		return
	}
	manifest, ferr := s.Files.BuildArchive(r.Context(), userID, req.ParentID, req.IDs)
	if ferr != nil {
		writeArchiveError(w, ferr)
		return
	}
	if req.Phase == "download" && req.Snapshot != manifest.Snapshot {
		writeArchiveError(w, &files.Error{Code: files.CodeArchiveSelectionChanged})
		return
	}
	// 在写任何 ZIP 字节前检查全体内容；此处的位置不能复用到稍后的读取，
	// 因为检查结束后 GC 仍可能迁移内容。每个文件读取前会在保护内重新定位。
	for _, entry := range manifest.Entries {
		if entry.Node.Type == files.TypeFolder {
			continue
		}
		if ferr := s.checkArchiveContent(r.Context(), entry.Node); ferr != nil {
			writeArchiveError(w, ferr)
			return
		}
	}
	if req.Phase == "prepare" {
		prepared := archivePrepared{ArchiveName: manifest.Name, Snapshot: manifest.Snapshot}
		for _, item := range manifest.Items {
			prepared.Items = append(prepared.Items, archiveItem{ID: item.ID, Name: item.Name, Type: item.Type})
		}
		writeJSON(w, http.StatusOK, prepared)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="download.zip"; filename*=UTF-8''%s`, url.PathEscape(manifest.Name)))
	w.WriteHeader(http.StatusOK)
	// 先让浏览器收到附件响应头。此后任何错误都只能中断流，不能回写 JSON，
	// 更不能 defer ZIP.Close 生成看似成功的残缺包。
	if err := http.NewResponseController(w).Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
	zw := zip.NewWriter(w)
	for _, entry := range manifest.Entries {
		if err := s.writeArchiveEntry(r.Context(), zw, entry); err != nil {
			if r.Context().Err() == nil {
				log.Printf("httpapi: archive entry %s failed: %v", entry.Node.ID, err)
			}
			panic(http.ErrAbortHandler)
		}
	}
	if r.Context().Err() != nil {
		panic(http.ErrAbortHandler)
	}
	if err := zw.Close(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func parseArchiveRequest(w http.ResponseWriter, r *http.Request) (archiveRequest, bool) {
	var req archiveRequest
	invalid := func() (archiveRequest, bool) {
		writeError(w, http.StatusBadRequest, files.CodeInvalidRequest, "无法发起打包下载，请刷新列表后重新选择", time.Time{})
		return archiveRequest{}, false
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/x-www-form-urlencoded" {
		return invalid()
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxArchiveRequestBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "ARCHIVE_REQUEST_TOO_LARGE", "所选项目过多，请减少选择后重新下载", time.Time{})
			return archiveRequest{}, false
		}
		return invalid()
	}
	form, err := url.ParseQuery(string(body))
	if err != nil || len(form) != 1 || len(form["payload"]) != 1 {
		return invalid()
	}
	dec := json.NewDecoder(strings.NewReader(form.Get("payload")))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.Decode(new(any)) != io.EOF {
		return invalid()
	}
	switch req.Phase {
	case "prepare":
		if req.Snapshot != "" {
			return invalid()
		}
	case "download":
		if _, err := hex.DecodeString(req.Snapshot); len(req.Snapshot) != 64 || err != nil {
			return invalid()
		}
	default:
		return invalid()
	}
	return req, true
}

func writeArchiveError(w http.ResponseWriter, ferr *files.Error) {
	switch ferr.Code {
	case files.CodeArchiveSelectionChanged:
		writeError(w, http.StatusConflict, ferr.Code, "所选项目已发生变化，请刷新列表后重新选择", time.Time{})
	case files.CodeUnsafeArchivePath:
		writeError(w, http.StatusBadRequest, ferr.Code, "所选内容包含不能安全打包的名称，请修改名称后重新下载", time.Time{})
	case codeContentUnavailable:
		writeError(w, http.StatusServiceUnavailable, ferr.Code, "内容所在的存储设备当前不可用，请稍后重试", time.Time{})
	default:
		status, message := mapFilesError(ferr)
		writeError(w, status, ferr.Code, message, time.Time{})
	}
}

func (s *Server) archiveLocation(ctx context.Context, node files.Node) (zonewrite.ContentLocation, *files.Error) {
	loc, found, available, err := s.ZoneWrite.ResolveContent(ctx, *node.ContentID)
	if err != nil {
		return loc, &files.Error{Code: files.CodeInternal, Err: err}
	}
	if !found {
		return loc, &files.Error{Code: files.CodeInternal, Err: fmt.Errorf("内容 %s 不存在", node.ContentID)}
	}
	if !available {
		return loc, &files.Error{Code: codeContentUnavailable}
	}
	// 每段先对剩余量做比较，避免直接累加无效账本导致无符号溢出。
	remaining := uint64(node.SizeBytes)
	for _, seg := range loc.Segments {
		if seg.Length > remaining || seg.Offset > math.MaxInt64 || seg.Length > math.MaxInt64-seg.Offset {
			return loc, &files.Error{Code: files.CodeInternal, Err: errors.New("分段长度超出文件大小")}
		}
		remaining -= seg.Length
	}
	if remaining != 0 || loc.TotalLength != uint64(node.SizeBytes) {
		return loc, &files.Error{Code: files.CodeInternal, Err: errors.New("分段长度与文件大小不一致")}
	}
	return loc, nil
}

func (s *Server) checkArchiveContent(ctx context.Context, node files.Node) *files.Error {
	release, err := s.ZoneWrite.AcquireContentRead(ctx)
	if err != nil {
		return &files.Error{Code: files.CodeInternal, Err: err}
	}
	defer release()
	_, ferr := s.archiveLocation(ctx, node)
	return ferr
}

func (s *Server) writeArchiveEntry(ctx context.Context, zw *zip.Writer, entry files.ArchiveEntry) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	header := &zip.FileHeader{Name: entry.Path, Method: zip.Store, Modified: entry.Node.ModifiedAt}
	if entry.Node.Type == files.TypeFolder {
		header.SetMode(os.ModeDir | 0o755)
		_, err := zw.CreateHeader(header)
		return err
	}
	header.SetMode(0o644)
	release, err := s.ZoneWrite.AcquireContentRead(ctx)
	if err != nil {
		return err
	}
	defer release()
	loc, ferr := s.archiveLocation(ctx, entry.Node)
	if ferr != nil {
		return ferr
	}
	dst, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	return zonewrite.WriteContentContext(ctx, dst, loc)
}
