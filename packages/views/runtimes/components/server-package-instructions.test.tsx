import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import enRuntimes from "../../locales/en/runtimes.json";
import { ServerPackageInstructions } from "./server-package-instructions";
const state = vi.hoisted(() => ({ user: { id: "user-test" } as { id: string } | null, request: vi.fn(), copy: vi.fn() }));
vi.mock("@multica/core/auth", () => ({ useAuthStore: (select: (s: typeof state) => unknown) => select(state) }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "workspace-test" }));
vi.mock("@multica/core/api", async (original) => ({ ...await original<typeof import("@multica/core/api")>(), api: { request: state.request } }));
vi.mock("@multica/ui/lib/clipboard", () => ({ copyText: state.copy }));
const pkg = { installer_url: "https://files.example.test/install.sh", installer_sha256: "a".repeat(64), package_url: "https://files.example.test/runtime.tar.gz", package_sha256: "b".repeat(64), server_url: "https://api.example.test", app_url: "https://app.example.test", gateway_url: "https://gateway.example.test" };
function show() {
 return render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false}}})}><I18nProvider locale="en" resources={{en:{runtimes:enRuntimes}}}><ServerPackageInstructions /></I18nProvider></QueryClientProvider>);
}
beforeEach(() => { state.user = { id: "user-test" }; state.request.mockReset(); state.copy.mockReset(); });
it("shows unavailable without a package and retries", async () => {
 state.request.mockResolvedValue({server_package:null}); show();
 expect(await screen.findByText(/Server package unavailable/)).toBeVisible();
 expect(screen.queryByRole("button", {name:"Copy command"})).toBeNull();
 state.request.mockResolvedValue({server_package:pkg});
 await userEvent.click(screen.getByRole("button", {name:"Retry"}));
 expect(await screen.findByRole("button", {name:"Copy command"})).toBeVisible();
});
it("copies the checksum-gated command and leaves it reusable while waiting", async () => {
 state.request.mockResolvedValue({server_package:pkg}); state.copy.mockResolvedValue(true); show();
 await userEvent.click(await screen.findByRole("button", {name:"Copy command"}));
 expect(state.copy).toHaveBeenCalledWith(expect.stringContaining("sudo bash"));
 expect(state.copy.mock.calls[0]?.[0]).toContain("sha256sum -c");
 expect(screen.getByText(/Waiting for/)).toBeVisible();
 expect(screen.getByRole("button", {name:"Copied"})).toBeEnabled();
});
it("does not request package data when signed out", async () => {
 state.user = null; show();
 expect(screen.getByText(/Server package unavailable/)).toBeVisible();
 expect(state.request).not.toHaveBeenCalled();
});
it("keeps the command visible when clipboard fails", async () => {
 state.request.mockResolvedValue({server_package:pkg}); state.copy.mockResolvedValue(false); show();
 await userEvent.click(await screen.findByRole("button", {name:"Copy command"}));
 expect(screen.getByRole("alert")).toHaveTextContent("Copy failed");
 expect(screen.getByText(/sha256sum -c/)).toBeVisible();
});
