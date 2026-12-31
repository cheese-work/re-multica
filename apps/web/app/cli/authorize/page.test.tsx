import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import auth from "@multica/views/locales/en/auth.json";
import Page from "./page";

const replace = vi.fn();
const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM";
let query: string;
let user: { id: string; email: string } | null;

vi.mock("next/navigation", () => ({
  useRouter: () => ({ replace }),
  useSearchParams: () => new URLSearchParams(query),
}));
vi.mock("@multica/core/auth", async (load) => ({
  ...await load<typeof import("@multica/core/auth")>(),
  useAuthStore: (select: (state: object) => unknown) => select({ user, isLoading: false }),
}));

function visit(params: string, signedIn = true) {
  query = params;
  user = signedIn ? { id: "alex", email: "alex@example.com" } : null;
  render(
    <I18nProvider locale="en" resources={{ en: { auth } }}>
      <QueryClientProvider client={new QueryClient()}><Page /></QueryClientProvider>
    </I18nProvider>,
  );
}

afterEach(() => { vi.clearAllMocks(); });

it("returns from sign-in to the same machine request and workspace", async () => {
  const params = "request_id=request&workspace_id=workspace";
  visit(params, false);
  await waitFor(() => expect(replace).toHaveBeenCalledWith(
    "/login?next=" + encodeURIComponent("/cli/authorize?" + params),
  ));
  expect(screen.queryByRole("button")).toBeNull();
});

it("keeps the remote sign-in flow for a standalone challenge", () => {
  visit("code_challenge=" + challenge);
  expect(screen.getByRole("button", { name: "Authorize" })).toBeEnabled();
});

it("never offers a sign-in code for an incomplete machine link", async () => {
  visit("request_id=request&code_challenge=" + challenge);
  expect(await screen.findByRole("alert")).toHaveTextContent(/invalid/i);
  expect(screen.queryByRole("button")).toBeNull();
});
