package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/multica-ai/multica/server/internal/cli"
)

const (
	workspaceSetupCheckTitle  = "Workspace setup check"
	workspaceSetupCheckPrompt = "Post one comment that says exactly: READY\nThen set this issue to done. Do nothing else: no files, no other issues, no handoff."
)

var workspaceSetupPollInterval = 500 * time.Millisecond

var workspaceSetupCmd = &cobra.Command{
	Use:   "setup",
	Short: "Create a workspace with the agents, skills, and squads of an existing one",
	Long: `Create a ready-to-use workspace from one you own on the same server.

Before creating anything, setup checks that every agent's runtime is online and
yours. It then creates the workspace, copies the skills its agents use, the
agents (same machine, tool, and model), and the squads, and finally waits for
one agent to finish a small check issue.

Instructions and skill files are copied as written: review them first if other
people will join the new workspace. Environment variables, MCP configs, and
runtime configs are never copied; setup lists the agents that need them. The
workspace context is copied only with --copy-context.

If setup stops part-way, run the same command with --resume. Skills, agents,
and squads that already exist by name are kept, not duplicated.`,
	Example: `  multica workspace setup --from acme --name "Support Team" --slug support-team
  multica workspace setup --from acme --name "Support Team" --slug support-team --resume`,
	Args: cobra.NoArgs,
	RunE: runWorkspaceSetup,
}

func init() {
	workspaceCmd.AddCommand(workspaceSetupCmd)
	registerWorkspaceSetupFlags(workspaceSetupCmd)
}

func registerWorkspaceSetupFlags(cmd *cobra.Command) {
	cmd.Flags().String("from", "", "Workspace to copy from: ID, slug, or ID prefix (required)")
	cmd.Flags().String("name", "", "New workspace name (required)")
	cmd.Flags().String("slug", "", "New workspace slug (required, permanent)")
	cmd.Flags().String("issue-prefix", "", "Issue prefix (default: derived from the slug)")
	cmd.Flags().Bool("copy-context", false, "Also copy the source workspace context")
	cmd.Flags().StringSlice("exclude-agent", nil, "Agent name to leave out (repeatable)")
	cmd.Flags().Bool("resume", false, "Finish an earlier setup of the same slug")
	cmd.Flags().Bool("no-check", false, "Skip the check issue")
	cmd.Flags().Duration("timeout", 210*time.Second, "Time limit for the whole setup")
	cmd.Flags().String("output", "table", "Output format: table or json")
}

type setupRuntime struct {
	ID        string  `json:"id"`
	DaemonID  *string `json:"daemon_id"`
	Name      string  `json:"name"`
	Provider  string  `json:"provider"`
	Status    string  `json:"status"`
	OwnerID   *string `json:"owner_id"`
	ProfileID *string `json:"profile_id"`
}

type setupSquad struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	Instructions string  `json:"instructions"`
	HandoffMode  string  `json:"handoff_mode"`
	AvatarURL    *string `json:"avatar_url"`
	LeaderID     string  `json:"leader_id"`
	ArchivedAt   *string `json:"archived_at"`
	members      []setupSquadMember

	InstructionsRedacted bool `json:"instructions_redacted"`
}

type setupSquadMember struct {
	MemberType string `json:"member_type"`
	MemberID   string `json:"member_id"`
	Role       string `json:"role"`
}

type setupStep struct {
	Step    string  `json:"step"`
	Seconds float64 `json:"seconds"`
}

type setupResult struct {
	WorkspaceID string      `json:"workspace_id"`
	Slug        string      `json:"slug"`
	Steps       []setupStep `json:"steps"`
	FollowUps   []string    `json:"follow_ups"`
}

// workspaceSetup holds one run. src and dst are the same account pointed at
// the source and the new workspace.
type workspaceSetup struct {
	src, dst *cli.APIClient
	userID   string
	progress io.Writer
	started  time.Time
	result   setupResult

	agents   []map[string]any
	squads   []setupSquad
	runtimes map[string]setupRuntime // source runtime ID -> runtime

	ids []string // old, new ID pairs for strings.NewReplacer
}

func runWorkspaceSetup(cmd *cobra.Command, _ []string) error {
	if err := requireHumanLocalCommand("workspace setup"); err != nil {
		return err
	}
	from, _ := cmd.Flags().GetString("from")
	name, _ := cmd.Flags().GetString("name")
	slug, _ := cmd.Flags().GetString("slug")
	name, slug = strings.TrimSpace(name), strings.ToLower(strings.TrimSpace(slug))
	if strings.TrimSpace(from) == "" || name == "" || slug == "" {
		return errors.New("--from, --name, and --slug are required")
	}
	timeout, _ := cmd.Flags().GetDuration("timeout")
	if timeout <= 0 {
		return errors.New("--timeout must be positive")
	}
	client, err := newAPIClient(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	src, dst := *client, *client
	s := &workspaceSetup{src: &src, dst: &dst, progress: os.Stderr, started: time.Now(), runtimes: map[string]setupRuntime{}, result: setupResult{FollowUps: []string{}}}
	exclude, _ := cmd.Flags().GetStringSlice("exclude-agent")
	resume, _ := cmd.Flags().GetBool("resume")
	existing, err := s.loadSource(ctx, from, slug, resume, exclude)
	if err != nil {
		return err
	}
	s.done("source checked")

	if err := s.build(ctx, cmd, name, slug, existing); err != nil {
		if s.dst.WorkspaceID == "" {
			return err
		}
		return fmt.Errorf("%w\nThe workspace %q is not finished. Fix the cause, then run the same command with --resume", err, slug)
	}

	if output, _ := cmd.Flags().GetString("output"); output == "json" {
		return cli.PrintJSON(os.Stdout, s.result)
	}
	fmt.Printf("Workspace ready: %s (%s)\n", name, slug)
	for _, f := range s.result.FollowUps {
		fmt.Printf("To do: %s\n", f)
	}
	return nil
}

func (s *workspaceSetup) build(ctx context.Context, cmd *cobra.Command, name, slug string, existing workspaceSummary) error {
	if existing.ID == "" {
		body := map[string]any{"name": name, "slug": slug}
		if v, _ := cmd.Flags().GetString("issue-prefix"); v != "" {
			body["issue_prefix"] = v
		}
		if copyContext, _ := cmd.Flags().GetBool("copy-context"); copyContext {
			var ws map[string]any
			if err := s.src.GetJSON(ctx, "/api/workspaces/"+s.src.WorkspaceID, &ws); err != nil {
				return fmt.Errorf("read source workspace: %w", err)
			}
			body["context"] = strVal(ws, "context")
		}
		if err := s.dst.PostJSON(ctx, "/api/workspaces", body, &existing); err != nil {
			return fmt.Errorf("create workspace: %w", err)
		}
	}
	s.dst.WorkspaceID = existing.ID
	s.result.WorkspaceID, s.result.Slug = existing.ID, slug
	s.done("workspace created")

	runtimeIDs, err := s.waitForRuntimes(ctx)
	if err != nil {
		return err
	}
	s.done("runtimes online")
	if err := s.copySkills(ctx); err != nil {
		return err
	}
	if err := s.copyAgents(ctx, runtimeIDs); err != nil {
		return err
	}
	if err := s.copySquads(ctx); err != nil {
		return err
	}
	if err := s.relinkAgents(ctx); err != nil {
		return err
	}
	s.done("skills, agents, and squads copied")

	if noCheck, _ := cmd.Flags().GetBool("no-check"); noCheck {
		return nil
	}
	if err := s.runCheck(ctx); err != nil {
		return err
	}
	s.done("check issue finished")
	return nil
}

func (s *workspaceSetup) done(step string) {
	seconds := time.Since(s.started).Seconds()
	s.result.Steps = append(s.result.Steps, setupStep{Step: step, Seconds: seconds})
	fmt.Fprintf(s.progress, "%6.1fs  %s\n", seconds, step)
}

func (s *workspaceSetup) followUp(format string, args ...any) {
	s.result.FollowUps = append(s.result.FollowUps, fmt.Sprintf(format, args...))
}

// loadSource reads everything setup will copy and rejects any problem it can
// see, so a predictable failure never leaves a half-built workspace. It returns
// the workspace to continue when resuming.
func (s *workspaceSetup) loadSource(ctx context.Context, from, slug string, resume bool, exclude []string) (workspaceSummary, error) {
	none := workspaceSummary{}
	s.src.WorkspaceID, s.dst.WorkspaceID = "", ""
	var workspaces []workspaceSummary
	if err := s.src.GetJSON(ctx, "/api/workspaces", &workspaces); err != nil {
		return none, fmt.Errorf("list workspaces: %w", err)
	}
	source, err := resolveWorkspaceByIDOrSlug(workspaces, from)
	if err != nil {
		return none, err
	}
	var existing workspaceSummary
	for _, ws := range workspaces {
		if strings.EqualFold(ws.Slug, slug) {
			existing = ws
		}
	}
	switch {
	case existing.ID == source.ID:
		return none, errors.New("--slug must differ from the source workspace")
	case existing.ID != "" && !resume:
		return none, fmt.Errorf("workspace %q already exists; choose another --slug, or pass --resume if an earlier setup created it", slug)
	case existing.ID == "" && resume:
		return none, fmt.Errorf("no workspace %q to resume; run without --resume", slug)
	}
	s.src.WorkspaceID = source.ID

	var me struct {
		ID string `json:"id"`
	}
	if err := s.src.GetJSON(ctx, "/api/me", &me); err != nil {
		return none, fmt.Errorf("read account: %w", err)
	}
	s.userID = me.ID

	if err := s.loadAgents(ctx, exclude); err != nil {
		return none, err
	}
	return existing, s.loadSquads(ctx)
}

func (s *workspaceSetup) loadAgents(ctx context.Context, exclude []string) error {
	var list []map[string]any
	if err := s.src.GetJSON(ctx, "/api/agents", &list); err != nil {
		return fmt.Errorf("list source agents: %w", err)
	}
	unmatched := slices.Clone(exclude)
	names := map[string]bool{}
	for _, a := range list {
		name := strVal(a, "name")
		if slices.Contains(exclude, name) {
			unmatched = slices.DeleteFunc(unmatched, func(n string) bool { return n == name })
			continue
		}
		if strVal(a, "archived_at") != "" || strVal(a, "system_key") != "" {
			continue
		}
		if names[name] {
			return fmt.Errorf("two source agents are named %q; rename one, because setup matches agents by name", name)
		}
		names[name] = true
		var full map[string]any
		if err := s.src.GetJSON(ctx, "/api/agents/"+strVal(a, "id"), &full); err != nil {
			return fmt.Errorf("read agent %q: %w", name, err)
		}
		s.agents = append(s.agents, full)
	}
	if len(unmatched) > 0 {
		return fmt.Errorf("--exclude-agent: no agent named %s", strings.Join(unmatched, ", "))
	}
	if len(s.agents) == 0 {
		return errors.New("the source workspace has no agents to copy")
	}

	var runtimes []setupRuntime
	if err := s.src.GetJSON(ctx, "/api/runtimes", &runtimes); err != nil {
		return fmt.Errorf("list source runtimes: %w", err)
	}
	for _, rt := range runtimes {
		s.runtimes[rt.ID] = rt
	}
	var problems []string
	for _, a := range s.agents {
		if problem := s.runtimeProblem(a); problem != "" {
			problems = append(problems, fmt.Sprintf("  %s: %s", strVal(a, "name"), problem))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("nothing was created. Fix these agents, or leave them out with --exclude-agent:\n%s", strings.Join(problems, "\n"))
	}
	return nil
}

// runtimeProblem explains why an agent's runtime cannot appear in the new
// workspace: only this account's own machines join a workspace it creates.
func (s *workspaceSetup) runtimeProblem(agent map[string]any) string {
	rt, ok := s.runtimes[strVal(agent, "runtime_id")]
	switch {
	case !ok:
		return "has no runtime you can use; choose one in the agent's settings"
	case rt.DaemonID == nil || rt.OwnerID == nil || *rt.OwnerID != s.userID:
		return fmt.Sprintf("runtime %q does not belong to a daemon you own", rt.Name)
	case rt.ProfileID != nil:
		return fmt.Sprintf("runtime %q is a custom profile, which exists only in the source workspace", rt.Name)
	case rt.Status != "online":
		return fmt.Sprintf("runtime %q is offline; run 'multica daemon start' on that machine", rt.Name)
	}
	return ""
}

func (s *workspaceSetup) loadSquads(ctx context.Context) error {
	var list []setupSquad
	if err := s.src.GetJSON(ctx, "/api/squads", &list); err != nil {
		return fmt.Errorf("list source squads: %w", err)
	}
	copied := map[string]bool{}
	for _, a := range s.agents {
		copied[strVal(a, "id")] = true
	}
	for _, q := range list {
		if q.ArchivedAt != nil {
			continue
		}
		if !copied[q.LeaderID] {
			s.followUp("squad %q was not copied, because its leader was not", q.Name)
			continue
		}
		if q.InstructionsRedacted {
			return fmt.Errorf("squad %q: instructions are hidden; copying requires permission to read them", q.Name)
		}
		var members []setupSquadMember
		if err := s.src.GetJSON(ctx, "/api/squads/"+q.ID+"/members", &members); err != nil {
			return fmt.Errorf("read squad %q: %w", q.Name, err)
		}
		for _, m := range members {
			if (m.MemberType == "agent" && copied[m.MemberID]) || (m.MemberType == "member" && m.MemberID == s.userID) {
				q.members = append(q.members, m)
			}
		}
		if skipped := len(members) - len(q.members); skipped > 0 {
			s.followUp("squad %q: %d member(s) were not copied", q.Name, skipped)
		}
		s.squads = append(s.squads, q)
	}
	return nil
}

func setupRuntimeKey(rt setupRuntime) string {
	if rt.DaemonID == nil || rt.ProfileID != nil {
		return ""
	}
	return *rt.DaemonID + "/" + rt.Provider
}

// waitForRuntimes maps each source runtime to the row the same daemon registers
// in the new workspace. The server tells daemons about a new workspace, so this
// normally takes seconds.
func (s *workspaceSetup) waitForRuntimes(ctx context.Context) (map[string]string, error) {
	needed := map[string]setupRuntime{}
	for _, a := range s.agents {
		id := strVal(a, "runtime_id")
		needed[id] = s.runtimes[id]
	}
	for {
		var rows []setupRuntime
		if err := s.dst.GetJSON(ctx, "/api/runtimes", &rows); err != nil && ctx.Err() == nil {
			return nil, fmt.Errorf("list new runtimes: %w", err)
		}
		online := map[string]string{}
		for _, rt := range rows {
			if key := setupRuntimeKey(rt); key != "" && rt.Status == "online" {
				online[key] = rt.ID
			}
		}
		mapped := map[string]string{}
		var missing []string
		for id, rt := range needed {
			if newID, ok := online[setupRuntimeKey(rt)]; ok {
				mapped[id] = newID
			} else {
				missing = append(missing, rt.Name)
			}
		}
		if len(missing) == 0 {
			return mapped, nil
		}
		if err := setupSleep(ctx); err != nil {
			slices.Sort(missing)
			return nil, fmt.Errorf("timed out waiting for runtimes: %s. Restart the daemon on those machines", strings.Join(missing, ", "))
		}
	}
}

func setupSleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(workspaceSetupPollInterval):
		return nil
	}
}
