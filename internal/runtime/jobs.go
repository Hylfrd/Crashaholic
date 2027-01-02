package runtime

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/environment"
	"github.com/Hylfrd/Crashaholic/internal/project"
	"github.com/Hylfrd/Crashaholic/internal/settings"
	"github.com/google/uuid"
)

// Jobs live for the project process. Only their owner can inspect and cancel
// them. Closing the project cancels all jobs and waits for the OS to reap them.
type taskInfo struct {
	ID       string `json:"task_id"`
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output"`
}
type shellTask struct {
	mu               sync.Mutex
	owner, challenge string
	turnID           int64
	info             taskInfo
	cancel           context.CancelFunc
	done             chan struct{}
}

// Write never holds the project lock. Retain a short tail for repeated polling.
func (j *shellTask) Write(b []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.info.Output += string(b)
	if n := len(j.info.Output); n > 16384 {
		j.info.Output = strings.Clone(j.info.Output[n-16384:])
	}
	return len(b), nil
}
func (j *shellTask) snapshot() taskInfo { j.mu.Lock(); defer j.mu.Unlock(); return j.info }
func (j *shellTask) running() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

// Called under r.mu. Reaping and completion do not take this lock.
func (r *Engine) stopJobs(cid, sid string) {
	for _, j := range r.jobs {
		if (cid == "" || cid == j.challenge) && (sid == "" || sid == j.owner) && j.running() {
			j.cancel()
			<-j.done
		}
	}
}

func (r *Engine) startJob(ctx context.Context, s project.Session, a args, background bool, tools settings.Tools, shell string) (any, error) {
	if strings.TrimSpace(a["command"]) == "" {
		return nil, errors.New("empty command")
	}
	timeout := time.Duration(tools.ShellTimeout) * time.Second
	if background {
		timeout = 0
	}
	if v := a["timeout_ms"]; v != "" {
		n, e := strconv.Atoi(v)
		if e != nil {
			return nil, e
		}
		timeout = time.Duration(n) * time.Millisecond
	}
	j, e := r.launch(ctx, s, shell, a["command"], timeout, background, tools)
	if e != nil {
		return nil, e
	}
	if background {
		return j.snapshot(), nil
	}
	<-j.done
	result := j.snapshot()
	if result.Status != "completed" {
		return nil, errors.New(marshal(result))
	}
	return result, nil
}

// Pass the command as one argument. Avoid Bash-only flags when a project
// uses another shell and avoid loading interactive configuration.
func shellArgs(shell, command string) []string {
	switch strings.TrimSuffix(strings.ToLower(filepath.Base(shell)), ".exe") {
	case "bash":
		return []string{"--noprofile", "--norc", "-c", command}
	case "zsh", "tcsh", "csh":
		return []string{"-f", "-c", command}
	case "fish":
		return []string{"--no-config", "-c", command}
	case "nu":
		return []string{"--no-config-file", "-c", command}
	case "pwsh", "powershell":
		return []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", command}
	default:
		return []string{"-c", command}
	}
}

func (r *Engine) launch(call context.Context, s project.Session, shell, command string, timeout time.Duration, background bool, tools settings.Tools) (*shellTask, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if call.Err() != nil {
		return nil, call.Err()
	}
	if r.ctx.Err() != nil {
		return nil, r.ctx.Err()
	}
	if r.paused || !r.windowOpen {
		return nil, errors.New("project paused or outside running window")
	}
	if s.ChallengeID != "" {
		state, e := r.control(s.ChallengeID)
		if e != nil {
			return nil, e
		}
		if !state.allows(s.Role) {
			return nil, state.unavailable()
		}
	}
	turn, ok := r.active[s.ID]
	if !ok {
		return nil, errors.New("inactive session")
	}
	// Recheck roots immediately before starting a process.
	session, e := r.P.Session(s.ID)
	if e != nil {
		return nil, e
	}
	if session.Version != s.Version {
		return nil, errors.New("session materials changed")
	}
	parent := call
	if background {
		parent = r.ctx
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout != 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	j := &shellTask{turnID: turn.preview.id, owner: s.ID, challenge: s.ChallengeID, info: taskInfo{ID: uuid.NewString(), Status: "running", ExitCode: -1}, cancel: cancel, done: make(chan struct{})}
	cmd, err := tools.Runtime.Command(ctx, environment.Scope{
		ProjectDir: r.P.Dir, WorkDir: session.WorkDir,
		SourceDir: session.SourceDir, SharedDir: session.SharedDir, SessionID: session.ID,
		Proxy: r.sandboxProxy(),
	}, shell, shellArgs(shell, command)...)
	if err != nil {
		cancel()
		return nil, err
	}
	setJobCancellation(cmd)
	cmd.Stdout = j
	cmd.Stderr = j
	cmd.WaitDelay = 200 * time.Millisecond
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("固定运行环境 %s 不可用：%w", shell, err)
	}
	if background {
		if r.jobs == nil {
			r.jobs = make(map[string]*shellTask)
		}
		r.jobs[j.info.ID] = j
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer cancel()
		err := cmd.Wait()
		j.finish(ctx, cmd, err)
		if background {
			r.mainEvent("task_"+j.snapshot().Status, s, j.info.ID)
		}
	}()
	return j, nil
}

func (j *shellTask) finish(ctx context.Context, cmd *exec.Cmd, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.info.ExitCode = cmd.ProcessState.ExitCode()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		j.info.Status = "timed_out"
	case ctx.Err() != nil:
		j.info.Status = "stopped"
	case err != nil:
		j.info.Status = "failed"
	default:
		j.info.Status = "completed"
	}
	close(j.done)
}

func (r *Engine) jobTools(s project.Session, tools settings.Tools) []tool.CoreTool {
	if runtime.GOOS != "linux" || tools.Runtime == nil {
		return nil
	}
	input := []field{{name: "command"}, {name: "timeout_ms", min: 1, max: 86400000, optional: true}}
	shell := tools.Command("shell")
	return []tool.CoreTool{
		ctxSpec("bash", fmt.Sprintf("在固定只读平台层和应用层中运行 %s；当前 project 与会话 scratch 可写，只有 project 用于长期保存结果。工作目录为 CTF_WORK_DIR，原件在 CTF_SOURCE_DIR，共享文件在 CTF_SHARED_DIR。固定 PATH、解释器和环境变量均已注入，不要探测安装位置。默认 %d 秒。", shell, tools.ShellTimeout), input, func(ctx context.Context, a args) (any, error) { return r.startJob(ctx, s, a, false, tools, shell) }),
		ctxSpec("task_start", "在同一工作目录后台运行 Shell "+shell+"，返回 task_id。跨轮保留，未指定 timeout_ms 时持续至结束或被停止。", input, func(ctx context.Context, a args) (any, error) { return r.startJob(ctx, s, a, true, tools, shell) }),
		spec("task_list", "列出本会话注册的后台任务及状态。", nil, func(args) (any, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			list := []taskInfo{}
			for _, j := range r.jobs {
				if j.owner == s.ID {
					v := j.snapshot()
					v.Output = ""
					list = append(list, v)
				}
			}
			return list, nil
		}),
		spec("task_output", "查看本会话指定任务状态及最近输出。", fields("task_id"), func(a args) (any, error) { return r.job(s.ID, a["task_id"], false) }),
		spec("task_stop", "停止本会话指定任务及其同组子进程。", fields("task_id"), func(a args) (any, error) { return r.job(s.ID, a["task_id"], true) }),
	}
}

func (r *Engine) job(sid, id string, stop bool) (any, error) {
	r.mu.Lock()
	j := r.jobs[id]
	r.mu.Unlock()
	if j == nil || j.owner != sid {
		return nil, errors.New("unknown task in this session")
	}
	if stop {
		j.cancel()
		<-j.done
	}
	return j.snapshot(), nil
}
