package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// existingByName lists what the new workspace already has, so a resumed setup
// reuses it.
func (s *workspaceSetup) existingByName(ctx context.Context, path string) (map[string]string, error) {
	var rows []map[string]any
	if err := s.dst.GetJSON(ctx, path, &rows); err != nil {
		return nil, fmt.Errorf("list %s in the new workspace: %w", path, err)
	}
	byName := make(map[string]string, len(rows))
	for _, r := range rows {
		byName[strVal(r, "name")] = strVal(r, "id")
	}
	return byName, nil
}

func (s *workspaceSetup) mapID(from, to string) { s.ids = append(s.ids, from, to) }

// relink points mentions of copied skills, agents, and squads at their copies.
func (s *workspaceSetup) relink(text string) string {
	return strings.NewReplacer(s.ids...).Replace(text)
}

// setupAgentSkillIDs returns the enabled skills this account may read.
func setupAgentSkillIDs(agent map[string]any) (ids []string, unreadable int) {
	skills, _ := agent["skills"].([]any)
	for _, raw := range skills {
		sk, _ := raw.(map[string]any)
		if restricted, _ := sk["restricted"].(bool); restricted {
			unreadable++
		} else if enabled, ok := sk["enabled"].(bool); !ok || enabled {
			ids = append(ids, strVal(sk, "id"))
		}
	}
	return ids, unreadable
}

func (s *workspaceSetup) copySkills(ctx context.Context) error {
	existing, err := s.existingByName(ctx, "/api/skills")
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, a := range s.agents {
		ids, unreadable := setupAgentSkillIDs(a)
		if unreadable > 0 {
			s.followUp("agent %q: %d skill(s) you cannot read were not copied", strVal(a, "name"), unreadable)
		}
		for _, id := range ids {
			if seen[id] {
				continue
			}
			seen[id] = true
			var sk map[string]any
			if err := s.src.GetJSON(ctx, "/api/skills/"+url.PathEscape(id)+"?include=content", &sk); err != nil {
				return fmt.Errorf("read skill: %w", err)
			}
			name := strVal(sk, "name")
			if have, ok := existing[name]; ok {
				s.mapID(id, have)
				continue
			}
			body := map[string]any{"name": name}
			for _, key := range []string{"description", "content", "config", "files", "visibility"} {
				if v, ok := sk[key]; ok && v != nil {
					body[key] = v
				}
			}
			var created map[string]any
			if err := s.dst.PostJSON(ctx, "/api/skills", body, &created); err != nil {
				return fmt.Errorf("copy skill %q: %w", name, err)
			}
			s.mapID(id, strVal(created, "id"))
		}
	}
	return nil
}

func (s *workspaceSetup) copyAgents(ctx context.Context, runtimeIDs map[string]string) error {
	existing, err := s.existingByName(ctx, "/api/agents")
	if err != nil {
		return err
	}
	for _, a := range s.agents {
		name := strVal(a, "name")
		s.reportUncopied(a)
		if have, ok := existing[name]; ok {
			s.mapID(strVal(a, "id"), have)
			continue
		}
		var created map[string]any
		if err := s.dst.PostJSON(ctx, "/api/agents", s.agentBody(a, runtimeIDs), &created); err != nil {
			return fmt.Errorf("copy agent %q: %w", name, err)
		}
		s.mapID(strVal(a, "id"), strVal(created, "id"))
	}
	return nil
}

func (s *workspaceSetup) agentBody(a map[string]any, runtimeIDs map[string]string) map[string]any {
	body := map[string]any{"runtime_id": runtimeIDs[strVal(a, "runtime_id")]}
	for _, key := range []string{"name", "description", "instructions", "conversation_starters", "avatar_url", "model", "thinking_level", "service_tier"} {
		if v, ok := a[key]; ok && v != nil {
			body[key] = v
		}
	}
	if redacted, _ := a["custom_args_redacted"].(bool); !redacted {
		if args, ok := a["custom_args"].([]any); ok && len(args) > 0 {
			body["custom_args"] = args
		}
	}
	if v, ok := copiedAgentMaxConcurrentTasks(a["max_concurrent_tasks"]); ok {
		body["max_concurrent_tasks"] = v
	}
	// Named people are not members yet, so only workspace-wide access carries over.
	body["permission_mode"] = "private"
	targets, _ := a["invocation_targets"].([]any)
	for _, raw := range targets {
		if t, _ := raw.(map[string]any); strVal(t, "target_type") == "workspace" && strVal(a, "permission_mode") == "public_to" {
			body["permission_mode"] = "public_to"
			body["invocation_targets"] = []map[string]any{{"target_type": "workspace"}}
		}
	}
	ids, _ := setupAgentSkillIDs(a)
	for i, id := range ids {
		ids[i] = s.relink(id)
	}
	if len(ids) > 0 {
		body["skill_ids"] = ids
	}
	return body
}

func (s *workspaceSetup) reportUncopied(a map[string]any) {
	var missing []string
	if v, _ := a["has_custom_env"].(bool); v {
		missing = append(missing, "environment variables")
	}
	if v, _ := a["mcp_config_redacted"].(bool); v || a["mcp_config"] != nil {
		missing = append(missing, "MCP config")
	}
	if rc, _ := a["runtime_config"].(map[string]any); len(rc) > 0 {
		missing = append(missing, "runtime config")
	}
	if v, _ := a["custom_args_redacted"].(bool); v {
		missing = append(missing, "custom arguments")
	}
	if len(missing) > 0 {
		s.followUp("agent %q: set its %s again", strVal(a, "name"), strings.Join(missing, ", "))
	}
}

func (s *workspaceSetup) copySquads(ctx context.Context) error {
	existing, err := s.existingByName(ctx, "/api/squads")
	if err != nil {
		return err
	}
	for _, q := range s.squads {
		id, ok := existing[q.Name]
		if !ok {
			body := map[string]any{
				"name": q.Name, "description": q.Description, "instructions": s.relink(q.Instructions),
				"leader_id": s.relink(q.LeaderID), "avatar_url": q.AvatarURL,
			}
			if q.HandoffMode != "" {
				body["handoff_mode"] = q.HandoffMode
			}
			var created setupSquad
			if err := s.dst.PostJSON(ctx, "/api/squads", body, &created); err != nil {
				return fmt.Errorf("copy squad %q: %w", q.Name, err)
			}
			id = created.ID
		}
		s.mapID(q.ID, id)

		var have []setupSquadMember
		if err := s.dst.GetJSON(ctx, "/api/squads/"+id+"/members", &have); err != nil {
			return fmt.Errorf("read squad %q: %w", q.Name, err)
		}
		for _, m := range q.members {
			m.MemberID = s.relink(m.MemberID)
			if slices.ContainsFunc(have, func(h setupSquadMember) bool { return h.MemberID == m.MemberID }) {
				continue
			}
			if err := s.dst.PostJSON(ctx, "/api/squads/"+id+"/members", m, nil); err != nil {
				return fmt.Errorf("add a member to squad %q: %w", q.Name, err)
			}
		}
	}
	return nil
}

// relinkAgents runs last because agents can mention each other and their squads,
// so every new ID must exist first. Instructions without old IDs are untouched.
func (s *workspaceSetup) relinkAgents(ctx context.Context) error {
	for _, a := range s.agents {
		id := s.relink(strVal(a, "id"))
		var current map[string]any
		if err := s.dst.GetJSON(ctx, "/api/agents/"+id, &current); err != nil {
			return fmt.Errorf("read agent %q: %w", strVal(a, "name"), err)
		}
		before := strVal(current, "instructions")
		after := s.relink(before)
		if after == before {
			continue
		}
		if err := s.dst.PutJSON(ctx, "/api/agents/"+id, map[string]any{"instructions": after}, nil); err != nil {
			return fmt.Errorf("update mentions of agent %q: %w", strVal(a, "name"), err)
		}
	}
	return nil
}

func (s *workspaceSetup) runCheck(ctx context.Context) error {
	agentID := strVal(s.agents[0], "id")
	if len(s.squads) > 0 {
		agentID = s.squads[0].LeaderID
	}
	var issue map[string]any
	err := s.dst.PostJSON(ctx, "/api/issues", map[string]any{
		"project_id": nil, // Setup checks intentionally have no project.
		"title":      workspaceSetupCheckTitle, "description": workspaceSetupCheckPrompt, "status": "todo",
		"assignee_type": "agent", "assignee_id": s.relink(agentID), "allow_duplicate": true,
	}, &issue)
	if err != nil {
		return fmt.Errorf("create check issue: %w", err)
	}
	id, key := strVal(issue, "id"), strVal(issue, "identifier")
	for {
		if err := s.dst.GetJSON(ctx, "/api/issues/"+id, &issue); err != nil && ctx.Err() == nil {
			return fmt.Errorf("read check issue: %w", err)
		}
		switch status := strVal(issue, "status"); status {
		case "done", "in_review":
			// Anyone can move the issue; only the agent's comment proves it ran.
			ready, err := s.checkAnswered(ctx, id)
			if err != nil && ctx.Err() == nil {
				return fmt.Errorf("read check issue comments: %w", err)
			}
			if ready {
				return nil
			}
		case "blocked", "cancelled":
			return fmt.Errorf("check issue %s ended as %s; open it to see why", key, status)
		}
		if err := setupSleep(ctx); err != nil {
			return fmt.Errorf("check issue %s did not finish in time; open it to see the run", key)
		}
	}
}

func (s *workspaceSetup) checkAnswered(ctx context.Context, issueID string) (bool, error) {
	var comments []map[string]any
	err := s.dst.GetJSON(ctx, "/api/issues/"+issueID+"/comments", &comments)
	return slices.ContainsFunc(comments, func(c map[string]any) bool {
		return strVal(c, "author_type") == "agent" && strings.Trim(strVal(c, "content"), " \n*`.") == "READY"
	}), err
}
