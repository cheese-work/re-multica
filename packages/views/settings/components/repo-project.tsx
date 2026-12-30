import { useT } from "../../i18n";
import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { useCreateProject } from "@multica/core/projects/mutations";
import { Button } from "@multica/ui/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@multica/ui/components/ui/dialog";
import { Input } from "@multica/ui/components/ui/input";
import { useProjectFolders } from "../../extensions/project-folders";
import { useNavigation } from "../../navigation";

const words = (name: string) => name.replace(/[-_.]+/g, " ").trim();
const key = (name: string) => words(name).toLowerCase();

export function RepoProject({ url, path, close }: { url: string; path: string; close: () => void }) {
  const { t } = useT("modals");
  const { t: settings } = useT("settings");
  const { t: common } = useT("common");
  const { t: projects } = useT("projects");
  const ws = useWorkspaceId();
  const paths = useWorkspacePaths();
  const navigation = useNavigation();
  const folders = useProjectFolders(ws);
  const [owner, repo] = path.split("/");
  const [title, setTitle] = useState(() => words(repo!).replace(/\b\w/g, c => c.toUpperCase()).replace(/\bApi\b/g, "API"));
  const [choice, setChoice] = useState<string>();
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState(false);
  const submitting = useRef(false);
  const create = useCreateProject();
  const lookup = useQuery({
    queryKey: ["repository-projects", ws, url],
    queryFn: () => api.repositoryProjects(url, { workspaceId: ws }),
    gcTime: 0, refetchOnWindowFocus: false, retry: false, networkMode: "always",
  });
  const open = (id: string) => {
    close();
    navigation.push(paths.projectDetail(id) + "?tab=overview");
  };
  const linked = lookup.data?.filter(p => p.linked) ?? [];
  const single = linked.length === 1 ? linked[0]!.id : undefined;
  useEffect(() => {
    if (single && !busy && lookup.isSuccess && !lookup.isFetching) {
      close();
      navigation.push(paths.projectDetail(single) + "?tab=overview");
    }
  }, [single, busy, lookup.isSuccess, lookup.isFetching, close, navigation, paths]);
  const conflicts = lookup.data?.filter(p => p.title.trim().toLowerCase() === title.trim().toLowerCase()) ?? [];
  const matches = linked.length ? linked : conflicts;
  const suggested = folders.folders.filter(f => key(f.name) === key(owner!));
  const folder = choice ?? (suggested.length === 1 ? suggested[0]!.id : "");
  const invalid = !title.trim() || conflicts.length > 0;
  const ready = lookup.isSuccess && !lookup.isFetching;

  async function submit() {
    if (submitting.current || !ready || invalid || linked.length) return;
    submitting.current = true;
    setBusy(true);
    try {
      const project = await create.mutateAsync({
        title: title.trim(), from_repository: true,
        resources: [{ resource_type: "github_repo", resource_ref: { url } }],
      });
      if (!project.id) throw new Error("Missing project");
      if (folder && folders.canFile) folders.moveProject(project.id, folder);
      open(project.id);
    } catch (error) {
      const result = await lookup.refetch();
      const found = result.data?.filter(p => p.linked);
      if (result.isSuccess && found?.length === 1) return open(found[0]!.id);
      setNotice(error instanceof Error ? error.message : t($ => $.create_project.toast_failed));
      submitting.current = false;
      setBusy(false);
    }
  }

  return (
    <Dialog open onOpenChange={next => { if (!next && !busy) close(); }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{linked.length ? settings($ => $.private_projects.open) : t($ => $.create_project.submit)}</DialogTitle>
          <DialogDescription className="break-all">{path}</DialogDescription>
        </DialogHeader>
        {lookup.isError ? <>
          <p role="alert">{t($ => $.create_project.lookup_failed)}</p>
          <Button onClick={() => void lookup.refetch()}>{projects($ => $.access.retry)}</Button>
        </> : !ready || !!single ? <p role="status">{common($ => $.loading)}</p> : <>
          {matches.length > 0 && <div className="grid min-w-0 gap-2">
            {!linked.length && <p role="alert">{t($ => $.create_project.name_taken)}</p>}
            {matches.map(p => <Button key={p.id} variant="outline" className="h-auto min-h-11 whitespace-normal break-all" onClick={() => open(p.id)}>
              {p.title} {p.repo || p.id}
            </Button>)}
          </div>}
          {!linked.length && <form className="grid gap-4" onSubmit={e => { e.preventDefault(); void submit(); }}>
            <p>{t($ => $.create_project.repos_ref_default)} · {projects($ => $.access.workspace)}</p>
            <label>{t($ => $.create_project.title_placeholder)}<Input className="min-h-11" disabled={busy} required value={title} aria-invalid={invalid} onChange={e => setTitle(e.target.value)} /></label>
            {folders.canFile ? <label>{folders.labels.group}
              <select disabled={busy} className="block min-h-11 w-full rounded-md border bg-background" value={folder} onChange={e => setChoice(e.target.value)}>
                <option value="">{folders.labels.noFolder}</option>
                {folders.folders.map(f => <option key={f.id} value={f.id}>{f.name}</option>)}
              </select>
            </label> : <p>{t($ => $.create_project.unfiled)}</p>}
            {notice && <p role="alert">{notice}</p>}
            <DialogFooter>
              <Button type="button" className="min-h-11" variant="outline" disabled={busy} onClick={close}>{common($ => $.cancel)}</Button>
              <Button type="submit" className="min-h-11" disabled={busy || invalid}>{busy ? t($ => $.create_project.submitting) : t($ => $.create_project.submit)}</Button>
            </DialogFooter>
          </form>}
        </>}
      </DialogContent>
    </Dialog>
  );
}
