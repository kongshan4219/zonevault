// docs/slices/06-device-discovery.md §4 起的设备发现与登记接口。

import { adminFetch, toApiError } from "./client";

export type DeviceType = "hm-smr" | "nvme" | "sata" | "other" | "unknown";
export type DeviceStatus = "missing" | "unmounted" | "not-zonefs" | "bad-layout" | "not-writable" | "ok";

// ScanItem 是宽松扫描(GET .../devices/scan)的一行,对应 3.4 节:任一字段
// 读失败在后端就已经降级(型号空字符串、容量 0),前端不需要再判断"读失败"
// 这件事本身。
export interface ScanItem {
  devicePath: string;
  type: DeviceType;
  model: string;
  capacityBytes: number;
  registered: boolean;
}

export async function scanDevices(): Promise<ScanItem[]> {
  const res = await adminFetch("/api/v1/admin/devices/scan");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items?: ScanItem[] };
  return body.items ?? [];
}

// ProbeResult 是严格探测(GET .../devices/probe)的结果,对应 3.5 节。
// type != "hm-smr" 或 deviceId/serial 均取不到都不是错误,后端仍然正常
// 返回;前端据此决定"登记此设备"按钮是否禁用(3.5 节两条禁用原因)。
export interface ProbeResult {
  devicePath: string;
  type: DeviceType;
  deviceId: string;
  serial: string;
  model: string;
  vendor: string;
  capacityBytes: number;
  zoneSizeBytes: number;
  nrZones: number;
  maxOpenZones: number;
  logicalBlockSize: number;
  mountPoint: string | null;
  registered: boolean;
}

export async function probeDevice(devicePath: string): Promise<ProbeResult> {
  const q = new URLSearchParams({ devicePath });
  const res = await adminFetch(`/api/v1/admin/devices/probe?${q.toString()}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as ProbeResult;
}

// Device 是已登记设备一行(GET .../devices),对应 3.2 节的登记身份字段加上
// 实时计算的 status(3.3 节六值)。
export interface Device {
  id: string;
  deviceId: string;
  devicePath: string;
  serial: string | null;
  model: string | null;
  vendor: string | null;
  capacityBytes: number;
  zoneSizeBytes: number;
  nrZones: number;
  maxOpenZones: number;
  logicalBlockSize: number;
  registeredAt: string;
  status: DeviceStatus;
}

export async function listDevices(): Promise<Device[]> {
  const res = await adminFetch("/api/v1/admin/devices");
  if (!res.ok) throw await toApiError(res);
  const body = (await res.json()) as { items?: Device[] };
  return body.items ?? [];
}

// RegisterDeviceParams 只带路径和探测详情里已经拿到的 deviceId(3.6 节:
// 登记不是表单,其余身份字段全部由服务端重新探测得到,不信任客户端在扫描时
// 读到的旧值)。
export interface RegisterDeviceParams {
  devicePath: string;
  deviceId: string;
}

export async function registerDevice(params: RegisterDeviceParams): Promise<Device> {
  const res = await adminFetch("/api/v1/admin/devices", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(params),
  });
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as Device;
}

// CheckItem 是详情页校验清单的一项;ok 为 null 表示"上一项未通过,不适用"
// (3.3 节)。
export interface CheckItem {
  ok: boolean | null;
  detail: string;
}

export interface DeviceChecks {
  mounted: CheckItem;
  zonefs: CheckItem;
  layout: CheckItem;
  writable: CheckItem;
}

export interface DeviceDetail extends Device {
  mountPoint: string | null;
  checks: DeviceChecks;
  serviceUid: number;
  serviceGid: number;
}

export async function getDeviceDetail(id: string): Promise<DeviceDetail> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}`);
  if (!res.ok) throw await toApiError(res);
  return (await res.json()) as DeviceDetail;
}

export async function unregisterDevice(id: string): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}`, { method: "DELETE" });
  if (!res.ok) throw await toApiError(res);
}

// formatDevice 是切片 07 唯一的新设备接口。客户端只提交卷标;设备路径、
// uid/gid、权限及执行前实时状态全部由服务端确定。
export async function formatDevice(id: string, label: string): Promise<void> {
  const res = await adminFetch(`/api/v1/admin/devices/${id}/format`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ label }),
  });
  if (!res.ok) throw await toApiError(res);
}
