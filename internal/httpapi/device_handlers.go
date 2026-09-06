// 本文件实现 docs/slices/06-device-discovery.md §4 的一组设备发现与登记
// 接口:/api/v1/admin/devices 及其子资源。和用户管理接口(admin_handlers.go)
// 一样要求 requireAdmin。
package httpapi

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/devices"
)

// parseDevicePathID 和 admin_handlers.go 的 parsePathID 是同一个思路,只是
// 找不到时映射的错误码换成设备资源自己的 DEVICE_NOT_FOUND。
func parseDevicePathID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, devices.CodeDeviceNotFound, "找不到指定的设备", time.Time{})
		return uuid.UUID{}, false
	}
	return id, true
}

type scanItemResponse struct {
	DevicePath    string `json:"devicePath"`
	Type          string `json:"type"`
	Model         string `json:"model"`
	CapacityBytes uint64 `json:"capacityBytes"`
	Registered    bool   `json:"registered"`
}

type scanDevicesResponse struct {
	Items []scanItemResponse `json:"items"`
}

// handleScanDevices 实现 §4 GET .../devices/scan:宽松扫描,永远 200,不存在
// 失败响应(§4 节明确写了"无其它失败响应")。
func (s *Server) handleScanDevices(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	items, devErr := s.Devices.ScanDevices(r.Context())
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	resp := make([]scanItemResponse, len(items))
	for i, it := range items {
		resp[i] = scanItemResponse{
			DevicePath:    it.DevicePath,
			Type:          string(it.Type),
			Model:         it.Model,
			CapacityBytes: it.CapacityBytes,
			Registered:    it.Registered,
		}
	}
	writeJSON(w, http.StatusOK, scanDevicesResponse{Items: resp})
}

type probeDeviceResponse struct {
	DevicePath       string  `json:"devicePath"`
	Type             string  `json:"type"`
	DeviceID         string  `json:"deviceId"`
	Serial           string  `json:"serial"`
	Model            string  `json:"model"`
	Vendor           string  `json:"vendor"`
	CapacityBytes    uint64  `json:"capacityBytes"`
	ZoneSizeBytes    uint64  `json:"zoneSizeBytes"`
	NrZones          uint32  `json:"nrZones"`
	MaxOpenZones     uint32  `json:"maxOpenZones"`
	LogicalBlockSize uint32  `json:"logicalBlockSize"`
	MountPoint       *string `json:"mountPoint"`
	Registered       bool    `json:"registered"`
}

// handleProbeDevice 实现 §4 GET .../devices/probe:严格探测单个路径。
func (s *Server) handleProbeDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	devicePath := r.URL.Query().Get("devicePath")
	result, devErr := s.Devices.ProbeDevice(r.Context(), devicePath)
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, probeDeviceResponse{
		DevicePath:       result.DevicePath,
		Type:             string(result.Type),
		DeviceID:         result.DeviceID,
		Serial:           result.Serial,
		Model:            result.Model,
		Vendor:           result.Vendor,
		CapacityBytes:    result.CapacityBytes,
		ZoneSizeBytes:    result.ZoneSizeBytes,
		NrZones:          result.NrZones,
		MaxOpenZones:     result.MaxOpenZones,
		LogicalBlockSize: result.LogicalBlockSize,
		MountPoint:       result.MountPoint,
		Registered:       result.Registered,
	})
}

// deviceResponse 是已登记设备一行的形状,GET .../devices 和
// POST .../devices(登记成功)共用。
type deviceResponse struct {
	ID               string  `json:"id"`
	DeviceID         string  `json:"deviceId"`
	DevicePath       string  `json:"devicePath"`
	Serial           *string `json:"serial"`
	Model            *string `json:"model"`
	Vendor           *string `json:"vendor"`
	CapacityBytes    uint64  `json:"capacityBytes"`
	ZoneSizeBytes    uint64  `json:"zoneSizeBytes"`
	NrZones          uint32  `json:"nrZones"`
	MaxOpenZones     uint32  `json:"maxOpenZones"`
	LogicalBlockSize uint32  `json:"logicalBlockSize"`
	RegisteredAt     string  `json:"registeredAt"`
	Status           string  `json:"status"`
}

func toDeviceResponse(d devices.RegisteredDevice) deviceResponse {
	return deviceResponse{
		ID:               d.ID.String(),
		DeviceID:         d.DeviceID,
		DevicePath:       d.DevicePath,
		Serial:           d.Serial,
		Model:            d.Model,
		Vendor:           d.Vendor,
		CapacityBytes:    d.CapacityBytes,
		ZoneSizeBytes:    d.ZoneSizeBytes,
		NrZones:          d.NrZones,
		MaxOpenZones:     d.MaxOpenZones,
		LogicalBlockSize: d.LogicalBlockSize,
		RegisteredAt:     d.RegisteredAt.UTC().Format(time.RFC3339),
		Status:           string(d.Status),
	}
}

type listDevicesResponse struct {
	Items []deviceResponse `json:"items"`
}

// handleListDevices 实现 §4 GET .../devices。
func (s *Server) handleListDevices(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	items, devErr := s.Devices.ListDevices(r.Context())
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	resp := make([]deviceResponse, len(items))
	for i, d := range items {
		resp[i] = toDeviceResponse(d)
	}
	writeJSON(w, http.StatusOK, listDevicesResponse{Items: resp})
}

type registerDeviceRequest struct {
	DevicePath string `json:"devicePath"`
	DeviceID   string `json:"deviceId"`
}

type formatDeviceRequest struct {
	Label string `json:"label"`
}

// handleRegisterDevice 实现 §4 POST .../devices(登记)。
func (s *Server) handleRegisterDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var req registerDeviceRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, devices.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	d, devErr := s.Devices.RegisterDevice(r.Context(), devices.RegisterParams{
		DevicePath: req.DevicePath,
		DeviceID:   req.DeviceID,
	})
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusCreated, toDeviceResponse(*d))
}

type checkItemResponse struct {
	OK     *bool  `json:"ok"`
	Detail string `json:"detail"`
}

type deviceChecksResponse struct {
	Mounted  checkItemResponse `json:"mounted"`
	Zonefs   checkItemResponse `json:"zonefs"`
	Layout   checkItemResponse `json:"layout"`
	Writable checkItemResponse `json:"writable"`
}

type deviceDetailResponse struct {
	deviceResponse
	MountPoint *string              `json:"mountPoint"`
	Checks     deviceChecksResponse `json:"checks"`
	ServiceUID int                  `json:"serviceUid"`
	ServiceGID int                  `json:"serviceGid"`
}

// handleGetDevice 实现 §4 GET .../devices/{id}。
func (s *Server) handleGetDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	id, ok := parseDevicePathID(w, r)
	if !ok {
		return
	}
	detail, devErr := s.Devices.GetDevice(r.Context(), id)
	if devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	writeJSON(w, http.StatusOK, deviceDetailResponse{
		deviceResponse: toDeviceResponse(detail.RegisteredDevice),
		MountPoint:     detail.MountPoint,
		Checks: deviceChecksResponse{
			Mounted:  checkItemResponse{OK: detail.Checks.Mounted.OK, Detail: detail.Checks.Mounted.Detail},
			Zonefs:   checkItemResponse{OK: detail.Checks.Zonefs.OK, Detail: detail.Checks.Zonefs.Detail},
			Layout:   checkItemResponse{OK: detail.Checks.Layout.OK, Detail: detail.Checks.Layout.Detail},
			Writable: checkItemResponse{OK: detail.Checks.Writable.OK, Detail: detail.Checks.Writable.Detail},
		},
		ServiceUID: detail.ServiceUID,
		ServiceGID: detail.ServiceGID,
	})
}

// handleUnregisterDevice 实现 §4 DELETE .../devices/{id}(取消登记)。
func (s *Server) handleUnregisterDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	id, ok := parseDevicePathID(w, r)
	if !ok {
		return
	}
	if devErr := s.Devices.UnregisterDevice(r.Context(), id); devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

// handleFormatDevice 实现切片 07 POST .../devices/{id}/format。鉴权通过后
// 只解析 id 和 label,其余实时定位、状态复核及命令参数都由 devices/storage
// 层按已确认顺序处理。
func (s *Server) handleFormatDevice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireSuperAdmin(w, r); !ok {
		return
	}
	id, ok := parseDevicePathID(w, r)
	if !ok {
		return
	}
	var req formatDeviceRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, devices.CodeInvalidRequest, "请求格式不正确", time.Time{})
		return
	}
	if devErr := s.Devices.FormatDevice(r.Context(), devices.FormatDeviceParams{ID: id, Label: req.Label}); devErr != nil {
		status, message := mapDeviceError(devErr)
		writeError(w, status, devErr.Code, message, time.Time{})
		return
	}
	writeOK(w)
}

func mapDeviceError(e *devices.Error) (status int, message string) {
	switch e.Code {
	case devices.CodeInvalidRequest:
		return http.StatusBadRequest, "请求参数不正确"
	case devices.CodeDeviceNotFound:
		return http.StatusNotFound, "找不到指定的设备"
	case devices.CodeNotHostManaged:
		return http.StatusBadRequest, "此设备不是 Host-Managed SMR，ZoneVault 暂不支持登记"
	case devices.CodeDeviceIDUnavailable:
		return http.StatusBadRequest, "无法获取该设备的稳定标识，暂不能登记"
	case devices.CodeDeviceIdentityMismatch:
		return http.StatusConflict, "该盘符对应的物理设备已发生变化，请重新扫描"
	case devices.CodeDeviceAlreadyRegistered:
		return http.StatusConflict, "该设备已登记过"
	case devices.CodeDeviceNotEligibleForFormat:
		return http.StatusConflict, e.Message
	case devices.CodeMkzonefsNotFound:
		return http.StatusInternalServerError, "宿主机未安装 mkzonefs（zonefs-tools），请联系运维安装后重试"
	case devices.CodeFormatFailed:
		return http.StatusInternalServerError, e.Message
	default:
		return http.StatusInternalServerError, "服务器内部错误，请稍后重试"
	}
}
