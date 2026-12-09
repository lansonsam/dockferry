import type { Metadata } from "next";
import { BackupPage } from "@/components/settings/backup-page";

export const metadata: Metadata = { title: "备份与恢复" };

export default function BackupRoute() {
  return (
    <BackupPage />
  );
}
