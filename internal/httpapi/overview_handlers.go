// 本文件实现 docs/slices/11-admin-dashboard.md §4 的一个后台看板聚合接口:
// GET /api/v1/admin/overview。和用户管理/设备管理接口一样要求 requireAdmin,
// 但这里不新增领域服务,只是把已经注入 Server 的五个服务(Devices/Auth/
// Files/ZoneWrite/UploadCache)已有的读方法拼到一次响应里,每次请求都重新
// 计算、不缓存,和 GET /admin/devices 同一个"实时值,不落库"的路数。
package httpapi

import (
	"net/http"
	"time"

	"zonevault/internal/auth"
	"zonevault/internal/storage"
)

type overviewDevicesResponse struct {
	Total    int `json:"total"`
	OK       int `json:"ok"`
	Abnormal int `json:"abnormal"`
}

type overviewUsersResponse struct {
	Total    int `json:"total"`
	Active   int `json:"active"`
	Disabled int `json:"disabled"`
	Locked   int `json:"locked"`
}

// docs/slices/16-defer-file-commit.md §1 决策 3:文件表不再有 pending 中间
// 态,去掉 committed/pending 拆分,只留总数——"还有多少在途"由旁边独立的
// uploadQueue 卡片承担。
type overviewFilesResponse struct {
	Total int `json:"total"`
}

type overviewStorageResponse struct {
	LogicalBytes  uint64 `json:"logicalBytes"`
	PhysicalBytes uint64 `json:"physicalBytes"`
}

type overviewUploadQueueResponse struct {
	TaskCount    int    `json:"taskCount"`
	PendingBytes uint64 `json:"pendingBytes"`
}

// docs/slices/23-recycle-bin.md §4:回收站占用单独展示,不计入上面的
// files/storage(那两个口径已经改成"只算存活文件",见 Files.Stats)。
type overviewTrashResponse struct {
	ItemCount int    `json:"itemCount"`
	Bytes     uint64 `json:"bytes"`
}

type overviewResponse struct {
	Devices     overviewDevicesResponse     `json:"devices"`
	Users       overviewUsersResponse       `json:"users"`
	Files       overviewFilesResponse       `json:"files"`
	Storage     overviewStorageResponse     `json:"storage"`
	UploadQueue overviewUploadQueueResponse `json:"uploadQueue"`
	Trash       overviewTrashResponse       `json:"trash"`
}

// handleAdminOverview 实现 §4 GET .../admin/overview。
func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	ctx := r.Context()

	deviceItems, devErr := s.Devices.ListDevices(ctx)
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	devicesResp := overviewDevicesResponse{Total: len(deviceItems)}
	for _, d := range deviceItems {
		if d.Status == storage.StatusOK {
			devicesResp.OK++
		}
	}
	devicesResp.Abnormal = devicesResp.Total - devicesResp.OK

	// 看板统计口径不按查看者身份收紧(docs/slices/15-admin-list-scope.md §1
	// 决策 2),显式传 ViewerIsSuperAdmin: true 保持"系统全量统计"。
	activeResult, adminErr := s.Auth.ListUsers(ctx, auth.ListUsersParams{Status: "active", PageSize: 1, ViewerIsSuperAdmin: true})
	if adminErr != nil {
		respStatus, message := mapAdminError(adminErr)
		writeError(w, respStatus, adminErr.Code, message, time.Time{})
		return
	}
	disabledResult, adminErr := s.Auth.ListUsers(ctx, auth.ListUsersParams{Status: "disabled", PageSize: 1, ViewerIsSuperAdmin: true})
	if adminErr != nil {
		respStatus, message := mapAdminError(adminErr)
		writeError(w, respStatus, adminErr.Code, message, time.Time{})
		return
	}
	lockedResult, adminErr := s.Auth.ListUsers(ctx, auth.ListUsersParams{Status: "locked", PageSize: 1, ViewerIsSuperAdmin: true})
	if adminErr != nil {
		respStatus, message := mapAdminError(adminErr)
		writeError(w, respStatus, adminErr.Code, message, time.Time{})
		return
	}
	usersResp := overviewUsersResponse{
		Active:   activeResult.Total,
		Disabled: disabledResult.Total,
		Locked:   lockedResult.Total,
	}
	usersResp.Total = usersResp.Active + usersResp.Disabled + usersResp.Locked

	fileStats := s.Files.Stats(ctx)
	filesResp := overviewFilesResponse{Total: fileStats.Total}
	trashStats := s.Files.TrashStats(ctx)

	// 内容行数(去重后有多少份不同内容)不直接展示,这里只用它的 PhysicalBytes。
	_, physicalBytes, err := s.ZoneWrite.ContentStats(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, auth.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}

	taskCount, pendingBytes, err := s.UploadCache.QueueStats(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, auth.CodeInternal, "服务器内部错误，请稍后重试", time.Time{})
		return
	}

	writeJSON(w, http.StatusOK, overviewResponse{
		Devices: devicesResp,
		Users:   usersResp,
		Files:   filesResp,
		Storage: overviewStorageResponse{
			LogicalBytes:  fileStats.LogicalBytes,
			PhysicalBytes: physicalBytes,
		},
		UploadQueue: overviewUploadQueueResponse{
			TaskCount:    taskCount,
			PendingBytes: pendingBytes,
		},
		Trash: overviewTrashResponse{
			ItemCount: trashStats.Total,
			Bytes:     trashStats.LogicalBytes,
		},
	})
}
