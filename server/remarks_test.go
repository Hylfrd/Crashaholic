package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestRemarksRoundTripPreservesExecutionState(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatalf("SQLite unavailable: %v", err)
	}
	defer m.Close()
	task, err := m.CreateTask("remark test description", "original goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID, _ := strconv.ParseInt(task.ID, 10, 64)
	defer func() { _ = m.pg.DeleteTask(taskID) }()
	originalLifecycle := task.lifecycleSnapshot()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(ctx, m, t.TempDir(), t.TempDir(), t.TempDir())
	token, err := signJWT(s.jwtKey)
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	request := func(path, body string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(body))
		if authenticated {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	taskPath := "/api/tasks/" + task.ID
	path := taskPath
	t.Run(path, func(t *testing.T) {
		for _, remark := range []string{"  中文备注 📝\n第二行 <script>alert(1)</script>  ", strings.Repeat("📝", maxRemarkRunes), ""} {
			body, _ := json.Marshal(map[string]string{"remark": remark})
			rec := request(path, string(body), true)
			if rec.Code != http.StatusOK {
				t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
			}
			var response struct {
				Remark string `json:"remark"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			expected := strings.TrimSpace(remark)
			if response.Remark != expected {
				t.Fatal("response remark mismatch")
			}
			persisted, err := m.pg.GetTask(taskID)
			if err != nil || persisted.Remark != expected {
				t.Fatalf("persisted task: %+v %v", persisted, err)
			}
			listed, err := m.pg.ListTasks()
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range listed {
				if item.ID == taskID {
					found = item.Remark == expected
				}
			}
			if !found {
				t.Fatal("task list lost remark")
			}
			dto := taskDTO(task, s.resolvedTaskStatus(task))
			if dto.Remark != expected || dto.Goal != "original goal" || dto.Description != "remark test description" {
				t.Fatal("task DTO lost remark or changed goal")
			}
			state := task.lifecycleSnapshot()
			if state.Status != originalLifecycle.Status || state.Paused != originalLifecycle.Paused || state.Queued != originalLifecycle.Queued {
				t.Fatal("remark changed task lifecycle")
			}
		}
		cases := []struct {
			body          string
			authenticated bool
			status        int
		}{
			{`{}`, true, 400}, {`{"remark":null}`, true, 400}, {`{"remark":123}`, true, 400}, {`{`, true, 400},
			{`{"remark":"` + strings.Repeat("文", maxRemarkRunes+1) + `"}`, true, 400},
			{`{"remark":"` + strings.Repeat("x", maxTaskMetadataRequestSize) + `"}`, true, 413},
			{`{"remark":"denied"}`, false, 401},
		}
		for _, tc := range cases {
			rec := request(path, tc.body, tc.authenticated)
			if rec.Code != tc.status {
				t.Fatalf("validation status=%d want=%d body=%s", rec.Code, tc.status, rec.Body.String())
			}
		}
	})
	// A normal rename/pin patch must preserve a previously saved remark.
	note := "保留的任务备注"
	if _, err := m.UpdateTaskMetadata(task.ID, db.TaskPatch{Remark: &note}); err != nil {
		t.Fatal(err)
	}
	rec := request(taskPath, `{"name":"新名称","pinned":true}`, true)
	if rec.Code != 200 || !bytes.Contains(rec.Body.Bytes(), []byte(note)) {
		t.Fatalf("rename lost remark: %s", rec.Body.String())
	}
}
