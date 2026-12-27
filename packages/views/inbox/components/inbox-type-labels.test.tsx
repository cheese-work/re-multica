import { act, renderHook } from "@testing-library/react";
import { createInstance } from "i18next";
import { I18nextProvider } from "react-i18next";
import { expect, it } from "vitest";
import en from "../../locales/en/inbox.json";
import zh from "../../locales/zh-Hans/inbox.json";
import { useTypeLabels } from "./inbox-detail-label";

it("returns every inbox label through real i18next and updates on language change", async () => {
  const i18n = createInstance();
  await i18n.init({ lng: "en", fallbackLng: "en", resources: { en: { inbox: en }, "zh-Hans": { inbox: zh } } });
  const { result } = renderHook(() => useTypeLabels(), {
    wrapper: ({ children }) => <I18nextProvider i18n={i18n}>{children}</I18nextProvider>,
  });
  expect(result.current).toEqual(en.types);
  await act(async () => { await i18n.changeLanguage("zh-Hans"); });
  expect(result.current).toEqual(zh.types);
});
