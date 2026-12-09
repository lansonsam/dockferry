import type { Modifier } from "@dnd-kit/core";

/** 只允许纵向拖动，且不超出父容器（避免额外安装 @dnd-kit/modifiers） */
export const restrictToParentElement: Modifier = ({ transform, containerNodeRect, draggingNodeRect }) => {
  const t = { ...transform, x: 0 };
  if (!containerNodeRect || !draggingNodeRect) return t;
  const minY = containerNodeRect.top - draggingNodeRect.top;
  const maxY = containerNodeRect.bottom - draggingNodeRect.bottom;
  return { ...t, y: Math.min(Math.max(t.y, minY), maxY) };
};
