"use client";

import dynamic from "next/dynamic";
import { useTheme } from "next-themes";
import { Skeleton } from "@/components/ui/skeleton";

/** Monaco 从 /monaco/vs 本地加载（scripts/copy-monaco.mjs 复制），不依赖 CDN */
async function loadMonaco() {
  const mod = await import("@monaco-editor/react");
  mod.loader.config({ paths: { vs: "/monaco/vs" } });
  return mod;
}

const Editor = dynamic(async () => (await loadMonaco()).Editor, {
  ssr: false,
  loading: () => <Skeleton className="h-full w-full rounded-none" />,
});
const DiffEditor = dynamic(async () => (await loadMonaco()).DiffEditor, {
  ssr: false,
  loading: () => <Skeleton className="h-full w-full rounded-none" />,
});

const baseOptions = {
  fontFamily: "var(--font-jetbrains-mono), ui-monospace, monospace",
  fontSize: 12.5,
  minimap: { enabled: false },
  scrollBeyondLastLine: false,
  automaticLayout: true,
  tabSize: 2,
  renderLineHighlight: "none" as const,
};

export function CodeEditor({
  value,
  onChange,
  readOnly = false,
  height = 480,
  language = "json",
}: {
  value: string;
  onChange?: (v: string) => void;
  readOnly?: boolean;
  height?: number | string;
  language?: string;
}) {
  const { resolvedTheme } = useTheme();
  return (
    <div className="overflow-hidden rounded-lg border" style={{ height }}>
      <Editor
        value={value}
        language={language}
        theme={resolvedTheme === "light" ? "light" : "vs-dark"}
        onChange={(v) => onChange?.(v ?? "")}
        options={{ ...baseOptions, readOnly }}
      />
    </div>
  );
}

export function CodeDiff({
  original,
  modified,
  height = 520,
}: {
  original: string;
  modified: string;
  height?: number | string;
}) {
  const { resolvedTheme } = useTheme();
  return (
    <div className="overflow-hidden rounded-lg border" style={{ height }}>
      <DiffEditor
        original={original}
        modified={modified}
        language="json"
        theme={resolvedTheme === "light" ? "light" : "vs-dark"}
        // 避免卸载时报 “TextModel got disposed before DiffEditorWidget model got reset”
        keepCurrentOriginalModel
        keepCurrentModifiedModel
        options={{ ...baseOptions, readOnly: true, renderSideBySide: true, useInlineViewWhenSpaceIsLimited: true, hideUnchangedRegions: { enabled: true } }}
      />
    </div>
  );
}
