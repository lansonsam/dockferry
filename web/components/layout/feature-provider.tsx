"use client";

import { SpeedProvider } from "@/components/common/speed-progress";
import { InitialFeatures } from "@/hooks/queries";

export function FeatureProvider({ value, children }: { value: string; children: React.ReactNode }) {
  return <InitialFeatures.Provider value={value}><SpeedProvider>{children}</SpeedProvider></InitialFeatures.Provider>;
}
