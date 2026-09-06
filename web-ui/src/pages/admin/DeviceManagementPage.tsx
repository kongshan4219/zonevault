import { useEffect, useState } from "react";
import { useOutletContext } from "react-router-dom";
import { ApiError } from "../../api/client";
import {
  formatDevice,
  getDeviceDetail,
  listDevices,
  probeDevice,
  registerDevice,
  scanDevices,
  unregisterDevice,
  type Device,
  type DeviceDetail,
  type DeviceStatus,
  type DeviceType,
  type ProbeResult,
  type ScanItem,
} from "../../api/devices";
import type { AuthOutletContext } from "../../App";

// 设备与 Zone 控制台(docs/slices/06-device-discovery.md §2/§3/§4),对应
// designs/zonevault/pages/device-console.html 确认过的原型:列表/详情两个
// 视图 + 扫描弹窗的列表→详情主从切换 + 登记确认/取消登记确认两个弹窗。
// 这里是真实实现:真实 API 调用和真实的加载/错误/空态,替换原型的
// mock 数据和 setTimeout。

type ListLoadState = "loading" | "loaded" | "error";
type DetailLoadState = "loading" | "loaded" | "error";
type ScanState = "loading" | "list" | "empty" | "detail" | "detail-blocked";

function errorMessage(err: unknown): string {
  return err instanceof ApiError && err.message ? err.message : "操作失败，请稍后重试";
}

// formatBytes 把字节数转成"12.7 TiB"/"256 MiB"这类展示形式,和原型
// device-console.html 里的示例值同一种格式(整数值不带小数点)。
function formatBytes(n: number): string {
  const units = ["字节", "KiB", "MiB", "GiB", "TiB", "PiB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  if (i === 0) return `${v} ${units[0]}`;
  const formatted = v.toFixed(1).replace(/\.0$/, "");
  return `${formatted} ${units[i]}`;
}

function pad2(n: number): string {
  return String(n).padStart(2, "0");
}

function formatDateTime(iso: string): string {
  const d = new Date(iso);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

// nullableText 是 serial/model/vendor 这类允许 NULL 的字段(3.2 节:探测不到
// 时为 NULL)的展示兜底——原型的三个示例设备都探测齐全,没有演示过这个状态,
// 用统一的"—"占位是这类空值展示的通行做法。
function nullableText(v: string | null): string {
  return v ?? "—";
}

function typeLabel(type: DeviceType) {
  if (type === "hm-smr") return <span className="type-hm-smr">host-managed</span>;
  if (type === "nvme") return <span className="type-other">nvme（非 zoned）</span>;
  if (type === "sata") return <span className="type-other">sata（非 zoned）</span>;
  return <span className="type-other">unknown</span>;
}

function statusTag(status: DeviceStatus) {
  switch (status) {
    case "ok":
      return <span className="tag tag-success">正常</span>;
    case "unmounted":
      return <span className="tag tag-warning">未挂载</span>;
    case "not-zonefs":
      return <span className="tag tag-danger">不是 zonefs</span>;
    case "bad-layout":
      return <span className="tag tag-danger">布局异常</span>;
    case "not-writable":
      return <span className="tag tag-danger">不可写</span>;
    case "missing":
      return <span className="tag tag-neutral">设备缺失</span>;
    default:
      return <span className="tag tag-neutral">未知</span>;
  }
}

// statusAlert 是详情页顶部按结果显示的 alert(§2 节:success/warning/danger
// 三种);missing 也归为 danger——设备缺失和布局异常一样是需要立刻关注的
// 问题,不是"未挂载"这种可预期的运维中间态。
function statusAlertKind(status: DeviceStatus): "success" | "warning" | "danger" {
  if (status === "ok") return "success";
  if (status === "unmounted") return "warning";
  return "danger";
}

function statusAlertText(status: DeviceStatus): string {
  switch (status) {
    case "ok":
      return "该设备工作正常，ZoneVault 可以安全读写其 sequential zone。";
    case "unmounted":
      return "该设备当前未挂载。如果这块盘还没有格式化过，可以在下方直接格式化后再交给运维挂载；如果已经格式化过，请联系运维按 docs/DEPLOYMENT.md 完成挂载。";
    case "missing":
      return "该设备当前无法定位，可能已被拔出，或硬件本身被更换。";
    default:
      return "该设备当前不可用于 ZoneVault，请检查下方标红的校验项。";
  }
}

function CheckIcon({ ok }: { ok: boolean | null }) {
  if (ok === null) {
    return (
      <span className="check-icon na" aria-hidden="true">
        —
      </span>
    );
  }
  if (ok) {
    return (
      <span className="check-icon ok" aria-hidden="true">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round">
          <polyline points="20 6 9 17 4 12"></polyline>
        </svg>
      </span>
    );
  }
  return (
    <span className="check-icon fail" aria-hidden="true">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round">
        <line x1="18" y1="6" x2="6" y2="18"></line>
        <line x1="6" y1="6" x2="18" y2="18"></line>
      </svg>
    </span>
  );
}

function CheckRow({ label, item, mono }: { label: string; item: { ok: boolean | null; detail: string }; mono?: boolean }) {
  return (
    <div className="check-item">
      <CheckIcon ok={item.ok} />
      <div className="check-body">
        <div className="check-label" style={item.ok === null ? { color: "var(--text-muted)" } : undefined}>
          {label}
        </div>
        <div className={"check-detail" + (mono && item.ok !== null ? " mono" : "")}>{item.detail}</div>
      </div>
    </div>
  );
}

export default function DeviceManagementPage() {
  const { isSuperAdmin } = useOutletContext<AuthOutletContext>();
  const [view, setView] = useState<"list" | "detail">("list");
  const [selectedId, setSelectedId] = useState<string | null>(null);

  const [rows, setRows] = useState<Device[]>([]);
  const [listLoadState, setListLoadState] = useState<ListLoadState>("loading");
  const [pageAlert, setPageAlert] = useState<{ kind: "success" | "danger"; text: string } | null>(null);

  const [detail, setDetail] = useState<DeviceDetail | null>(null);
  const [detailLoadState, setDetailLoadState] = useState<DetailLoadState>("loading");
  const [reprobing, setReprobing] = useState(false);
  const [detailSuccess, setDetailSuccess] = useState<string | null>(null);

  const [formatOpen, setFormatOpen] = useState(false);
  const [formatLabel, setFormatLabel] = useState("");
  const [formatError, setFormatError] = useState<string | null>(null);
  const [formatSubmitting, setFormatSubmitting] = useState(false);

  const [scanOpen, setScanOpen] = useState(false);
  const [scanState, setScanState] = useState<ScanState>("loading");
  const [scanItems, setScanItems] = useState<ScanItem[]>([]);
  const [scanDetail, setScanDetail] = useState<ProbeResult | null>(null);
  const [scanDetailLoading, setScanDetailLoading] = useState(false);

  const [registerConfirmData, setRegisterConfirmData] = useState<ProbeResult | null>(null);
  const [registerSubmitting, setRegisterSubmitting] = useState(false);
  const [registerError, setRegisterError] = useState<string | null>(null);

  const [unregisterTarget, setUnregisterTarget] = useState<{ id: string; devicePath: string } | null>(null);
  const [unregisterSubmitting, setUnregisterSubmitting] = useState(false);

  function loadList() {
    setListLoadState("loading");
    listDevices()
      .then((items) => {
        setRows(items);
        setListLoadState("loaded");
      })
      .catch(() => setListLoadState("error"));
  }

  useEffect(() => {
    if (view === "list") loadList();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [view]);

  function loadDetail(id: string) {
    setDetailLoadState("loading");
    getDeviceDetail(id)
      .then((d) => {
        setDetail(d);
        setDetailLoadState("loaded");
      })
      .catch(() => setDetailLoadState("error"));
  }

  function openDetail(id: string) {
    setSelectedId(id);
    setDetailSuccess(null);
    setView("detail");
    loadDetail(id);
  }

  function backToList() {
    setView("list");
    setDetail(null);
    setDetailSuccess(null);
  }

  function handleReprobe() {
    if (selectedId === null) return;
    setReprobing(true);
    setDetailSuccess(null);
    getDeviceDetail(selectedId)
      .then((d) => {
        setDetail(d);
        setDetailLoadState("loaded");
      })
      .catch(() => setDetailLoadState("error"))
      .finally(() => setReprobing(false));
  }

  function openScanDialog() {
    setScanOpen(true);
    setScanState("loading");
    setScanDetail(null);
    scanDevices()
      .then((items) => {
        setScanItems(items);
        setScanState(items.length === 0 ? "empty" : "list");
      })
      .catch(() => {
        // GET .../devices/scan 按设计不返回失败响应(§4 节),这里只处理
        // 网络层面的失败(请求根本没到达服务器);降级成空态而不是新增一个
        // 未经原型确认的错误态。
        setScanItems([]);
        setScanState("empty");
      });
  }

  function closeScanDialog() {
    setScanOpen(false);
  }

  function viewScanItem(item: ScanItem) {
    setScanDetailLoading(true);
    probeDevice(item.devicePath)
      .then((res) => {
        setScanDetail(res);
        setScanState(res.type === "hm-smr" ? "detail" : "detail-blocked");
      })
      .catch((err) => {
        setScanState("list");
        setPageAlert({ kind: "danger", text: errorMessage(err) });
      })
      .finally(() => setScanDetailLoading(false));
  }

  function backToScanList() {
    setScanState(scanItems.length === 0 ? "empty" : "list");
    setScanDetail(null);
  }

  function openRegisterConfirm() {
    if (!scanDetail) return;
    setRegisterError(null);
    setRegisterConfirmData(scanDetail);
    setScanOpen(false);
  }

  async function handleConfirmRegister() {
    if (!registerConfirmData) return;
    setRegisterSubmitting(true);
    setRegisterError(null);
    try {
      await registerDevice({ devicePath: registerConfirmData.devicePath, deviceId: registerConfirmData.deviceId });
      setRegisterConfirmData(null);
      setPageAlert({ kind: "success", text: `${registerConfirmData.devicePath} 登记成功。` });
      setView("list");
      loadList();
    } catch (err) {
      setRegisterError(errorMessage(err));
    } finally {
      setRegisterSubmitting(false);
    }
  }

  async function handleConfirmUnregister() {
    if (!unregisterTarget) return;
    setUnregisterSubmitting(true);
    try {
      await unregisterDevice(unregisterTarget.id);
      const path = unregisterTarget.devicePath;
      setUnregisterTarget(null);
      setPageAlert({ kind: "success", text: `已取消登记 ${path}，设备本身的数据未受影响。` });
      setView("list");
      loadList();
    } catch (err) {
      setUnregisterTarget(null);
      setPageAlert({ kind: "danger", text: errorMessage(err) });
    } finally {
      setUnregisterSubmitting(false);
    }
  }

  function openFormatDialog() {
    if (!detail || detail.status !== "unmounted" || !isSuperAdmin) return;
    setFormatLabel("");
    setFormatError(null);
    setFormatOpen(true);
  }

  function closeFormatDialog() {
    if (formatSubmitting) return;
    setFormatOpen(false);
  }

  async function handleConfirmFormat() {
    if (!detail || formatLabel.trim() === "") return;
    setFormatSubmitting(true);
    setFormatError(null);
    try {
      await formatDevice(detail.id, formatLabel);
      setFormatOpen(false);
      setDetailSuccess(`${detail.devicePath} 格式化成功。设备仍处于未挂载状态，请联系运维完成挂载。`);
    } catch (err) {
      setFormatError(errorMessage(err));
    } finally {
      setFormatSubmitting(false);
    }
  }

  const formatPreviewLabel = formatLabel.trim() || "<卷标>";

  return (
    <div>
      {pageAlert && view === "list" && (
        <div id="adminAlertSlot">
          <div className={"alert " + pageAlert.kind}>
            <span className="dot" />
            <div>{pageAlert.text}</div>
          </div>
        </div>
      )}

      {view === "list" && (
        <div>
          <div className="page-header">
            <div>
              <h1 className="page-title">设备与 Zone</h1>
              <p className="page-subtitle">Host-Managed SMR/ZBD 设备发现与登记</p>
            </div>
            <div className="actions">
              <button type="button" className="btn btn-primary" onClick={openScanDialog}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <circle cx="11" cy="11" r="7"></circle>
                  <line x1="21" y1="21" x2="16.65" y2="16.65"></line>
                </svg>
                扫描设备
              </button>
            </div>
          </div>

          <div className="panel-card">
            <div className="data-table-wrap">
              {listLoadState === "loaded" && rows.length > 0 && (
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>设备</th>
                      <th>型号 / 厂商</th>
                      <th>容量</th>
                      <th>Zone 布局</th>
                      <th>状态</th>
                      <th>登记时间</th>
                      <th className="align-right">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((d) => (
                      <tr key={d.id}>
                        <td>
                          <div className="id-stack">
                            <span className="id-primary">{d.devicePath}</span>
                            <span className="id-secondary">{d.deviceId}</span>
                          </div>
                        </td>
                        <td>
                          {nullableText(d.model)}
                          <br />
                          <span className="muted-cell" style={{ fontSize: "11.5px" }}>
                            {nullableText(d.vendor)}
                          </span>
                        </td>
                        <td className="mono">{formatBytes(d.capacityBytes)}</td>
                        <td className="mono">
                          {d.nrZones.toLocaleString()} × {formatBytes(d.zoneSizeBytes)}
                        </td>
                        <td>{statusTag(d.status)}</td>
                        <td className="mono">{formatDateTime(d.registeredAt)}</td>
                        <td className="align-right">
                          <div className="row-ops">
                            <button type="button" className="op-btn" onClick={() => openDetail(d.id)}>
                              详情
                            </button>
                            <button
                              type="button"
                              className="op-btn danger"
                              onClick={() => setUnregisterTarget({ id: d.id, devicePath: d.devicePath })}
                            >
                              取消登记
                            </button>
                          </div>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              )}

              {listLoadState === "loading" && (
                <div className="table-loading">
                  <span className="spinner" aria-hidden="true" />
                  <p>正在加载已登记设备…</p>
                </div>
              )}

              {listLoadState === "loaded" && rows.length === 0 && (
                <div className="table-empty">
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <ellipse cx="12" cy="6" rx="8" ry="3"></ellipse>
                    <path d="M4 6v6c0 1.66 3.58 3 8 3s8-1.34 8-3V6"></path>
                    <path d="M4 12v6c0 1.66 3.58 3 8 3s8-1.34 8-3v-6"></path>
                  </svg>
                  <p>还没有登记任何设备，点击右上「扫描设备」开始</p>
                </div>
              )}

              {listLoadState === "error" && (
                <div className="table-error">
                  <div className="alert danger">
                    <span className="dot" />
                    <div>加载设备列表失败，请检查网络后重试。</div>
                  </div>
                  <button type="button" className="btn btn-secondary" onClick={loadList}>
                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                      <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                      <polyline points="21 3 21 9 15 9"></polyline>
                    </svg>
                    重试
                  </button>
                </div>
              )}
            </div>
          </div>

          <p className="footnote">
            「扫描设备」为只读操作，不读取或修改设备上的数据；设备的挂载与卸载由运维在操作系统层面管理（见
            docs/DEPLOYMENT.md）。「状态」列每次都是实时探测结果，不是数据库里存的字段——挂载点变了、被意外卸载了，这里会如实反映。
          </p>
        </div>
      )}

      {view === "detail" && (
        <div>
          <div className="page-header">
            <div>
              <h1 className="page-title">设备详情</h1>
              <p className="page-subtitle mono">{detail?.devicePath ?? ""}</p>
            </div>
            <div className="actions">
              <button type="button" className="btn btn-secondary" onClick={backToList}>
                <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                  <line x1="19" y1="12" x2="5" y2="12"></line>
                  <polyline points="12 19 5 12 12 5"></polyline>
                </svg>
                返回列表
              </button>
              <button type="button" className="btn btn-secondary" disabled={reprobing || detailLoadState === "loading"} onClick={handleReprobe}>
                {reprobing ? (
                  <span className="spinner" aria-hidden="true" />
                ) : (
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <path d="M21 12a9 9 0 1 1-3-6.7"></path>
                    <polyline points="21 3 21 9 15 9"></polyline>
                  </svg>
                )}
                {reprobing ? "探测中…" : "重新探测"}
              </button>
              {detail?.status === "unmounted" && (
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={!isSuperAdmin}
                  title={isSuperAdmin ? undefined : "只有超级管理员 admin 能执行格式化"}
                  onClick={openFormatDialog}
                >
                  格式化
                </button>
              )}
              <button
                type="button"
                className="btn btn-danger"
                disabled={!detail}
                onClick={() => detail && setUnregisterTarget({ id: detail.id, devicePath: detail.devicePath })}
              >
                取消登记
              </button>
            </div>
          </div>

          {detailLoadState === "loaded" && detail && (
            <div id="detailAlertSlot">
              <div className={"alert " + (detailSuccess ? "success" : statusAlertKind(detail.status))}>
                <span className="dot" />
                <div>{detailSuccess ?? statusAlertText(detail.status)}</div>
              </div>
            </div>
          )}

          {detailLoadState === "loading" && (
            <div className="table-loading">
              <span className="spinner" aria-hidden="true" />
              <p>正在探测设备…</p>
            </div>
          )}

          {detailLoadState === "error" && (
            <div className="table-error">
              <div className="alert danger">
                <span className="dot" />
                <div>加载设备详情失败，请检查网络后重试。</div>
              </div>
              <button type="button" className="btn btn-secondary" onClick={() => selectedId !== null && loadDetail(selectedId)}>
                重试
              </button>
            </div>
          )}

          {detailLoadState === "loaded" && detail && (
            <>
              <div className="panel-card">
                <div className="panel-head">
                  <h2 className="panel-title">设备信息</h2>
                </div>
                <dl className="desc-grid">
                  <div className="desc-item">
                    <dt>设备路径</dt>
                    <dd className="mono">{detail.devicePath}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>WWN（登记身份，不随插拔顺序变化）</dt>
                    <dd className="mono">{detail.deviceId}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>序列号</dt>
                    <dd className="mono">{nullableText(detail.serial)}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>型号</dt>
                    <dd>{nullableText(detail.model)}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>厂商</dt>
                    <dd>{nullableText(detail.vendor)}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>容量</dt>
                    <dd>{formatBytes(detail.capacityBytes)}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>Zone 大小</dt>
                    <dd>{formatBytes(detail.zoneSizeBytes)}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>Zone 数量</dt>
                    <dd>{detail.nrZones.toLocaleString()}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>Max Open Zones</dt>
                    <dd>{detail.maxOpenZones}</dd>
                  </div>
                  <div className="desc-item">
                    <dt>逻辑块大小</dt>
                    <dd>{detail.logicalBlockSize} 字节</dd>
                  </div>
                  <div className="desc-item">
                    <dt>登记时间</dt>
                    <dd>{formatDateTime(detail.registeredAt)}</dd>
                  </div>
                </dl>
              </div>

              <div className="panel-card">
                <div className="panel-head">
                  <h2 className="panel-title">运行状态校验</h2>
                </div>
                <div className="check-list">
                  <CheckRow label="挂载状态" item={detail.checks.mounted} mono />
                  <CheckRow label="文件系统" item={detail.checks.zonefs} />
                  <CheckRow label="zonefs 布局" item={detail.checks.layout} />
                  <CheckRow label="写入权限" item={detail.checks.writable} />
                </div>
              </div>
            </>
          )}
        </div>
      )}

      {scanOpen && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeScanDialog();
          }}
        >
          <div className="dialog-panel dialog-wide">
            <div className="dialog-head">
              <h2 className="dialog-title">扫描设备</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={closeScanDialog}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <div className="alert" style={{ background: "var(--accent-soft)", color: "var(--accent)" }}>
                <span className="dot" style={{ background: "var(--accent)" }} />
                <div>点击列表项查看设备详细信息；此处发现的设备身份可用于登记。扫描全程只读，不挂载、不写入任何设备。</div>
              </div>

              {scanState === "loading" && (
                <div style={{ padding: "32px 12px", textAlign: "center" }}>
                  <span className="spinner" aria-hidden="true" />
                  <p style={{ margin: "12px 0 0", color: "var(--text-muted)", fontSize: "13px" }}>正在扫描本机块设备…</p>
                </div>
              )}

              {scanState === "list" && (
                <div className="data-table-wrap">
                  <table className="data-table">
                    <thead>
                      <tr>
                        <th>设备路径</th>
                        <th>类型</th>
                        <th>容量</th>
                        <th>型号</th>
                        <th>登记状态</th>
                        <th className="align-right">操作</th>
                      </tr>
                    </thead>
                    <tbody>
                      {scanItems.map((it) => (
                        <tr key={it.devicePath}>
                          <td className="mono">{it.devicePath}</td>
                          <td>{typeLabel(it.type)}</td>
                          <td className="mono">{formatBytes(it.capacityBytes)}</td>
                          <td>{it.model || "—"}</td>
                          <td>
                            {it.registered ? (
                              <span className="tag tag-neutral">已登记</span>
                            ) : (
                              <span className="tag tag-accent">未登记</span>
                            )}
                          </td>
                          <td className="align-right">
                            <button type="button" className="op-btn" disabled={scanDetailLoading} onClick={() => viewScanItem(it)}>
                              查看
                            </button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}

              {scanState === "empty" && (
                <div className="table-empty" style={{ padding: "40px 12px" }}>
                  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                    <rect x="3" y="7" width="18" height="10" rx="2"></rect>
                    <line x1="7" y1="12" x2="7.01" y2="12"></line>
                  </svg>
                  <p>未发现块设备</p>
                </div>
              )}

              {(scanState === "detail" || scanState === "detail-blocked") && scanDetail && (
                <div>
                  <button type="button" className="back-link scan-detail-back" style={{ width: "auto", display: "inline-flex" }} onClick={backToScanList}>
                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                      <line x1="19" y1="12" x2="5" y2="12"></line>
                      <polyline points="12 19 5 12 12 5"></polyline>
                    </svg>
                    返回列表
                  </button>

                  {scanState === "detail-blocked" ? (
                    <dl className="scan-detail-grid">
                      <dt>设备路径</dt>
                      <dd className="mono">{scanDetail.devicePath}</dd>
                      <dt>设备类型</dt>
                      <dd>{typeLabel(scanDetail.type)}</dd>
                      <dt>型号</dt>
                      <dd>{scanDetail.model || "—"}</dd>
                      <dt>厂商</dt>
                      <dd>{scanDetail.vendor || "—"}</dd>
                    </dl>
                  ) : (
                    <dl className="scan-detail-grid">
                      <dt>设备路径</dt>
                      <dd className="mono">{scanDetail.devicePath}</dd>
                      <dt>WWN</dt>
                      <dd className="mono">{scanDetail.deviceId || "—"}</dd>
                      <dt>设备类型</dt>
                      <dd>{typeLabel(scanDetail.type)}</dd>
                      <dt>型号 / 厂商</dt>
                      <dd>
                        {scanDetail.model || "—"} / {scanDetail.vendor || "—"}
                      </dd>
                      <dt>序列号</dt>
                      <dd className="mono">{scanDetail.serial || "—"}</dd>
                      <dt>物理容量</dt>
                      <dd className="mono">{formatBytes(scanDetail.capacityBytes)}</dd>
                      <dt>Zone 大小 / 数量</dt>
                      <dd className="mono">
                        {formatBytes(scanDetail.zoneSizeBytes)} × {scanDetail.nrZones.toLocaleString()}
                      </dd>
                      <dt>Max Open Zones</dt>
                      <dd className="mono">{scanDetail.maxOpenZones}</dd>
                      <dt>当前挂载点</dt>
                      <dd>{scanDetail.mountPoint ?? "（未挂载）"}</dd>
                    </dl>
                  )}

                  {scanState === "detail-blocked" && (
                    <div className="alert warning" style={{ marginTop: "4px" }}>
                      <span className="dot" />
                      <div>
                        此设备不是 Host-Managed SMR（<span className="mono">queue/zoned</span> 不是 <span className="mono">host-managed</span>），ZoneVault 暂不支持登记。
                      </div>
                    </div>
                  )}
                  {scanState === "detail" && !scanDetail.deviceId && (
                    <div className="alert warning" style={{ marginTop: "4px" }}>
                      <span className="dot" />
                      <div>无法获取该设备的稳定标识，暂不能登记。</div>
                    </div>
                  )}

                  {scanState === "detail" && scanDetail.deviceId && (
                    <div className="scan-detail-foot">
                      <button type="button" className="btn btn-primary" disabled={scanDetail.registered} onClick={openRegisterConfirm}>
                        {scanDetail.registered ? "已登记" : "登记此设备"}
                      </button>
                    </div>
                  )}
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" onClick={closeScanDialog}>
                关闭
              </button>
            </div>
          </div>
        </div>
      )}

      {registerConfirmData && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setRegisterConfirmData(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">登记设备</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setRegisterConfirmData(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              {registerError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{registerError}</div>
                </div>
              )}
              <p>
                确定要登记 <span className="target-path">{registerConfirmData.devicePath}</span> 吗？登记只把设备身份信息写入 ZoneVault
                数据库，<strong>不会格式化、不会挂载</strong>这块盘。
              </p>
              <dl className="scan-detail-grid">
                <dt>设备标识</dt>
                <dd className="mono">{registerConfirmData.deviceId}</dd>
                <dt>型号</dt>
                <dd>{registerConfirmData.model || "—"}</dd>
                <dt>容量</dt>
                <dd>{formatBytes(registerConfirmData.capacityBytes)}</dd>
                <dt>Zone 数量</dt>
                <dd>
                  {registerConfirmData.nrZones.toLocaleString()} × {formatBytes(registerConfirmData.zoneSizeBytes)}
                </dd>
              </dl>
              <p style={{ marginTop: "12px", fontSize: "12px", color: "var(--text-muted)" }}>
                登记时会连同这个设备标识一起提交；如果提交时这个盘符对应的物理设备已经变了（比如刚才这段时间被换盘），登记会被拒绝，需要重新扫描。
              </p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={registerSubmitting} onClick={() => setRegisterConfirmData(null)}>
                取消
              </button>
              <button type="button" className="btn btn-primary" disabled={registerSubmitting} onClick={handleConfirmRegister}>
                {registerSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    登记中…
                  </>
                ) : (
                  "确认登记"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {formatOpen && detail && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeFormatDialog();
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">格式化设备</h2>
              <button type="button" className="dialog-close" aria-label="关闭" disabled={formatSubmitting} onClick={closeFormatDialog}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <div className="alert danger">
                <span className="dot" />
                <div>
                  <span className="target-path">{detail.devicePath}</span> 上的全部数据将被清空，<strong>此操作不可撤销</strong>。执行前请确认这块盘上没有需要保留的数据。
                </div>
              </div>

              <div className="form-field">
                <label htmlFor="formatLabelInput">卷标</label>
                <input
                  type="text"
                  id="formatLabelInput"
                  maxLength={32}
                  placeholder="例如 zonevault-sdc"
                  autoComplete="off"
                  disabled={formatSubmitting}
                  value={formatLabel}
                  onChange={(e) => setFormatLabel(e.target.value)}
                />
                <p className="form-hint">最多 32 个字符，供人识别用，不影响功能。</p>
              </div>

              <dl className="scan-detail-grid">
                <dt>文件属主</dt>
                <dd className="mono">zonevaultd 运行身份（uid={detail.serviceUid} / gid={detail.serviceGid}）</dd>
                <dt>权限</dt>
                <dd className="mono">640</dd>
              </dl>

              <p className="form-hint" style={{ margin: "10px 0 4px" }}>
                即将对该设备执行：
              </p>
              <code className="command-preview mono">
                mkzonefs -L {formatPreviewLabel} -o uid={detail.serviceUid},gid={detail.serviceGid},perm=640 {detail.devicePath}
              </code>

              {formatError && (
                <div className="alert danger">
                  <span className="dot" />
                  <div>{formatError}</div>
                </div>
              )}
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={formatSubmitting} onClick={closeFormatDialog}>
                取消
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={formatSubmitting || formatLabel.trim() === ""}
                onClick={handleConfirmFormat}
              >
                {formatSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    格式化中…
                  </>
                ) : (
                  "确认格式化"
                )}
              </button>
            </div>
          </div>
        </div>
      )}

      {unregisterTarget && (
        <div
          className="dialog-mask is-open"
          onClick={(e) => {
            if (e.target === e.currentTarget) setUnregisterTarget(null);
          }}
        >
          <div className="dialog-panel">
            <div className="dialog-head">
              <h2 className="dialog-title">取消登记</h2>
              <button type="button" className="dialog-close" aria-label="关闭" onClick={() => setUnregisterTarget(null)}>
                ×
              </button>
            </div>
            <div className="dialog-body">
              <p>
                确定要取消登记 <span className="target-path">{unregisterTarget.devicePath}</span> 吗？这只会删除 ZoneVault 数据库里的这条记录，
                <strong>不影响设备本身已有的数据</strong>，之后可以重新扫描登记。
              </p>
            </div>
            <div className="dialog-foot">
              <button type="button" className="btn btn-secondary" disabled={unregisterSubmitting} onClick={() => setUnregisterTarget(null)}>
                取消
              </button>
              <button type="button" className="btn btn-danger" disabled={unregisterSubmitting} onClick={handleConfirmUnregister}>
                {unregisterSubmitting ? (
                  <>
                    <span className="spinner" aria-hidden="true" />
                    取消登记中…
                  </>
                ) : (
                  "确认取消登记"
                )}
              </button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
