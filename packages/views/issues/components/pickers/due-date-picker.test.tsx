import { expect, it, vi } from "vitest";
import { screen } from "@testing-library/react";
import { renderWithI18n } from "../../../test/i18n";
import { DueDatePicker } from "./due-date-picker";

it("shows a timed issue deadline with the local time", () => {
  const dueDate = new Date(2099, 0, 10, 13, 5).toISOString();
  renderWithI18n(<DueDatePicker dueDate={dueDate} onUpdate={vi.fn()} />);
  expect(screen.getByText(/Jan 10.*01:05 PM/)).toBeInTheDocument();
});

it("keeps an all-day deadline independent of the local timezone", () => {
  renderWithI18n(<DueDatePicker dueDate="2099-01-10" onUpdate={vi.fn()} />);
  expect(screen.getByText("Jan 10")).toBeInTheDocument();
});
