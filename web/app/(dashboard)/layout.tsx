import { cookies } from "next/headers";
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar";
import { AppSidebar } from "@/components/layout/app-sidebar";
import { Topbar } from "@/components/layout/topbar";
import { CommandMenu } from "@/components/layout/command-menu";
import { GatewayContent } from "@/components/layout/gateway-content";

export default async function DashboardLayout({ children }: LayoutProps<"/">) {
  const defaultOpen = (await cookies()).get("sidebar_state")?.value !== "false";
  return (
    <SidebarProvider defaultOpen={defaultOpen}>
      <AppSidebar />
      <SidebarInset className="min-w-0">
        <Topbar />
        <GatewayContent>{children}</GatewayContent>
      </SidebarInset>
      <CommandMenu />
    </SidebarProvider>
  );
}
