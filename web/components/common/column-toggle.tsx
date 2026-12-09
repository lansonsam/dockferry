"use client";

import { useState } from "react";
import { Columns3 } from "lucide-react";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuCheckboxItem,
  DropdownMenuContent,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";

/** 普通表格的可选列：返回当前显示的列集合与切换菜单 */
export function useColumnToggle<K extends string>(options: Record<K, string>, defaultVisible: NoInfer<K>[]) {
  const [visible, setVisible] = useState<Set<K>>(() => new Set(defaultVisible));
  const show = (k: K) => visible.has(k);
  const menu = (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="sm" className="text-muted-foreground">
          <Columns3 /> 列
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuLabel>显示的列</DropdownMenuLabel>
        <DropdownMenuSeparator />
        {(Object.keys(options) as K[]).map((k) => (
          <DropdownMenuCheckboxItem
            key={k}
            checked={visible.has(k)}
            onSelect={(e) => e.preventDefault()}
            onCheckedChange={(v) =>
              setVisible((s) => {
                const n = new Set(s);
                if (v) n.add(k);
                else n.delete(k);
                return n;
              })
            }
          >
            {options[k]}
          </DropdownMenuCheckboxItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  );
  return { show, menu };
}
