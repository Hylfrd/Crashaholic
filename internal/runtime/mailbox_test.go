package runtime

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Autumn-27/artex/internal/project"
)

func TestInboxAcksArePerEvent(t *testing.T) {
	root := t.TempDir()
	p, err := project.Create(root, "inbox", "manual")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { p.Close() }()
	r := &Runtime{P: p}
	initInbox := func() {
		t.Helper()
		if _, e := r.P.DB.Exec(inboxSchema); e != nil {
			t.Fatal(e)
		}
	}
	initInbox()
	emit := func(kind, topic string) int64 {
		t.Helper()
		if e := r.P.Emit(kind, topic, "session", "test"); e != nil {
			t.Fatal(e)
		}
		var id int64
		if e := r.P.DB.QueryRow("SELECT max(id) FROM events").Scan(&id); e != nil {
			t.Fatal(e)
		}
		return id
	}
	a := emit("member_report", "A")
	b := emit("main_message", "B")
	c := emit("flag_delivered", "A")
	noise := emit("tool_use", "A")
	emit("platform_update", "")
	emit("platform_error", "")
	emit("platform_recovered", "")
	count := func(want int64) {
		t.Helper()
		if n, e := r.unreadCount(); e != nil || n != want {
			t.Fatalf("got %d unread; want %d: %v", n, want, e)
		}
	}
	call := func(name, input string, fail bool) string {
		t.Helper()
		for _, v := range r.inboxTools() {
			if v.Name() != name {
				continue
			}
			reply, e := v.Call(t.Context(), json.RawMessage(input), nil)
			if e != nil || reply.IsError != fail {
				t.Fatalf("%s: %v %s", name, e, reply.Flatten())
			}
			return reply.Flatten()
		}
		t.Fatal("missing tool", name)
		return ""
	}
	type page struct {
		Items []struct {
			ID     int64
			Unread bool
		}
		Next int64 `json:"next_before"`
	}
	get := func(input string) page {
		t.Helper()
		var v page
		if e := json.Unmarshal([]byte(call("inbox", input, false)), &v); e != nil {
			t.Fatal(e)
		}
		return v
	}
	count(6)
	first := get(`{"challenge_id":"A","limit":1,"filter":"unread"}`)
	if len(first.Items) != 1 || first.Items[0].ID != c || !first.Items[0].Unread || first.Next != c {
		t.Fatal(first)
	}
	second := get(fmt.Sprintf(`{"challenge_id":"A","before":%d}`, first.Next))
	if len(second.Items) != 1 || second.Items[0].ID != a || !second.Items[0].Unread {
		t.Fatal(second)
	}
	count(6)
	for _, bad := range []int64{b, noise, 9999} {
		call("inbox_ack", fmt.Sprintf(`{"event_id":%d,"challenge_id":"A"}`, bad), true)
	}
	count(6)
	for range 2 {
		call("inbox_ack", fmt.Sprintf(`{"event_id":%d,"challenge_id":"A"}`, c), false)
	}
	count(5)
	if e := p.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := project.Open(root, "inbox")
	if e != nil {
		t.Fatal(e)
	}
	p, r.P = reopened, reopened
	initInbox()
	count(5)
	both := get(`{"challenge_id":"A"}`)
	if len(both.Items) != 2 || both.Items[0].Unread || !both.Items[1].Unread {
		t.Fatal(both)
	}
	left := get(fmt.Sprintf(`{"before":%d,"after":%d,"filter":"unread"}`, noise, a))
	if len(left.Items) != 1 || left.Items[0].ID != b {
		t.Fatal(left)
	}
}
