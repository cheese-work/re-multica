import { I18nProvider } from "@multica/core/i18n/react";
import common from "../../locales/en/common.json";
import modals from "../../locales/en/modals.json";
import projects from "../../locales/en/projects.json";
import settings from "../../locales/en/settings.json";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { ApiClient, setApiInstance } from "@multica/core/api";
const api = new ApiClient("https://api.example.test");
import { RepoProject } from "./repo-project";

const { push, move } = vi.hoisted(() => ({ push: vi.fn(), move: vi.fn() }));
vi.mock("../../navigation", () => ({ useNavigation: () => ({ push }) }));
vi.mock("@multica/core/hooks", () => ({ useWorkspaceId: () => "w" }));
vi.mock("@multica/core/paths", () => ({ useWorkspacePaths: () => ({ projectDetail: (id: string) => "/w/projects/" + id }) }));
vi.mock("../../extensions/project-folders", () => ({ useProjectFolders: () => ({
  folders: [{ id: "team", name: "Paperkite Labs" }], labels: { group: "Folder", noFolder: "No folder" }, canFile: true, moveProject: move,
}) }));
const url = "https://github.com/paperkite-labs/beacon-api";
const project = { id: "p", title: "Beacon API", repo: "paperkite-labs/beacon-api", linked: true };
function setup() {
  const user = userEvent.setup();
  render(<I18nProvider locale="en" resources={{ en: { common, projects, modals, settings } }}><QueryClientProvider client={new QueryClient()}>
    <RepoProject url={url} path="paperkite-labs/beacon-api" close={vi.fn()} />
  </QueryClientProvider></I18nProvider>);
  return user;
}
beforeEach(() => {
  vi.restoreAllMocks();
  setApiInstance(api);
  vi.clearAllMocks();
});
it("prefills and edits the name, files only a new project and opens Overview", async () => {
  vi.spyOn(api, "repositoryProjects").mockResolvedValue([]);
  const create = vi.spyOn(api, "createProject").mockResolvedValue({ id: "p" } as never);
  const user = setup();
  const name = await screen.findByLabelText("Project title");
  expect(name).toHaveValue("Beacon API");
  expect(screen.getByRole("combobox")).toHaveValue("team");
  await user.clear(name);
  await user.type(name, "Beacon Service");
  await user.dblClick(screen.getByRole("button", { name: "Create project" }));
  expect(create).toHaveBeenCalledTimes(1);
  expect(create).toHaveBeenCalledWith(expect.objectContaining({ title: "Beacon Service", resources: [{ resource_type: "github_repo", resource_ref: { url } }] }));
  expect(move).toHaveBeenCalledWith("p", "team");
  expect(push).toHaveBeenCalledWith("/w/projects/p?tab=overview");
});
it("reconciles a lost response without refiling or writing twice", async () => {
  vi.spyOn(api, "repositoryProjects").mockResolvedValueOnce([]).mockResolvedValue([project]);
  const create = vi.spyOn(api, "createProject").mockRejectedValue(new Error("offline"));
  const user = setup();
  await user.click(await screen.findByRole("button", { name: "Create project" }));
  await vi.waitFor(() => expect(push).toHaveBeenCalledWith("/w/projects/p?tab=overview"));
  expect(move).not.toHaveBeenCalled();
  expect(create).toHaveBeenCalledTimes(1);
});
it("offers several links without creating", async () => {
  vi.spyOn(api, "repositoryProjects").mockResolvedValue([project, { ...project, id: "q", title: "Beacon QA" }]);
  const user = setup();
  await user.click(await screen.findByRole("button", { name: /Beacon QA/ }));
  expect(push).toHaveBeenCalledWith("/w/projects/q?tab=overview");
});
it("preserves the project with the same name and a different repo", async () => {
  vi.spyOn(api, "repositoryProjects").mockResolvedValue([{ ...project, linked: false, repo: "paperkite-labs/web" }]);
  const user = setup();
  expect(await screen.findByRole("button", { name: /paperkite-labs\/web/ })).toBeVisible();
  expect(screen.getByRole("button", { name: "Create project" })).toBeDisabled();
  await user.type(screen.getByLabelText("Project title"), " QA");
  expect(screen.getByRole("button", { name: "Create project" })).toBeEnabled();
});
