import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api } from "../api";
import type { SkillSummary, SkillVisibility } from "../types";
import { skillDetailOptions, skillVersionsOptions, workspaceKeys } from "../workspace/queries";

export interface SkillAccessChange {
  skillId: string;
  visibility: SkillVisibility;
  /** Ignored for "workspace", which clears the list. */
  visibleTo: string[];
}

/**
 * Saves only access fields, leaving any content draft untouched. Updates
 * viewer-specific caches from the response.
 */
export function useUpdateSkillAccess(wsId: string) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ skillId, visibility, visibleTo }: SkillAccessChange) =>
      api.updateSkill(skillId, {
        visibility,
        visible_to: visibility === "members" ? visibleTo : [],
      }),
    onSuccess: async (skill) => {
      const queryKey = skillDetailOptions(wsId, skill.id).queryKey;
      if (!("name" in skill)) {
        await qc.cancelQueries({ queryKey });
        // Publish the denied state to mounted observers before evicting history.
        qc.setQueryData(queryKey, null);
        qc.removeQueries({ queryKey: skillVersionsOptions(wsId, skill.id).queryKey });
        return;
      }
      qc.setQueryData(queryKey, skill);
      qc.setQueryData<SkillSummary[]>(workspaceKeys.skills(wsId), (list) =>
        list?.map((item) =>
          item.id === skill.id
            ? { ...item, visibility: skill.visibility, visible_to: skill.visible_to }
            : item,
        ),
      );
    },
    onSettled: (skill) => {
      if (skill && !("name" in skill)) return;
      qc.invalidateQueries({ queryKey: workspaceKeys.skills(wsId), exact: true });
      qc.invalidateQueries({ queryKey: workspaceKeys.agents(wsId) });
    },
  });
}
