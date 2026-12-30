import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import AccountSecurityPage from "./page";

const { auth, replace } = vi.hoisted(() => ({
  auth: { isLoading: false, user: null as { id: string } | null },
  replace: vi.fn(),
}));

vi.mock("next/navigation", () => ({ useRouter: () => ({ replace }) }));
vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: typeof auth) => unknown) => select(auth),
}));
vi.mock("@multica/views/settings", () => ({
  TwoFactorSection: () => <div>Recovery codes</div>,
}));

describe("account security email destination", () => {
  beforeEach(() => {
    replace.mockClear();
    auth.isLoading = false;
    auth.user = null;
  });

  it("sends signed-out visitors to sign-in with a return to account security", () => {
    render(<AccountSecurityPage />);
    expect(replace).toHaveBeenCalledWith("/login?next=%2Faccount%2Fsecurity");
    expect(screen.queryByText("Recovery codes")).not.toBeInTheDocument();
  });

  it("opens the account controls even without a workspace", () => {
    auth.user = { id: "account" };
    render(<AccountSecurityPage />);
    expect(screen.getByText("Recovery codes")).toBeInTheDocument();
    expect(replace).not.toHaveBeenCalled();
  });
});
