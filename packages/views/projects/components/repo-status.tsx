import { useMutation } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { useModalStore } from "@multica/core/modals";
import { Button } from "@multica/ui/components/ui/button";
import { useProjectFolders } from "../../extensions/project-folders";
import { useT } from "../../i18n";
import { useNavigation } from "../../navigation";
import { repoShortLabel } from "../../common/github-url";

type Source = { id: string; resource_ref: { url: string } };

function Checkout({ projectId, repo }: { projectId: string; repo: Source }) {
  const ws = useWorkspaceId();
  const { t } = useT("projects");
  const paths = useWorkspacePaths();
  const nav = useNavigation();
  const verify = useMutation({
    mutationFn: () => api.repositoryCheckout(projectId, repo.id, { workspaceId: ws }),
    networkMode: "always", retry: false,
  });
  const status = verify.data;
  const recovery = status === "workspace" || status === "github";
  return <div className="flex flex-wrap items-center gap-2">
    <span className="break-all">{repoShortLabel(repo.resource_ref.url)} · {t($ => $.resources.attached_badge)}</span>
    <Button className="min-h-11" variant="outline" disabled={verify.isPending} onClick={() => verify.mutate()}>
      {t($ => $.resources.verify)}
    </Button>
    <span role="status">
      {verify.isPending ? t($ => $.resources.checking) : verify.isError ? t($ => $.resources.unknown)
        : status === "pending" ? t($ => $.resources.pending)
        : status === "workspace" ? t($ => $.resources.import_repo)
        : status === "github" ? t($ => $.resources.configure)
        : status === "readable" ? t($ => $.resources.verified) : t($ => $.resources.unchecked)}
    </span>
    {recovery && <Button variant="outline" className="min-h-11" onClick={() => nav.push(paths.settings() + "?tab=code&section=" + (status === "workspace" ? "repositories" : "github"))}>
      {t($ => $.resources.admin)}
    </Button>}
  </div>;
}

export function RepoStatus({ projectId, repos }: { projectId: string; repos: Source[] }) {
  const { t } = useT("projects");
  const folders = useProjectFolders(useWorkspaceId());
  const open = useModalStore(s => s.open);
  return <div className="grid gap-2 text-body">
    <Button variant="outline" className="min-h-11 justify-self-start" onClick={() => open("create-issue", { project_id: projectId })}>
      {t($ => $.workbench.new_issue)}
    </Button>
    {repos.map(repo => <Checkout key={repo.id + repo.resource_ref.url} projectId={projectId} repo={repo} />)}
    {folders.canFile ? <label>{folders.labels.group}
      <select className="block min-h-11 w-full rounded-md border bg-background" value={folders.folderOf.get(projectId) ?? ""}
        onChange={e => folders.moveProject(projectId, e.target.value || null)}>
        <option value="">{folders.labels.noFolder}</option>
        {folders.folders.map(f => <option key={f.id} value={f.id}>{f.name}</option>)}
      </select>
    </label> : <p>{t($ => $.resources.unfiled)}</p>}
  </div>;
}
