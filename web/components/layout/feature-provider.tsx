"use client";

import { InitialFeatures } from "@/hooks/queries";

export function FeatureProvider({ value, children }: { value: string; children: React.ReactNode }) {
  return <InitialFeatures.Provider value={value}>{children}</InitialFeatures.Provider>;
}
