"use client";

import { useEffect, useRef } from "react";

const isTyping = (el: EventTarget | null) =>
  el instanceof HTMLElement &&
  (el.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(el.tagName) || !!el.closest(".monaco-editor"));

/**
 * 支持单键（"/"、"space"）、组合（"mod+k"）与序列（"g d"）。
 * 在输入框里不触发（mod+ 组合除外）。
 */
export function useHotkeys(bindings: Record<string, (e: KeyboardEvent) => void>, enabled = true) {
  const ref = useRef(bindings);
  useEffect(() => {
    ref.current = bindings;
  });
  useEffect(() => {
    if (!enabled) return;
    let prefix: string | null = null;
    let timer: ReturnType<typeof setTimeout> | null = null;
    const onKey = (e: KeyboardEvent) => {
      const key = e.key === " " ? "space" : e.key.toLowerCase();
      const mod = e.metaKey || e.ctrlKey;
      if (mod) {
        const fn = ref.current[`mod+${key}`];
        if (fn) {
          e.preventDefault();
          fn(e);
        }
        return;
      }
      if (isTyping(e.target) || e.altKey) return;
      if (prefix) {
        const fn = ref.current[`${prefix} ${key}`];
        prefix = null;
        if (fn) {
          e.preventDefault();
          fn(e);
          return;
        }
      }
      if (Object.keys(ref.current).some((k) => k.startsWith(`${key} `))) {
        prefix = key;
        if (timer) clearTimeout(timer);
        timer = setTimeout(() => (prefix = null), 1000);
        return;
      }
      const fn = ref.current[key];
      if (fn) {
        e.preventDefault();
        fn(e);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      if (timer) clearTimeout(timer);
    };
  }, [enabled]);
}
