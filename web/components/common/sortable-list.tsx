"use client";

import {
  closestCenter,
  DndContext,
  KeyboardSensor,
  PointerSensor,
  TouchSensor,
  useSensor,
  useSensors,
  type DragEndEvent,
} from "@dnd-kit/core";
import { arrayMove, SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy, rectSortingStrategy } from "@dnd-kit/sortable";
import { restrictToParentElement } from "./dnd-modifiers";
import { CSS } from "@dnd-kit/utilities";
import { GripVertical } from "lucide-react";
import { cn } from "@/lib/utils";

export type DragHandleProps = React.HTMLAttributes<HTMLElement>;

function SortableItem({
  id,
  children,
  className,
}: {
  id: string;
  children: (handle: { handleProps: DragHandleProps; isDragging: boolean }) => React.ReactNode;
  className?: string;
}) {
  const { attributes, listeners, setNodeRef, transform, transition, isDragging } = useSortable({ id });
  return (
    <div
      ref={setNodeRef}
      style={{ transform: CSS.Translate.toString(transform), transition }}
      className={cn(className, isDragging && "relative z-20 opacity-90 shadow-lg")}
    >
      {children({ handleProps: { ...attributes, ...listeners } as DragHandleProps, isDragging })}
    </div>
  );
}

/** 拖拽手柄 */
export function DragHandle(props: DragHandleProps & { className?: string }) {
  const { className, ...rest } = props;
  return (
    <button type="button" aria-label="拖拽排序" className={cn("cursor-grab touch-none rounded p-0.5 text-muted-foreground hover:bg-accent hover:text-foreground active:cursor-grabbing", className)} {...rest}>
      <GripVertical className="size-4" />
    </button>
  );
}

/** dnd-kit 可拖拽排序列表 */
export function SortableList<T extends { id: string }>({
  items,
  onReorder,
  renderItem,
  className,
  itemClassName,
  grid,
}: {
  items: T[];
  onReorder: (next: T[]) => void;
  renderItem: (item: T, ctx: { handleProps: DragHandleProps; isDragging: boolean; index: number }) => React.ReactNode;
  className?: string;
  itemClassName?: string;
  grid?: boolean;
}) {
  const sensors = useSensors(
    useSensor(PointerSensor, { activationConstraint: { distance: 4 } }),
    useSensor(TouchSensor, { activationConstraint: { delay: 150, tolerance: 6 } }),
    useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }),
  );
  const onDragEnd = (e: DragEndEvent) => {
    const { active, over } = e;
    if (!over || active.id === over.id) return;
    const from = items.findIndex((i) => i.id === active.id);
    const to = items.findIndex((i) => i.id === over.id);
    if (from < 0 || to < 0) return;
    onReorder(arrayMove(items, from, to));
  };
  return (
    <DndContext sensors={sensors} collisionDetection={closestCenter} onDragEnd={onDragEnd} modifiers={grid ? undefined : [restrictToParentElement]}>
      <SortableContext items={items.map((i) => i.id)} strategy={grid ? rectSortingStrategy : verticalListSortingStrategy}>
        <div className={className}>
          {items.map((item, index) => (
            <SortableItem key={item.id} id={item.id} className={itemClassName}>
              {(ctx) => renderItem(item, { ...ctx, index })}
            </SortableItem>
          ))}
        </div>
      </SortableContext>
    </DndContext>
  );
}
