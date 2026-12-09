"use client";

import { usePathname } from "next/navigation";
import { EmptyState, ErrorState } from "@/components/common/empty-state";
import { Skeleton } from "@/components/ui/skeleton";
import { useFeatures, useGatewayAvailable, useOverview } from "@/hooks/queries";
import { isPathAvailable } from "./nav";
import { PendingChangesBar } from "./pending-changes-bar";

export function GatewayContent({ children }: { children: React.ReactNode }) {
  const pathname = usePathname();
  const gateway = useGatewayAvailable();
  const features = useFeatures();
  const overview = useOverview();
  let content = children;
  if (!isPathAvailable(pathname, gateway, features)) {
    content = overview.error
      ? <ErrorState error={overview.error} onRetry={() => void overview.refetch()} />
      : overview.isPending
        ? <Skeleton className="h-32" />
        : <EmptyState title="该功能尚未接入" description="当前 Go 后端尚未实现这一模块，左侧导航只列出已接入的页面。" />;
  }
  return (
    <>
      <div className="flex-1">
        <div className="mx-auto w-full max-w-[1400px] px-4 py-8 md:px-10 md:py-10">{content}</div>
      </div>
      {(gateway || features.has("config")) && <PendingChangesBar />}
    </>
  );
}
