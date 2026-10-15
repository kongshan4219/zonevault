import type { FileSortBy, FileSortDir, FileTypeFilter } from "../../api/files";

export const SEARCH_PAGE_SIZES = [10, 20, 50, 100, 200];
export interface DirectoryState {
  folderId: string | null; page: number; pageSize: number; paged: boolean;
  search: string; typeFilter: FileTypeFilter; sortBy: FileSortBy; sortDir: FileSortDir; viewMode: "list" | "grid";
}
export interface SearchContext { q: string; page: number; pageSize: number; scrollY: number; origin: DirectoryState }
export interface NavigationState { directory?: DirectoryState; searchContext?: SearchContext; notice?: string; pageAdjusted?: boolean }
export const rootDirectory: DirectoryState = { folderId: null, page: 1, pageSize: 50, paged: true, search: "", typeFilter: "all", sortBy: "name", sortDir: "asc", viewMode: "list" };

export function positivePage(raw: unknown): number {
  const value = Number(raw);
  return Number.isSafeInteger(value) && value > 0 ? value : 1;
}
export function searchPageSize(raw: unknown): number {
  const value = Number(raw);
  return SEARCH_PAGE_SIZES.includes(value) ? value : 50;
}
export function searchURL(q: string, page: number, pageSize: number): string {
  return `/?${new URLSearchParams({ view: "search", q, page: String(page), pageSize: String(pageSize) })}`;
}
export function directoryURL(id: string | null): string { return id ? `/?${new URLSearchParams({ folder: id })}` : "/"; }

// 浏览器历史只接受已知数据字段，不接受返回 URL，也不从 localStorage 恢复账号状态。
export function readNavigationState(raw: unknown): NavigationState {
  if (!raw || typeof raw !== "object") return {};
  const data = raw as Record<string, unknown>;
  const readDirectory = (value: unknown): DirectoryState | undefined => {
    if (!value || typeof value !== "object") return;
    const d = value as Record<string, unknown>;
    return {
      folderId: typeof d.folderId === "string" && d.folderId ? d.folderId : null,
      page: positivePage(d.page), pageSize: searchPageSize(d.pageSize), paged: d.paged !== false,
      search: typeof d.search === "string" ? d.search : "",
      typeFilter: d.typeFilter === "folder" || d.typeFilter === "file" ? d.typeFilter : "all",
      sortBy: d.sortBy === "size" || d.sortBy === "modified" ? d.sortBy : "name",
      sortDir: d.sortDir === "desc" ? "desc" : "asc", viewMode: d.viewMode === "grid" ? "grid" : "list",
    };
  };
  let searchContext: SearchContext | undefined;
  if (data.searchContext && typeof data.searchContext === "object") {
    const c = data.searchContext as Record<string, unknown>;
    if (typeof c.q === "string") searchContext = { q: c.q, page: positivePage(c.page), pageSize: searchPageSize(c.pageSize), scrollY: typeof c.scrollY === "number" && Number.isFinite(c.scrollY) ? Math.max(0, c.scrollY) : 0, origin: readDirectory(c.origin) ?? rootDirectory };
  }
  return { directory: readDirectory(data.directory), searchContext, pageAdjusted: data.pageAdjusted === true, notice: typeof data.notice === "string" ? data.notice : undefined };
}
