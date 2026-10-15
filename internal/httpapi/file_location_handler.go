package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"zonevault/internal/files"
)

// parseSearchInt 把非法及溢出参数交由服务层按缺省值处理。
func parseSearchInt(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

func toBreadcrumbs(nodes []files.Node) []folderRefResponse {
	out := make([]folderRefResponse, len(nodes))
	for i, n := range nodes {
		out[i] = folderRefResponse{ID: n.ID, Name: n.Name, ParentID: n.ParentID}
	}
	return out
}

type fileLocationResponse struct {
	Target      globalSearchResultResponse `json:"target"`
	Folder      *folderRefResponse         `json:"folder"`
	Breadcrumbs []folderRefResponse        `json:"breadcrumbs"`
}

// handleFileLocation 与列表共用认证和错误边界，不暴露其他账号目标的存在性。
func (s *Server) handleFileLocation(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.requireAuthenticated(w, r)
	if !ok {
		return
	}
	id, ok := parseFilePathID(w, r)
	if !ok {
		return
	}
	location, err := s.Files.ResolveLocation(r.Context(), owner, id)
	if err != nil {
		status, message := mapFilesError(err)
		writeError(w, status, err.Code, message, time.Time{})
		return
	}
	n := location.Target.Node
	out := fileLocationResponse{Target: globalSearchResultResponse{ID: n.ID, Name: n.Name, Type: string(n.Type), ParentID: n.ParentID, Path: location.Target.Path}, Breadcrumbs: toBreadcrumbs(location.Breadcrumbs)}
	if n := location.Folder; n != nil {
		out.Folder = &folderRefResponse{ID: n.ID, Name: n.Name, ParentID: n.ParentID}
	}
	writeJSON(w, http.StatusOK, out)
}
