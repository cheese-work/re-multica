package handler

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

func TestRuntimeArgs(t *testing.T) {
	enableAgentSecretsForTest(t, 0x52)
	a := dbfx.Runtime(t, "args-a", testutil.Cols{"provider": "codex"})
	b := dbfx.Runtime(t, "args-b", testutil.Cols{"provider": "codex"})
	id := dbfx.Agent(t, "args-switch", a)
	dbfx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id=$1`, id)
	dbfx.Cleanup(t, `DELETE FROM agent_runtime_move WHERE agent_id=$1`, id)
	dbfx.Cleanup(t, `DELETE FROM activity_log WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1`, id)
	first := []string{"--api-key", "fixture-first-0001"}
	second := []string{"--api-key", "fixture-second-0002"}
	masked := []string{"--api-key", "****"}
	patch := func(rt string, args []string, status int) {
		t.Helper()
		body := map[string]any{"runtime_id": rt}
		if args != nil {
			body["custom_args"] = args
		}
		testutil.Call(t, testHandler.UpdateAgent, withURLParam(newRequest(http.MethodPatch, "/api/agents/"+id, body), "id", id)).Want(status)
	}
	check := func(rt string, want []string) {
		t.Helper()
		agent := mustAgent(t, id)
		args, err := testHandler.agentCustomArgs(agent)
		if err != nil || uuidToString(agent.RuntimeID) != rt || !slices.Equal(args, want) {
			t.Errorf("wrong runtime or arguments after move to %s (got %d arguments, want %d)", rt, len(args), len(want))
		}
		if len(want) > 0 && (len(agent.CustomArgsSealed) == 0 || string(agent.CustomArgs) != "[]") {
			t.Fatal("expected sealed arguments")
		}
	}
	patch(a, first, 200)
	dbfx.Exec(t, `UPDATE agent SET runtime_id=NULL WHERE id=$1`, id)
	patch(a, nil, 200)
	check(a, first)
	// The unbind query must snapshot the current arguments and leave a fresh runtime empty.
	if _, err := testHandler.Queries.UnbindUserAgentsFromRuntime(t.Context(), mustTestUUID(t, a)); err != nil {
		t.Fatal(err)
	}
	patch(b, nil, 200)
	check(b, nil)
	patch(a, nil, 200)
	check(a, first)
	// A mask cannot be filled from the source, even on the same provider.
	pending := dbfx.Task(t, id, testutil.Cols{"runtime_id": a, "issue_id": dbfx.Issue(t, "argument rollback")})
	patch(b, masked, 400)
	if taskRuntimes(t, pending)[pending] != a {
		t.Fatal("rejected mask moved queued work")
	}
	check(a, first)
	patch(b, second, 200)
	if taskRuntimes(t, pending)[pending] != b {
		t.Fatal("retry left queued work behind")
	}
	patch(a, masked, 200)
	check(a, first)
	patch(b, nil, 200)
	check(b, second)
	var plain, sealed []byte
	dbfx.QueryRow(t, `SELECT custom_args,custom_args_sealed FROM agent_runtime_pool_member WHERE agent_id=$1 AND runtime_id=$2 AND position IS NULL`, id, a).Scan(&plain, &sealed)
	if string(plain) != "[]" || len(sealed) == 0 {
		t.Fatal("unlisted arguments must remain sealed")
	}
	order := runtimeOrderRequest(testUserID, http.MethodGet, id, nil)
	if order.Code != 200 || !strings.Contains(order.Body.String(), `"entries":[]`) {
		t.Fatal("switch created a fallback order")
	}
	patch(a, []string{}, 200)
	patch(b, nil, 200)
	check(b, second)
	patch(a, nil, 200)
	check(a, nil)
	if n := dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1`, id); n != 3 {
		t.Errorf("expected exactly three explicit edits, got %d audit rows", n)
	}
	if n := dbfx.Count(t, `SELECT count(*) FROM activity_log WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1 AND actor_type = 'member' AND actor_id = $2`, id, testUserID); n != 3 {
		t.Errorf("expected all edits to be attributed to the signed-in member, got %d", n)
	}
}

func TestRuntimeArgsOrder(t *testing.T) {
	enableAgentSecretsForTest(t, 0x36)
	a, owner, _ := runtimeVisibilityFixture(t)
	fx := testutil.New(testPool, testWorkspaceID, owner)
	b := fx.Runtime(t, "backup args", testutil.Cols{"owner_id": owner, "provider": "claude"})
	id := fx.Agent(t, "runtime args order", a, testutil.Cols{"owner_id": owner, "custom_args": []byte(`["--verbose"]`)})
	fx.Cleanup(t, `DELETE FROM agent_runtime_pool_member WHERE agent_id=$1`, id)
	fx.Cleanup(t, `DELETE FROM agent_runtime_move WHERE agent_id=$1`, id)
	fx.Cleanup(t, `DELETE FROM activity_log WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1`, id)
	secret := []string{"--api-key", "backup-fixture-0001"}
	save := func(entries ...RuntimeOrderEntry) {
		t.Helper()
		if entries == nil {
			entries = []RuntimeOrderEntry{}
		}
		w := runtimeOrderRequest(owner, http.MethodPut, id, entries)
		if w.Code != 200 || strings.Contains(w.Body.String(), secret[1]) {
			t.Fatalf("order rejected or unmasked (%d)", w.Code)
		}
	}
	move := func(rt string, want []string) {
		t.Helper()
		testutil.Call(t, testHandler.UpdateAgent, withURLParam(newRequestAs(owner, http.MethodPatch, "/api/agents/"+id, map[string]any{"runtime_id": rt}), "id", id)).Want(200)
		args, err := testHandler.agentCustomArgs(mustAgent(t, id))
		if err != nil || !slices.Equal(args, want) {
			t.Fatalf("incorrect arguments after switch to %s", rt)
		}
	}
	active := RuntimeOrderEntry{RuntimeID: a, KeepSettings: true}
	save(active, RuntimeOrderEntry{RuntimeID: b, CustomArgs: secret})
	move(b, secret)
	move(a, []string{"--verbose"})
	save()
	save(active, RuntimeOrderEntry{RuntimeID: b, KeepSettings: true, CustomArgs: []string{}})
	order, err := testHandler.runtimeOrder(t.Context(), mustAgent(t, id))
	if err != nil || len(order.Entries) != 2 || !slices.Equal(order.Entries[1].CustomArgs, secret) {
		t.Fatal("adding an unedited backup erased its saved arguments")
	}
	rotated := []string{"--api-key", "backup-fixture-0002"}
	save(active, RuntimeOrderEntry{RuntimeID: b, CustomArgs: rotated})
	save(active, RuntimeOrderEntry{RuntimeID: b, CustomArgs: rotated})
	save()
	move(b, rotated)
	if n := fx.Count(t, `SELECT count(*) FROM activity_log WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1`, id); n != 2 {
		t.Errorf("expected add and same-count edit only, got %d audit rows", n)
	}
	var details string
	fx.QueryRow(t, `SELECT details::text FROM activity_log
		WHERE action = 'agent_args_updated' AND details->>'agent_id' = $1 AND details->>'runtime_id' = $2
		AND actor_type = 'member' AND actor_id = $3 AND details->>'before_count' = '2' AND details->>'after_count' = '2'`, id, b, owner).Scan(&details)
	if strings.Contains(details, "backup-fixture") || strings.Contains(details, "--api-key") {
		t.Error("argument audit includes argument values")
	}
}
