import { useMutation } from "@tanstack/react-query";
import { api } from "@multica/core/api";
import { useWorkspaceId } from "@multica/core/hooks";
import { useWorkspacePaths } from "@multica/core/paths";
import { Button } from "@multica/ui/components/ui/button";
import { cn } from "@multica/ui/lib/utils";
import { useT } from "../../i18n";
import { useNavigation } from "../../navigation";

export function canVerifyRepoCheckout(url: string) {
  return /^(?:https?:\/\/|ssh:\/\/git@|git@)github\.com[:/]/i.test(url);
}

export function RepoCheckout({ projectId, resourceId }: { projectId: string; resourceId: string }) {
  const workspaceId = useWorkspaceId();
  const { t } = useT("projects");
  const paths = useWorkspacePaths();
  const nav = useNavigation();
  const verify = useMutation({
    mutationFn: () => api.repositoryCheckout(projectId, resourceId, { workspaceId }),
    networkMode: "always",
    retry: false,
  });
  const status = verify.data;
  const settingsSection = status === "workspace" ? "repositories" : status === "github" ? "github" : null;

  return (
    <div className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1">
      <span
        role="status"
        className={cn(
          "min-w-0 text-right text-caption text-muted-foreground",
          (settingsSection || verify.isError || status === "pending") && "w-full",
        )}
      >
        {verify.isPending ? t(($) => $.resources.checking)
          : verify.isError ? t(($) => $.resources.unknown)
          : status === "pending" ? t(($) => $.resources.pending)
          : status === "workspace" ? t(($) => $.resources.import_repo)
          : status === "github" ? t(($) => $.resources.configure)
          : status === "readable" ? t(($) => $.resources.verified)
          : t(($) => $.resources.unchecked)}
      </span>
      {settingsSection && (
        <Button
          variant="outline"
          size="sm"
          className="[@media(pointer:coarse)]:min-h-11"
          onClick={() => nav.push(paths.settings() + "?tab=code&section=" + settingsSection)}
        >
          {t(($) => $.resources.admin)}
        </Button>
      )}
      <Button
        variant="outline"
        size="sm"
        className="[@media(pointer:coarse)]:min-h-11"
        disabled={verify.isPending}
        onClick={() => verify.mutate()}
      >
        {t(($) => $.resources.verify)}
      </Button>
    </div>
  );
}
