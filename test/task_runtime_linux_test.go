package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/internal/hostexec"
	"github.com/Autumn-27/artex/internal/project"
	rt "github.com/Autumn-27/artex/internal/runtime"
	"github.com/Autumn-27/norma/tool"
)

func TestTaskRuntimeHostCommand(t *testing.T) {
	work := filepath.Join(t.TempDir(), "space 中文")
	check(t, os.Mkdir(work, 0700))
	t.Setenv("CTFAGENT_TEST_HOST_TOKEN", "fixture-secret")
	// Exercise the same non-Bash launch path used by stdio tools.
	cmd, err := hostexec.Command(t.Context(), work, "sh", "-c", `set -e
test -z "$CTFAGENT_TEST_HOST_TOKEN"
test "$PWD" = "$CTF_WORK_DIR"
test -w "$TMPDIR"
test -c /dev/null
grep -Eq '^CapEff:[[:space:]]*0+$' /proc/self/status
grep -Eq '^CapAmb:[[:space:]]*0+$' /proc/self/status
read -r line
printf '%s:%s:%s' "$(id -u)" "$1" "$line"
`, "check", "argument with spaces")
	check(t, err)
	cmd.Stdin = strings.NewReader("hello\n")
	out, err := cmd.CombinedOutput()
	if err != nil || string(out) != fmt.Sprintf("%d:argument with spaces:hello", os.Getuid()) {
		t.Fatalf("stdio command: %v: %q", err, out)
	}
	link := filepath.Join(t.TempDir(), "alias")
	check(t, os.Symlink(work, link))
	if _, err = hostexec.Command(t.Context(), link, "true"); err == nil {
		t.Fatal("accepted symlink as writable root")
	}
}

func TestTaskRuntimePrivateDirs(t *testing.T) {
	base := t.TempDir()
	// Exercise /tmp even when the normal Go test root is inside /tmp.
	if strings.HasPrefix(base, "/tmp/") {
		var err error
		base, err = os.MkdirTemp("/var/tmp", "ctf-runtime-")
		check(t, err)
		defer os.RemoveAll(base)
	}
	work := filepath.Join(base, "session")
	other := filepath.Join(base, "other")
	check(t, os.Mkdir(work, 0700))
	check(t, os.Mkdir(other, 0700))
	run := func(dir, script string) {
		t.Helper()
		cmd, err := hostexec.Command(t.Context(), dir, "sh", "-ec", script)
		check(t, err)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("session runtime: %v: %s", err, out)
		}
	}
	const write = `
test "$HOME" -ef "$PWD/.home"
test /tmp -ef "$TMPDIR"
test ! -w "$PWD/.."
if [ "$PWD" != "${PWD#/var/tmp/}" ]; then test -w "$PWD"; else test /var/tmp -ef "$PWD/.var-tmp"; fi
if [ -d "/run/user/$(id -u)" ]; then test "/run/user/$(id -u)" -ef "$XDG_RUNTIME_DIR"; fi
for d in "$HOME" /tmp "$XDG_RUNTIME_DIR"; do
    test ! -e "$d/fixture"
    printf '%s' "$PWD" > "$d/fixture"
done`
	run(work, write)
	run(other, write)
	run(work, `for d in "$HOME" /tmp "$XDG_RUNTIME_DIR"; do test "$(cat "$d/fixture")" = "$PWD"; done`)
	check(t, os.Symlink(other, filepath.Join(base, ".run")))
	cmd, err := hostexec.Command(t.Context(), base, "true")
	check(t, err)
	if err = cmd.Run(); err == nil {
		t.Fatal("accepted a symlink as a runtime directory")
	}
}

// Keep the SDK turn alive for tool calls. Completing one solver turn allows
// the next one to open against the same persistent session.
func shellFixture(t *testing.T, shell string) (*rt.Runtime, agent.LocalTurn, <-chan agent.LocalTurn, chan<- struct{}) {
	t.Helper()
	turns := make(chan agent.LocalTurn, 8)
	finish := make(chan struct{})
	r := fixtureRuntime(t, func(ctx context.Context, _ agent.Config, v agent.LocalTurn) (string, error) {
		turns <- v
		if v.Role == "solver" && strings.Contains(v.Message, "local test") {
			select {
			case <-finish:
				return "done", nil
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		<-ctx.Done()
		return "", ctx.Err()
	})
	if shell != "" {
		r.Config.Tools.Environment = map[string]string{"shell": shell}
	}
	_, _, err := r.Import(project.Input{Name: "fixture", Description: "read-only input"})
	check(t, err)
	triage := receiveTurn(t, turns)
	_, err = r.Delegate(triage.ID, "solver", "local test")
	check(t, err)
	return r, receiveTurn(t, turns), turns, finish
}

func shellCall(t *testing.T, v agent.LocalTurn, name string, args map[string]any) tool.Result {
	t.Helper()
	data, err := json.Marshal(args)
	check(t, err)
	for _, f := range v.Tools {
		if f.Name() == name {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := f.Call(ctx, data, nil)
			check(t, err)
			return got
		}
	}
	t.Fatalf("missing %s on %s", name, v.Role)
	return tool.Result{}
}

type taskReply struct {
	ID     string `json:"task_id"`
	Status string `json:"status"`
	Output string `json:"output"`
}

func shellReply(t *testing.T, v agent.LocalTurn, name string, args map[string]any) taskReply {
	t.Helper()
	got := shellCall(t, v, name, args)
	var reply taskReply
	if err := json.Unmarshal([]byte(got.Flatten()), &reply); err != nil || got.IsError && reply.Status != "timed_out" {
		t.Fatalf("%s: %s", name, got.Flatten())
	}
	return reply
}

func TestTaskRuntimeWorkspace(t *testing.T) {
	t.Setenv("CTFAGENT_TEST_HOST_TOKEN", "fixture-secret")
	r, v, _, _ := shellFixture(t, "/bin/sh")
	s, err := r.P.Session(v.ID)
	check(t, err)
	parent, err := r.P.Session(s.ParentID)
	check(t, err)
	check(t, os.WriteFile(filepath.Join(s.SharedDir, "note"), []byte("shared input"), 0600))
	host := filepath.Join(t.TempDir(), "host")
	other := filepath.Join(parent.WorkDir, "other")
	for _, name := range []string{host, other} {
		check(t, os.WriteFile(name, []byte("unchanged"), 0600))
	}
	check(t, os.Symlink(host, filepath.Join(s.WorkDir, "external-link")))
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	script := `set -e
test "$0" = /bin/sh
test "$SHELL" = /bin/sh
test -z "$CTFAGENT_TEST_HOST_TOKEN"
test "$PWD" = "$CTF_WORK_DIR"
test -r /etc/os-release
cat "$CTF_SOURCE_DIR/description.md" > result
cat "$CTF_SHARED_DIR/note" >> result
printf tmp > "$TMPDIR/example"
printf cache > "$XDG_CACHE_HOME/example"
if sh -c 'printf changed > "$CTF_SHARED_DIR/note"'; then exit 41; fi
`
	script += "test \"$(cat " + quote(host) + ")\" = unchanged\n"
	for _, path := range []string{filepath.Join(s.SourceDir, "description.md"), "../shared/note", "external-link", ".research/change", "cmd-output/change", "uploads/change", host, other} {
		script += "if printf changed > " + quote(path) + "; then exit 42; fi\n"
	}
	reply := shellReply(t, v, "bash", map[string]any{"command": script + "printf success"})
	if reply.Status != "completed" || !strings.Contains(reply.Output, "success") {
		t.Fatalf("workspace: %+v", reply)
	}
	for path, want := range map[string]string{
		filepath.Join(s.WorkDir, "result"):           "read-only inputshared input",
		filepath.Join(s.WorkDir, ".tmp/example"):     "tmp",
		filepath.Join(s.WorkDir, ".cache/example"):   "cache",
		filepath.Join(s.SourceDir, "description.md"): "read-only input",
		filepath.Join(s.SharedDir, "note"):           "shared input",
		host:                                         "unchanged",
		other:                                        "unchanged",
	} {
		got, e := os.ReadFile(path)
		check(t, e)
		if string(got) != want {
			t.Errorf("unexpected contents of %s", path)
		}
	}
}

func TestTaskRuntimeTimeout(t *testing.T) {
	_, v, _, _ := shellFixture(t, "")
	before := time.Now()
	got := shellReply(t, v, "bash", map[string]any{"timeout_ms": 100, "command": "(sleep 1; printf late > escaped) & printf ready > ready; wait"})
	t.Logf("100ms deadline, returned after %v", time.Since(before))
	if got.Status != "timed_out" || time.Since(before) > 750*time.Millisecond {
		t.Fatalf("timeout took %s: %+v", time.Since(before), got)
	}
	if _, err := os.Stat(filepath.Join(v.WorkDir, "ready")); err != nil {
		t.Fatalf("command failed to start: %v", err)
	}
	// Returning early while leaving the writer alive is also a failure.
	time.Sleep(time.Until(before.Add(1200 * time.Millisecond)))
	if _, err := os.Stat(filepath.Join(v.WorkDir, "escaped")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delayed write after timeout: %v", err)
	}
}

func TestTaskRuntimeClose(t *testing.T) {
	r, v, _, _ := shellFixture(t, "")
	job := shellReply(t, v, "task_start", map[string]any{"command": "printf started; sleep 20"})
	key := map[string]any{"task_id": job.ID}
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := shellReply(t, v, "task_output", key)
		if got.Output == "started" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no live output: %+v", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.Close()
	if got := shellReply(t, v, "task_output", key); got.Status != "stopped" {
		t.Fatalf("project left task alive: %+v", got)
	}
}

func TestTaskRuntimeSessionLifetime(t *testing.T) {
	r, v, turns, finish := shellFixture(t, "")
	s, e := r.P.Session(v.ID)
	check(t, e)
	_, e = r.Delegate(s.ParentID, "solver", "second session")
	check(t, e)
	peer := receiveTurn(t, turns)
	start := func(owner agent.LocalTurn) string {
		t.Helper()
		out := shellReply(t, owner, "task_start", map[string]any{"command": "sleep 15"})
		if out.ID == "" || out.Status != "running" {
			t.Fatalf("task did not start: %+v", out)
		}
		return out.ID
	}
	a, b := start(v), start(v)
	sibling := start(peer)
	id := func(s string) map[string]any { return map[string]any{"task_id": s} }
	list := shellCall(t, v, "task_list", map[string]any{}).Flatten()
	if !strings.Contains(list, a) || !strings.Contains(list, b) || strings.Contains(list, sibling) {
		t.Fatalf("unexpected task membership: %s", list)
	}
	if !shellCall(t, peer, "task_stop", id(a)).IsError {
		t.Fatal("a sibling could stop an unrelated task")
	}
	if !shellCall(t, peer, "task_output", id(b)).IsError {
		t.Fatal("a sibling could read an unrelated task")
	}

	_, e = r.Send(v.ID, "resume")
	check(t, e)
	select {
	case finish <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("solver already left the first turn")
	}
	next := receiveTurn(t, turns)
	if next.ID != v.ID {
		t.Fatal("unexpected owner")
	}
	shellReply(t, next, "task_stop", id(a))
	state := func(owner agent.LocalTurn, task, want string) {
		t.Helper()
		until := time.Now().Add(2 * time.Second)
		for {
			out := shellReply(t, owner, "task_output", id(task))
			if out.Status == want {
				return
			}
			if time.Now().After(until) {
				t.Fatalf("task %s state: %+v, want %s", task, out, want)
			}
			time.Sleep(15 * time.Millisecond)
		}
	}
	state(next, a, "stopped")
	state(next, b, "running")
	check(t, r.Stop(next.ID))
	state(next, b, "stopped")
	state(peer, sibling, "running")
	check(t, r.Pause(true))
	state(peer, sibling, "stopped")
}
