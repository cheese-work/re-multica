import { act, fireEvent, render, screen } from "@testing-library/react";
import { StrictMode, type ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider } from "@multica/core/i18n/react";
import { DiscordBindPage } from "../discord/bind-page";
import { DingTalkBindPage } from "../dingtalk/bind-page";
import { LarkBindPage } from "../lark/bind-page";
import enCommon from "../locales/en/common.json";
import { SlackBindPage } from "../slack/bind-page";
import { TelegramBindPage } from "../telegram/bind-page";
import { WecomBindPage } from "../wecom/bind-page";

const { auth, redeem } = vi.hoisted(() => ({
  auth: { user: { id: "member" } as { id: string } | null, isLoading: false },
  redeem: {
    redeemDingTalkBindingToken: vi.fn(),
    redeemDiscordBindingToken: vi.fn(),
    redeemLarkBindingToken: vi.fn(),
    redeemSlackBindingToken: vi.fn(),
    redeemTelegramBindingToken: vi.fn(),
    redeemWecomBindingToken: vi.fn(),
  },
}));

vi.mock("@multica/core/auth", () => ({
  useAuthStore: (select: (state: typeof auth) => unknown) => select(auth),
}));

vi.mock("@multica/core/api", () => ({ api: redeem }));

vi.mock("../navigation/context", () => {
  const navigation = { push: vi.fn() };
  return {
    useNavigation: () => navigation,
    useOptionalNavigation: () => navigation,
  };
});

const resources = { en: { common: enCommon } };

function Wrapper({ children }: { children: ReactNode }) {
  return (
    <StrictMode>
      <I18nProvider locale="en" resources={resources}>
        {children}
      </I18nProvider>
    </StrictMode>
  );
}

describe.each([
  ["DingTalk", DingTalkBindPage, redeem.redeemDingTalkBindingToken],
  ["Discord", DiscordBindPage, redeem.redeemDiscordBindingToken],
  ["Feishu / Lark", LarkBindPage, redeem.redeemLarkBindingToken],
  ["Slack", SlackBindPage, redeem.redeemSlackBindingToken],
  ["Telegram", TelegramBindPage, redeem.redeemTelegramBindingToken],
  ["WeCom", WecomBindPage, redeem.redeemWecomBindingToken],
] as const)("%s binding confirmation", (platform, BindPage, redeemToken) => {
  beforeEach(() => {
    auth.user = { id: "member" };
    auth.isLoading = false;
    vi.resetAllMocks();
    redeemToken.mockResolvedValue({
      workspace_id: "workspace",
      installation_id: "installation",
      telegram_user_id: "chat-user",
      discord_user_id: "chat-user",
    });
  });

  it("redeems once after explicit confirmation", async () => {
    await act(async () => {
      render(<BindPage token="example-token" />, { wrapper: Wrapper });
    });

    expect(redeemToken).not.toHaveBeenCalled();
    expect(screen.getByText(/run agents on your behalf/i)).toHaveTextContent(platform);
    fireEvent.click(screen.getByRole("button", { name: `Link ${platform} account` }));

    expect(await screen.findByText("Account linked")).toBeInTheDocument();
    expect(redeemToken).toHaveBeenCalledExactlyOnceWith("example-token");
  });

  it("waits for confirmation after sign-in", async () => {
    auth.user = null;
    auth.isLoading = true;
    const { rerender } = render(<BindPage token="example-token" />, { wrapper: Wrapper });
    const name = `Link ${platform} account`;
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();

    auth.isLoading = false;
    rerender(<BindPage token="example-token" />);
    expect(screen.getByRole("button", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();

    auth.user = { id: "member" };
    await act(async () => {
      rerender(<BindPage token="example-token" />);
    });

    expect(screen.getByRole("button", { name })).toBeInTheDocument();
    expect(redeemToken).not.toHaveBeenCalled();
  });

  it("requires fresh confirmation if the link changes during redemption", async () => {
    let finishFirstRequest!: (response: object) => void;
    redeemToken.mockImplementationOnce(
      () =>
        new Promise<object>((resolve) => {
          finishFirstRequest = resolve;
        }),
    );
    const { rerender } = render(<BindPage token="first-token" />, { wrapper: Wrapper });
    const name = `Link ${platform} account`;
    const confirm = screen.getByRole("button", { name });
    fireEvent.click(confirm);
    fireEvent.click(confirm);
    expect(redeemToken).toHaveBeenCalledExactlyOnceWith("first-token");
    expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();

    rerender(<BindPage token="new-token" />);
    await act(async () => {
      finishFirstRequest({
        workspace_id: "workspace",
        installation_id: "installation",
        telegram_user_id: "chat-user",
      discord_user_id: "chat-user",
      });
    });

    expect(screen.queryByText("Account linked")).not.toBeInTheDocument();
    expect(redeemToken).toHaveBeenCalledTimes(1);
    fireEvent.click(screen.getByRole("button", { name }));

    expect(await screen.findByText("Account linked")).toBeInTheDocument();
    expect(redeemToken).toHaveBeenLastCalledWith("new-token");
    expect(redeemToken).toHaveBeenCalledTimes(2);
  });
});
