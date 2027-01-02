package vpn

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/secureenv"
)

const (
	maxLogBytes       = 512 << 10
	processStopWindow = 5 * time.Second
	// ProxyBypassMark is applied to OpenVPN's own sockets. The WSL
	// transparent-proxy nft rules return this mark before redirecting public
	// TCP, so Automatic VPN traffic never enters redsocks.
	ProxyBypassMark = "0x43444656"
)

var (
	ErrUnsupported = errors.New("VPN 进程管理仅支持 Linux；当前系统只能导入和查看配置")
	errNotImported = errors.New("尚未导入项目 VPN 配置")
)

type Metadata struct {
	Summary    Summary `json:"summary"`
	SourceName string  `json:"source_name"`
	ImportedMS int64   `json:"imported_ms"`
}

type processState struct {
	PID        int    `json:"pid"`
	Identity   string `json:"identity"`
	ConfigHash string `json:"config_sha256"`
	State      string `json:"state"`
	Diagnostic string `json:"diagnostic"`
	StartedMS  int64  `json:"started_ms"`
}

// Status is a model-safe projection. It deliberately omits paths, addresses,
// configuration bytes, logs and process command lines.
type Status struct {
	Configured   bool     `json:"configured"`
	State        string   `json:"state"`
	Connected    bool     `json:"connected"`
	PID          int      `json:"pid,omitempty"`
	Diagnostic   string   `json:"diagnostic,omitempty"`
	SourceName   string   `json:"source_name,omitempty"`
	Config       *Summary `json:"config,omitempty"`
	Manageable   bool     `json:"manageable"`
	PrivilegeTip string   `json:"privilege_tip,omitempty"`
}

// Manager owns one VPN configuration for one project. The directory is fixed
// at construction; no caller can point it at arbitrary host files.
type Manager struct {
	mu         sync.Mutex
	projectDir string
	dir        string
	configPath string
	metaPath   string
	statePath  string
	logPath    string
	command    string
	bundleDir  string
	cmd        *exec.Cmd
}

func Open(projectDir string) *Manager {
	dir := filepath.Join(projectDir, "vpn")
	cleanProject := filepath.Clean(projectDir)
	var bundleDir string
	if filepath.Base(filepath.Dir(cleanProject)) == "project" {
		bundleDir = filepath.Join(filepath.Dir(filepath.Dir(cleanProject)), "openvpn")
	}
	return &Manager{
		projectDir: projectDir, dir: dir,
		configPath: filepath.Join(dir, "config.ovpn"),
		metaPath:   filepath.Join(dir, "meta.json"),
		statePath:  filepath.Join(dir, "state.json"),
		logPath:    filepath.Join(dir, "openvpn.log"),
		command:    "openvpn",
		bundleDir:  bundleDir,
	}
}

// ImportFile reads and validates a regular source file, then writes a
// canonical private copy. It never returns source bytes or credentials.
func (m *Manager) ImportFile(sourcePath, sourceName string) (Status, error) {
	if strings.TrimSpace(sourcePath) == "" {
		return Status{}, errors.New("缺少 VPN 配置文件")
	}
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return Status{}, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxConfigBytes {
		return Status{}, errors.New("VPN 配置必须是小于 1 MiB 的普通文件")
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return Status{}, err
	}
	raw, readErr := io.ReadAll(io.LimitReader(source, maxConfigBytes+1))
	closeErr := source.Close()
	if readErr != nil || closeErr != nil {
		return Status{}, errors.Join(readErr, closeErr)
	}
	if len(raw) > maxConfigBytes {
		return Status{}, errors.New("VPN 配置超过 1 MiB")
	}
	summary, canonical, err := parseConfig(raw)
	if err != nil {
		return Status{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	status := m.statusLocked()
	if status.PID != 0 {
		return Status{}, errors.New("VPN 正在运行；请先停止再替换配置")
	}
	if err := m.ensureDirLocked(); err != nil {
		return Status{}, err
	}
	if err := writePrivateFile(m.configPath, canonical); err != nil {
		return Status{}, err
	}
	meta := Metadata{Summary: summary, SourceName: safeSourceName(sourceName), ImportedMS: time.Now().UnixMilli()}
	if err := writeJSON(m.metaPath, meta); err != nil {
		return Status{}, err
	}
	if err := writeJSON(m.statePath, processState{State: "stopped", Diagnostic: "configuration imported"}); err != nil {
		return Status{}, err
	}
	return m.statusLocked(), nil
}

func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.statusLocked()
}

func (m *Manager) Start() (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := m.statusLocked()
	if !status.Configured {
		return status, errNotImported
	}
	if status.PID != 0 {
		return status, nil
	}
	meta, err := m.loadMetadataLocked()
	if err != nil {
		return Status{}, err
	}
	if err := m.verifyConfigLocked(meta); err != nil {
		return Status{}, err
	}
	if runtime.GOOS != "linux" {
		return status, ErrUnsupported
	}
	executable, libraryDir, err := m.resolveExecutable()
	if err != nil {
		return Status{}, errors.New("未找到项目内置或系统 openvpn 客户端")
	}
	if err := m.ensureDirLocked(); err != nil {
		return Status{}, err
	}
	logFile, err := openPrivateLog(m.logPath)
	if err != nil {
		return Status{}, err
	}
	cmd := exec.Command(executable, openVPNArgs(m.dir, m.configPath)...)
	cmd.Dir = m.dir
	cmd.Env = secureenv.Sanitize(os.Environ())
	if libraryDir != "" {
		cmd.Env = secureenv.WithValue(cmd.Env, "LD_LIBRARY_PATH", libraryDir)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	configureProcess(cmd)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return Status{}, errors.New("无法启动项目内置或系统 openvpn 客户端")
	}
	_ = logFile.Close()
	pid := cmd.Process.Pid
	identity, ok := processIdentity(pid)
	if !ok {
		_ = terminateProcess(pid, m.configPath)
		_ = cmd.Wait()
		return Status{}, errors.New("无法记录 VPN 进程身份")
	}
	state := processState{
		PID: pid, Identity: identity, ConfigHash: meta.Summary.SHA256,
		State: "starting", Diagnostic: "OpenVPN process started; waiting for tunnel initialization",
		StartedMS: time.Now().UnixMilli(),
	}
	if err := writeJSON(m.statePath, state); err != nil {
		_ = terminateProcess(pid, m.configPath)
		_ = cmd.Wait()
		return Status{}, err
	}
	m.cmd = cmd
	go m.monitor(cmd, pid)
	status.State = "starting"
	status.Connected = false
	status.PID = pid
	status.Diagnostic = "OpenVPN process started; waiting for tunnel initialization"
	return status, nil
}

func openVPNArgs(dir, configPath string) []string {
	return []string{
		"--cd", dir,
		"--config", configPath,
		"--script-security", "0",
		"--mark", ProxyBypassMark,
	}
}

// resolveExecutable prefers the OpenVPN build shipped beside the project data
// root. Its private library directory is returned separately so the child can
// run without changing the process-wide environment.
func (m *Manager) resolveExecutable() (string, string, error) {
	if m.command != "" && m.command != "openvpn" {
		path, err := exec.LookPath(m.command)
		return path, "", err
	}
	var roots []string
	if m.bundleDir != "" {
		roots = append(roots, m.bundleDir)
	}
	if executable, err := os.Executable(); err == nil {
		roots = append(roots, filepath.Join(filepath.Dir(executable), "openvpn"))
	}
	seen := map[string]bool{}
	for _, root := range roots {
		root = filepath.Clean(root)
		if seen[root] {
			continue
		}
		seen[root] = true
		path := filepath.Join(root, "bin", "openvpn")
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			continue
		}
		library := filepath.Join(root, "lib")
		if info, err := os.Lstat(library); err == nil && info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			return path, library, nil
		}
		return path, "", nil
	}
	path, err := exec.LookPath("openvpn")
	return path, "", err
}

func openPrivateLog(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("OpenVPN log path is not a regular file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

func (m *Manager) Stop() (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := m.statusLocked()
	if !status.Configured {
		return status, errNotImported
	}
	if status.PID == 0 {
		_ = writeJSON(m.statePath, processState{State: "stopped", Diagnostic: "not running"})
		return m.statusLocked(), nil
	}
	identity, ok := processIdentity(status.PID)
	state, _ := m.loadStateLocked()
	if !ok || state.Identity == "" || identity != state.Identity || !processMatchesVPN(status.PID, m.configPath) {
		_ = writeJSON(m.statePath, processState{State: "stopped", Diagnostic: "stale process record cleared"})
		return m.statusLocked(), nil
	}
	if err := terminateProcess(status.PID, m.configPath); err != nil {
		return Status{}, errors.New("停止 OpenVPN 进程失败")
	}
	if err := writeJSON(m.statePath, processState{State: "stopped", Diagnostic: "stopped by Main"}); err != nil {
		return Status{}, err
	}
	m.cmd = nil
	return m.statusLocked(), nil
}

func (m *Manager) Close() error {
	status := m.Status()
	if status.PID == 0 {
		return nil
	}
	_, err := m.Stop()
	return err
}

func (m *Manager) monitor(cmd *exec.Cmd, pid int) {
	waitErr := cmd.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	state, err := m.loadStateLocked()
	if err != nil || state.PID != pid {
		return
	}
	diagnostic := shortDiagnostic(m.logPath, waitErr)
	state = processState{ConfigHash: state.ConfigHash, State: "failed", Diagnostic: diagnostic, StartedMS: state.StartedMS}
	_ = writeJSON(m.statePath, state)
	if m.cmd == cmd {
		m.cmd = nil
	}
}

func (m *Manager) statusLocked() Status {
	status := Status{State: "unconfigured", Manageable: runtime.GOOS == "linux"}
	if runtime.GOOS == "linux" {
		status.PrivilegeTip = "Linux 上启动 TUN 需要 root 或 CAP_NET_ADMIN；ctfagent 不会自动提权"
	}
	meta, err := m.loadMetadataLocked()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			status.State = "invalid"
			status.Diagnostic = "VPN metadata is invalid; import the configuration again"
		}
		return status
	}
	status.Configured = true
	status.SourceName = meta.SourceName
	summary := meta.Summary
	status.Config = &summary
	if err := m.verifyConfigLocked(meta); err != nil {
		status.State = "invalid"
		status.Diagnostic = "VPN configuration is missing, changed or unreadable; import it again"
		return status
	}
	state, err := m.loadStateLocked()
	if err != nil || state.State == "" {
		status.State = "stopped"
		status.Diagnostic = "not running"
		return status
	}
	if state.PID == 0 {
		status.State = state.State
		status.Diagnostic = state.Diagnostic
		return status
	}
	identity, alive := processIdentity(state.PID)
	if !alive || identity != state.Identity || state.ConfigHash != meta.Summary.SHA256 || !processMatchesVPN(state.PID, m.configPath) {
		_ = writeJSON(m.statePath, processState{State: "stopped", Diagnostic: "stale process record cleared"})
		status.State = "stopped"
		status.Diagnostic = "stale process record cleared"
		return status
	}
	status.PID = state.PID
	status.State = state.State
	status.Diagnostic = state.Diagnostic
	switch {
	case logContains(m.logPath, "Initialization Sequence Completed"):
		status.State = "connected"
		status.Connected = true
		status.Diagnostic = "tunnel initialized"
	case logContains(m.logPath, "Exiting due to fatal error"), logContains(m.logPath, "Options error"):
		status.State = "failed"
		status.Diagnostic = "OpenVPN reported a fatal or configuration error"
	default:
		status.State = "starting"
		status.Diagnostic = "OpenVPN process is running; tunnel initialization has not completed"
	}
	return status
}

func (m *Manager) verifyConfigLocked(meta Metadata) error {
	info, err := os.Lstat(m.configPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxConfigBytes {
		return errors.New("VPN private configuration is missing or invalid")
	}
	raw, err := os.ReadFile(m.configPath)
	if err != nil || int64(len(raw)) != meta.Summary.Bytes {
		return errors.New("VPN private configuration is unreadable")
	}
	summary, _, err := parseConfig(raw)
	if err != nil || summary.SHA256 != meta.Summary.SHA256 {
		return errors.New("VPN private configuration does not match imported metadata")
	}
	return nil
}

func (m *Manager) ensureDirLocked() error {
	if info, err := os.Lstat(m.dir); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("VPN 项目目录无效")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else if err := os.Mkdir(m.dir, 0700); err != nil {
		return err
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(m.dir, 0700)
	}
	return nil
}

func (m *Manager) loadMetadataLocked() (Metadata, error) {
	var meta Metadata
	if err := readJSON(m.metaPath, &meta); err != nil {
		return Metadata{}, err
	}
	if meta.SourceName == "" || meta.Summary.SHA256 == "" || meta.Summary.Bytes <= 0 {
		return Metadata{}, errors.New("invalid VPN metadata")
	}
	return meta, nil
}

func (m *Manager) loadStateLocked() (processState, error) {
	var state processState
	err := readJSON(m.statePath, &state)
	return state, err
}

func readJSON(path string, out any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return errors.New("VPN metadata file is invalid")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(out) != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("VPN metadata file is invalid")
	}
	return nil
}
