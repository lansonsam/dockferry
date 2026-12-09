"use client";

import { useRef, useState } from "react";
import {
  flexRender,
  getCoreRowModel,
  getFilteredRowModel,
  getSortedRowModel,
  useReactTable,
  type ColumnDef,
  type FilterFn,
  type SortingState,
  type VisibilityState,
} from "@tanstack/react-table";
import { useVirtualizer } from "@tanstack/react-virtual";
import { ArrowDown, ArrowUp, ChevronsUpDown, Columns3 } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";

declare module "@tanstack/react-table" {
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  interface ColumnMeta<TData, TValue> {
    /** 占据剩余宽度 */
    grow?: boolean;
    className?: string;
    align?: "right" | "center";
  }
}

/**
 * 通用实时表格：TanStack Table（排序 / 全局筛选）+ TanStack Virtual（虚拟滚动）。
 * 用于实时连接与 DNS 查询日志，上万行也能保持流畅。
 */
export function LiveTable<T>({
  rows,
  columns,
  getRowId,
  globalFilter,
  globalFilterFn,
  rowHeight = 46,
  className,
  height = "calc(100svh - 300px)",
  empty,
  onRowClick,
  rowClassName,
  initialSorting = [],
  minWidth = 900,
  initialHidden = [],
}: {
  rows: T[];
  columns: ColumnDef<T, unknown>[];
  getRowId: (row: T) => string;
  globalFilter?: string;
  globalFilterFn?: FilterFn<T>;
  rowHeight?: number;
  className?: string;
  height?: string;
  empty?: React.ReactNode;
  onRowClick?: (row: T) => void;
  rowClassName?: (row: T) => string | undefined;
  initialSorting?: SortingState;
  minWidth?: number;
  /** 默认隐藏的列（可在右下角“列”菜单里打开） */
  initialHidden?: string[];
}) {
  const [sorting, setSorting] = useState<SortingState>(initialSorting);
  const [visibility, setVisibility] = useState<VisibilityState>(() => Object.fromEntries(initialHidden.map((id) => [id, false])));
  // eslint-disable-next-line react-hooks/incompatible-library
  const table = useReactTable({
    data: rows,
    columns,
    getRowId,
    state: { sorting, globalFilter, columnVisibility: visibility },
    onSortingChange: setSorting,
    onColumnVisibilityChange: setVisibility,
    globalFilterFn: globalFilterFn ?? "includesString",
    getCoreRowModel: getCoreRowModel(),
    getSortedRowModel: getSortedRowModel(),
    getFilteredRowModel: getFilteredRowModel(),
  });
  const model = table.getRowModel().rows;
  const scrollRef = useRef<HTMLDivElement>(null);
  const virtualizer = useVirtualizer({
    count: model.length,
    getScrollElement: () => scrollRef.current,
    estimateSize: () => rowHeight,
    overscan: 12,
  });

  const template = table
    .getVisibleLeafColumns()
    .map((c) => (c.columnDef.meta?.grow ? `minmax(${c.getSize()}px, 1fr)` : `${c.getSize()}px`))
    .join(" ");
  const alignCls = (a?: "right" | "center") => (a === "right" ? "justify-end text-right" : a === "center" ? "justify-center" : "");

  return (
    <div className={cn("overflow-hidden rounded-xl border bg-card", className)}>
      <div ref={scrollRef} className="relative overflow-auto" style={{ height }}>
        <div style={{ minWidth }}>
          <div
            className="sticky top-0 z-10 grid border-b bg-card/95 text-xs font-medium text-muted-foreground backdrop-blur"
            style={{ gridTemplateColumns: template }}
          >
            {table.getHeaderGroups()[0].headers.map((h) => {
              const sortable = h.column.getCanSort();
              const dir = h.column.getIsSorted();
              return (
                <div
                  key={h.id}
                  className={cn("flex h-11 items-center gap-1 px-4 select-none", sortable && "cursor-pointer hover:text-foreground", alignCls(h.column.columnDef.meta?.align))}
                  onClick={sortable ? h.column.getToggleSortingHandler() : undefined}
                >
                  {flexRender(h.column.columnDef.header, h.getContext())}
                  {sortable &&
                    (dir === "asc" ? <ArrowUp className="size-3" /> : dir === "desc" ? <ArrowDown className="size-3" /> : <ChevronsUpDown className="size-3 opacity-40" />)}
                </div>
              );
            })}
          </div>
          {model.length === 0 ? (
            <div className="p-6">{empty ?? <p className="text-center text-sm text-muted-foreground">暂无数据</p>}</div>
          ) : (
            <div className="relative" style={{ height: virtualizer.getTotalSize() }}>
              {virtualizer.getVirtualItems().map((vi) => {
                const row = model[vi.index];
                return (
                  <div
                    key={row.id}
                    className={cn(
                      "group absolute inset-x-0 grid items-center border-b border-border/60 text-sm hover:bg-accent/50",
                      onRowClick && "cursor-pointer",
                      rowClassName?.(row.original),
                    )}
                    style={{ gridTemplateColumns: template, height: vi.size, transform: `translateY(${vi.start}px)` }}
                    onClick={onRowClick ? () => onRowClick(row.original) : undefined}
                  >
                    {row.getVisibleCells().map((cell) => (
                      <div
                        key={cell.id}
                        className={cn("flex min-w-0 items-center truncate px-4", alignCls(cell.column.columnDef.meta?.align), cell.column.columnDef.meta?.className)}
                      >
                        {flexRender(cell.column.columnDef.cell, cell.getContext())}
                      </div>
                    ))}
                  </div>
                );
              })}
            </div>
          )}
        </div>
      </div>
      <div className="flex h-11 items-center justify-between border-t px-4 text-xs text-muted-foreground">
        <span>
          显示 <span className="font-mono">{model.length}</span> / <span className="font-mono">{rows.length}</span> 行
        </span>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="xs">
              <Columns3 /> 列
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuLabel>显示的列</DropdownMenuLabel>
            <DropdownMenuSeparator />
            {table
              .getAllLeafColumns()
              .filter((c) => c.getCanHide() && typeof c.columnDef.header === "string" && c.columnDef.header)
              .map((c) => (
                <DropdownMenuCheckboxItem key={c.id} checked={c.getIsVisible()} onCheckedChange={(v) => c.toggleVisibility(!!v)} onSelect={(e) => e.preventDefault()}>
                  {c.columnDef.header as string}
                </DropdownMenuCheckboxItem>
              ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    </div>
  );
}
