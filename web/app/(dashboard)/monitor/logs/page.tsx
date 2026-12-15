import { Suspense } from "react";
import { Skeleton } from "@/components/ui/skeleton";
import { LogsPage } from "@/components/monitor/logs-page";

export default function Page() {
  return (
    <Suspense fallback={<Skeleton className="h-96" />}>
      <LogsPage />
    </Suspense>
  );
}
