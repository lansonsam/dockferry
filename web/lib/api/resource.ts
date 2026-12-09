import { z } from "zod";
import { okSchema } from "@/schemas/common";
import { request } from "./client";

/** 标准 CRUD 资源：GET/POST /path、PATCH/DELETE /path/:id */
export function crudResource<Item extends z.ZodType, Input>(path: string, item: Item) {
  const list = z.array(item);
  return {
    list: () => request(list, "GET", path),
    get: (id: string) => request(item, "GET", `${path}/${id}`),
    create: (input: Input) => request(item, "POST", path, input),
    update: (id: string, patch: Partial<Input>) => request(item, "PATCH", `${path}/${id}`, patch),
    remove: (id: string) => request(okSchema, "DELETE", `${path}/${id}`),
  };
}

export type CrudResource<T, Input> = {
  list: () => Promise<T[]>;
  create: (input: Input) => Promise<T>;
  update: (id: string, patch: Partial<Input>) => Promise<T>;
  remove: (id: string) => Promise<z.infer<typeof okSchema>>;
};
