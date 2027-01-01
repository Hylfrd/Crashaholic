package runtime

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	stdruntime "runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Autumn-27/norma/tool"
	"github.com/Hylfrd/Crashaholic/internal/contest"
	"github.com/Hylfrd/Crashaholic/internal/settings"
)

const (
	adapterManifestName = "adapter.json"
	maxAdapterFiles     = 512
	maxAdapterBytes     = 32 << 20
)

var adapterIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,39}$`)

const adapterInstructions = `

项目级 Adapter：自动发现和声明式 profile 是首选。当真实文档包含 profile 无法表达的状态机、动态运行参数、异步轮询或临时环境操作时，Main 可以在项目 Adapter 工作区独立编写临时适配器，不需要也不得修改 ctfagent 源码。
- 用 adapter_write 写 adapter.json 和实现代码；Adapter 是在不可变版本目录中启动的标准 MCP stdio 服务，暴露规范化的高层工具。
- 跨宿主机可移植的 Python Adapter 在 manifest 中使用 command="python-runtime"；adapter_list 会返回当前项目实际解析到的 Python。不要把本机绝对路径写入 manifest。
- adapter.json 必须声明 version=1、name、command、args、allow、exposure；read_only 只列保证无副作用的方法。secrets 只写“子进程变量名: 当前进程变量名”的映射，来源变量必须以 CTFAGENT_ADAPTER_<ID>_ 开头；禁止写凭据值或引用模型、搜索、其他平台的环境变量。
- 用 adapter_test 只测试 read_only 方法；需要验证变更逻辑时使用 mock/self-test 只读方法，不调用真实副作用接口。
- adapter_activate 会验证 MCP 初始化和全部 allowed tool schema，并生成不可变版本；adapter_select 只切换当前项目接入；失败用 adapter_rollback。
- Adapter 代码以 ctfagent 服务用户权限运行。只能依据当前用户已授权的平台文档编写与平台交互所需逻辑，不能读取项目外文件、修改 ctfagent 源码、访问其他项目或绕过 Runtime 的提交/暂停/审计边界。
- Adapter 可自行维护平台实例 ID、问题依赖、轮询和 VPN 等平台状态，但 Session、Turn、提交去重、Flag 证据、暂停恢复和审计仍由 Runtime 管理。激活后再用 discover_contest 和既有绑定工具建立 Auto 语义能力。
- 持久运行态必须写入环境变量 CTFAGENT_ADAPTER_STATE_DIR 指向的项目状态目录；CTFAGENT_ADAPTER_CODE_DIR 是不可变版本代码目录，不要在这里保存实例 ID、缓存或凭据。
`

type adapterManifest struct {
	Version     int               `json:"version"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Command     string            `json:"command"`
	Args        []string          `json:"args,omitempty"`
	Allow       []string          `json:"allow"`
	ReadOnly    []string          `json:"read_only,omitempty"`
	Exposure    string            `json:"exposure,omitempty"`
	Secrets     map[string]string `json:"secrets,omitempty"`
}

type adapterRecord struct {
	ID, Digest, Directory  string
	Manifest               adapterManifest
	Active                 bool
	CreatedMS, ActivatedMS int64
}

func (m *adapterManifest) normalize(id string) {
	if strings.TrimSpace(m.Name) == "" {
		m.Name = id
	}
	m.Name = strings.TrimSpace(m.Name)
	m.Description = strings.TrimSpace(m.Description)
	m.Command = strings.TrimSpace(m.Command)
	m.Exposure = strings.ToLower(strings.TrimSpace(m.Exposure))
	if m.Exposure == "" {
		m.Exposure = "direct"
	}
	slices.Sort(m.Allow)
	slices.Sort(m.ReadOnly)
}

func (m adapterManifest) validate(id, root string) error {
	if m.Version != 1 {
		return errors.New("adapter manifest version must be 1")
	}
	if m.Name != id {
		return errors.New("adapter manifest name must match its directory id")
	}
	if len(m.Description) > 1024 {
		return errors.New("adapter description exceeds 1024 bytes")
	}
	if !adapterCommandAllowed(m.Command) {
		return errors.New("adapter command must be python, python3, node, deno, ruby, bash, or a relative executable")
	}
	if len(m.Args) > 64 {
		return errors.New("adapter has too many arguments")
	}
	for _, arg := range m.Args {
		if len(arg) > 512 || strings.ContainsAny(arg, "\x00\r\n") {
			return errors.New("adapter argument is invalid")
		}
		if filepath.IsAbs(arg) || strings.HasPrefix(filepath.Clean(arg), "..") {
			return errors.New("adapter arguments must stay inside its version directory")
		}
	}
	if len(m.Allow) == 0 || len(m.Allow) > 128 {
		return errors.New("adapter must allow between 1 and 128 tools")
	}
	if m.Exposure != "direct" && m.Exposure != "deferred" {
		return errors.New("adapter exposure must be direct or deferred")
	}
	seen := map[string]bool{}
	for _, name := range m.Allow {
		if !adapterIDPattern.MatchString(name) || seen[name] {
			return errors.New("adapter tool names must be unique lowercase identifiers")
		}
		seen[name] = true
	}
	for _, name := range m.ReadOnly {
		if !seen[name] {
			return errors.New("adapter read_only method is not allowed")
		}
	}
	if len(m.Secrets) > 32 {
		return errors.New("adapter has too many secret mappings")
	}
	prefix := adapterEnvPrefix(id)
	for destination, source := range m.Secrets {
		if !settings.ValidEnvName(destination) || !settings.ValidEnvName(source) {
			return errors.New("adapter secret mappings must use valid environment names")
		}
		if !strings.HasPrefix(source, prefix) {
			return fmt.Errorf("adapter credential source must start with %s", prefix)
		}
		resolution, err := settings.ResolveSecret(root, source)
		if err != nil || resolution.Value == "" {
			return fmt.Errorf("adapter credential environment %s is not configured", source)
		}
	}
	return nil
}

func adapterCommandAllowed(command string) bool {
	switch command {
	case "python-runtime", "python", "python3", "node", "deno", "ruby", "bash":
		return true
	}
	return false
}

func (r *Engine) adapterTools() []tool.CoreTool {
	return []tool.CoreTool{
		spec("adapter_list", "列出当前项目的可执行 Adapter、已激活版本和草稿目录。Adapter 是项目内隔离的临时 MCP 进程，用于补足声明式平台 profile 无法表达的状态机、轮询和动态参数。", nil, func(args) (any, error) {
			return r.listAdapters()
		}),
		spec("adapter_write", "在项目 Adapter 草稿目录写入文本文件。id 为 adapter 名称，path 为草稿目录内相对路径；先用它写 adapter.json 和适配器代码。Adapter 只能修改自己的项目工作区，不能修改 ctfagent 源码或全局配置。", []field{
			{name: "id"}, {name: "path"}, {name: "text"},
		}, func(a args) (any, error) {
			return r.writeAdapterFile(a["id"], a["path"], a["text"])
		}),
		spec("adapter_read", "读取项目 Adapter 草稿目录中的文本文件，支持 offset、limit 和 byte_offset 续页。", []field{
			{name: "id"}, {name: "path"}, {name: "offset", optional: true}, {name: "limit", optional: true},
			{name: "byte_offset", optional: true}, {name: "byte_limit", optional: true},
		}, func(a args) (any, error) {
			return r.readAdapterFile(a)
		}),
		spec("adapter_test", "启动 Adapter 草稿并调用一个在 manifest.read_only 中明确声明的只读方法。arguments_json 是方法参数 JSON。用于在激活前验证解析、查询和规范化逻辑；有副作用的方法不能通过本工具测试。", []field{
			{name: "id"}, {name: "method"}, {name: "arguments_json", optional: true},
		}, func(a args) (any, error) {
			return r.testAdapter(a["id"], a["method"], a["arguments_json"])
		}),
		spec("adapter_activate", "验证 Adapter 草稿的 manifest、MCP 初始化和全部 allowed tool schema，然后复制为不可变版本并激活。激活会启动项目审计过的 Adapter 进程，代码以服务用户权限运行；只能使用用户已授权文档中的平台逻辑，不得访问项目外文件或核心源码。激活后可用 adapter_select 选择它，再用 discover_contest 查看它暴露的规范化平台工具。", []field{
			{name: "id"},
		}, func(a args) (any, error) {
			return r.activateAdapter(a["id"])
		}),
		spec("adapter_rollback", "回滚到项目 Adapter 的指定不可变版本；version 省略时回滚到上一个激活版本。", []field{
			{name: "id"}, {name: "version", optional: true},
		}, func(a args) (any, error) {
			return r.rollbackAdapter(a["id"], a["version"])
		}),
		spec("adapter_select", "把一个已验证激活的项目 Adapter 设为当前项目的比赛接入，ID 将写成 adapter:<id>。只修改本地项目设置，不调用远端平台。", []field{
			{name: "id"},
		}, func(a args) (any, error) {
			return r.selectAdapter(a["id"])
		}),
	}
}

func (r *Engine) adapterDraftDir(id string) (string, error) {
	id = strings.TrimSpace(id)
	if !adapterIDPattern.MatchString(id) {
		return "", errors.New("invalid adapter id")
	}
	base := filepath.Join(r.P.Dir, "adapters", id)
	if relative, err := filepath.Rel(r.P.Dir, base); err != nil || !filepath.IsLocal(relative) {
		return "", errors.New("invalid adapter path")
	}
	return filepath.Join(base, "work"), nil
}

func (r *Engine) writeAdapterFile(id, name, text string) (any, error) {
	dir, err := r.adapterDraftDir(id)
	if err != nil {
		return nil, err
	}
	if int64(len(text)) > r.Config.Tools.WriteMax || len(text) > 8<<20 {
		return nil, errors.New("adapter file is too large")
	}
	if !validPath(name) || name == "." {
		return nil, errors.New("invalid adapter file path")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return nil, err
	}
	if err := root.WriteFile(name, []byte(text), 0600); err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "path": name, "bytes": len(text), "written": true}, nil
}

func (r *Engine) readAdapterFile(a args) (any, error) {
	dir, err := r.adapterDraftDir(a["id"])
	if err != nil {
		return nil, err
	}
	name := a["path"]
	if !validPath(name) || name == "." {
		return nil, errors.New("invalid adapter file path")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readPage(file, a, min(r.Config.Tools.ReadMax, 2<<20))
}

func (r *Engine) readAdapterManifestDir(id, dir string) (adapterManifest, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return adapterManifest{}, err
	}
	defer root.Close()
	file, err := root.Open(adapterManifestName)
	if err != nil {
		return adapterManifest{}, errors.New("adapter.json is missing")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 64<<10+1))
	if err != nil || len(raw) > 64<<10 {
		return adapterManifest{}, errors.New("adapter manifest exceeds 64 KiB or is unreadable")
	}
	var manifest adapterManifest
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return adapterManifest{}, fmt.Errorf("adapter manifest is invalid: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return adapterManifest{}, errors.New("adapter manifest contains trailing content")
	}
	manifest.normalize(id)
	if err := manifest.validate(id, r.Config.Root); err != nil {
		return adapterManifest{}, err
	}
	return manifest, nil
}

func (r *Engine) testAdapter(id, method, arguments string) (any, error) {
	dir, err := r.adapterDraftDir(id)
	if err != nil {
		return nil, err
	}
	manifest, err := r.readAdapterManifestDir(id, dir)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(manifest.ReadOnly, strings.TrimSpace(method)) {
		return nil, errors.New("adapter_test only permits methods declared in manifest.read_only")
	}
	if strings.TrimSpace(arguments) == "" {
		arguments = "{}"
	}
	if len(arguments) > 4<<20 {
		return nil, errors.New("adapter test arguments exceed 4 MiB")
	}
	if _, err := decodeObject(arguments); err != nil {
		return nil, errors.New("arguments_json must be a JSON object")
	}
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	client, err := r.openAdapterClient(ctx, id, manifest, dir)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	discovery, err := client.Discover(ctx)
	if err != nil {
		return nil, err
	}
	def, ok := findContestTool(discovery, method)
	if !ok {
		return nil, errors.New("adapter method was not advertised")
	}
	entry, err := client.ProjectTool("adapter_"+id, def)
	if err != nil {
		return nil, err
	}
	result, err := entry.Call(ctx, json.RawMessage(arguments), nil)
	if err != nil {
		return nil, err
	}
	text := result.Flatten()
	out := any(text)
	if decoded := observationData(text); decoded != nil {
		out = decoded
	}
	return map[string]any{"id": id, "method": method, "is_error": result.IsError, "result": out}, nil
}

func (r *Engine) activateAdapter(id string) (any, error) {
	dir, err := r.adapterDraftDir(id)
	if err != nil {
		return nil, err
	}
	manifest, err := r.readAdapterManifestDir(id, dir)
	if err != nil {
		return nil, err
	}
	digest, files, total, err := digestAdapterDraft(dir)
	if err != nil {
		return nil, err
	}
	versionDir := filepath.Join(r.P.Dir, "adapters", id, "versions", digest)
	createdVersion := false
	if _, err := os.Stat(versionDir); errors.Is(err, os.ErrNotExist) {
		if err := copyAdapterVersion(dir, versionDir, files, total); err != nil {
			return nil, err
		}
		createdVersion = true
	} else if err != nil {
		return nil, err
	} else if actual, _, _, digestErr := digestAdapterDraft(versionDir); digestErr != nil || actual != digest {
		return nil, errors.New("immutable adapter version failed its content digest check")
	}
	if actual, _, _, digestErr := digestAdapterDraft(versionDir); digestErr != nil || actual != digest {
		if createdVersion {
			_ = os.RemoveAll(versionDir)
		}
		return nil, errors.New("adapter draft changed while its immutable version was created")
	}
	ctx, cancel := context.WithTimeout(r.ctx, 2*time.Minute)
	defer cancel()
	client, err := r.openAdapterClient(ctx, id, manifest, versionDir)
	if err != nil {
		if createdVersion {
			_ = os.RemoveAll(versionDir)
		}
		return nil, err
	}
	discovery, discoverErr := client.Discover(ctx)
	if discoverErr == nil {
		found := map[string]bool{}
		for _, def := range discovery.Tools {
			found[def.Name] = true
			if !slices.Contains(manifest.Allow, def.Name) {
				continue
			}
			if slices.Contains(manifest.ReadOnly, def.Name) &&
				(def.Annotations["readOnlyHint"] != true || def.Annotations["destructiveHint"] == true) {
				discoverErr = fmt.Errorf("adapter read_only method %s must advertise readOnlyHint=true and non-destructive", def.Name)
				break
			}
			if _, toolErr := client.ProjectTool("adapter_"+id, def); toolErr != nil {
				discoverErr = fmt.Errorf("adapter tool %s has an unsupported schema: %w", def.Name, toolErr)
				break
			}
		}
		for _, name := range manifest.Allow {
			if !found[name] {
				discoverErr = fmt.Errorf("adapter manifest allows missing tool %s", name)
				break
			}
		}
	}
	_ = client.Close()
	if discoverErr != nil {
		if createdVersion {
			_ = os.RemoveAll(versionDir)
		}
		return nil, discoverErr
	}
	if stdruntime.GOOS != "windows" {
		if err := lockAdapterVersion(versionDir); err != nil {
			return nil, err
		}
	}
	rawManifest, _ := json.Marshal(manifest)
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO project_adapters
 (id,digest,manifest,directory,active,created_ms,activated_ms)
 VALUES(?,?,?,?,0,?,0)
 ON CONFLICT(id,digest) DO UPDATE SET manifest=excluded.manifest,directory=excluded.directory`,
		id, digest, string(rawManifest), versionDir, now); err != nil {
		return nil, err
	}
	if _, err := tx.Exec("UPDATE project_adapters SET active=0 WHERE id=?", id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec("UPDATE project_adapters SET active=1,activated_ms=? WHERE id=? AND digest=?", now, id, digest); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_ = r.P.Emit("adapter_activated", "", r.P.Info.MainID, marshal(map[string]any{"id": id, "version": digest}))
	if options, optionErr := r.Options(); optionErr == nil &&
		options.Server == settings.PlatformKey(settings.AccessAdapter, id) {
		if err := r.enqueueAdapterReady(id, digest); err != nil {
			return nil, err
		}
	}
	r.signal()
	return map[string]any{
		"id": id, "version": digest, "active": true, "tools": len(manifest.Allow),
		"server":  settings.PlatformKey(settings.AccessAdapter, id),
		"message": "adapter activated; use adapter_select or configure the project server to adapter:" + id,
	}, nil
}

func (r *Engine) rollbackAdapter(id, version string) (any, error) {
	if !adapterIDPattern.MatchString(id) {
		return nil, errors.New("invalid adapter id")
	}
	var digest string
	if version = strings.TrimSpace(version); version != "" {
		digest = version
	} else {
		if err := r.P.DB.QueryRow(`SELECT digest FROM project_adapters
 WHERE id=? AND active=0 ORDER BY activated_ms DESC LIMIT 1`, id).Scan(&digest); err != nil {
			return nil, errors.New("no previous adapter version is available")
		}
	}
	var directory, rawManifest string
	if err := r.P.DB.QueryRow("SELECT directory,manifest FROM project_adapters WHERE id=? AND digest=?", id, digest).
		Scan(&directory, &rawManifest); err != nil {
		return nil, errors.New("requested adapter version does not exist")
	}
	if _, err := os.Stat(filepath.Join(directory, adapterManifestName)); err != nil {
		return nil, errors.New("adapter version directory is unavailable")
	}
	if actual, _, _, err := digestAdapterDraft(directory); err != nil || actual != digest {
		return nil, errors.New("adapter version failed its content digest check")
	}
	now := time.Now().UnixMilli()
	tx, err := r.P.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("UPDATE project_adapters SET active=0 WHERE id=?", id); err != nil {
		return nil, err
	}
	if _, err := tx.Exec("UPDATE project_adapters SET active=1,activated_ms=? WHERE id=? AND digest=?", now, id, digest); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	_ = r.P.Emit("adapter_rolled_back", "", r.P.Info.MainID, marshal(map[string]any{"id": id, "version": digest}))
	r.signal()
	return map[string]any{"id": id, "version": digest, "active": true, "rolled_back": true}, nil
}

func (r *Engine) selectAdapter(id string) (any, error) {
	if !adapterIDPattern.MatchString(id) {
		return nil, errors.New("invalid adapter id")
	}
	record, ok, err := r.activeAdapter(id)
	if err != nil {
		return nil, err
	} else if !ok {
		return nil, errors.New("adapter is not active")
	}
	before, err := r.Options()
	if err != nil {
		return nil, err
	}
	after := before
	after.Server = settings.PlatformKey(settings.AccessAdapter, id)
	if err := r.SaveOptions(before, after); err != nil {
		return nil, err
	}
	if err := r.enqueueAdapterReady(id, record.Digest); err != nil {
		return nil, err
	}
	return map[string]any{"server": after.Server, "adapter": id, "selected": true}, nil
}

func (r *Engine) enqueueAdapterReady(id, digest string) error {
	main, err := r.P.Session(r.P.Info.MainID)
	if err != nil {
		return err
	}
	message := "[项目 Adapter 已就绪]\n当前项目平台为 adapter:" + id + "。宿主将在下一条 Main 回合重新发现该 Adapter 暴露的规范化工具；请查看真实 schema 和 readOnlyHint，再绑定题目快照、提交、Hint 或其他语义能力。不要调用副作用方法试探。"
	_, err = r.enqueuePriority(main, message, "platform-setup:adapter:"+id+":"+digest, 95)
	return err
}

func (r *Engine) listAdapters() (any, error) {
	rows, err := r.P.DB.Query(`SELECT id,digest,directory,manifest,active,created_ms,activated_ms
 FROM project_adapters ORDER BY id,activated_ms DESC,created_ms DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := []map[string]any{}
	for rows.Next() {
		var record adapterRecord
		var raw string
		if err := rows.Scan(&record.ID, &record.Digest, &record.Directory, &raw, &record.Active,
			&record.CreatedMS, &record.ActivatedMS); err != nil {
			return nil, err
		}
		var manifest adapterManifest
		_ = json.Unmarshal([]byte(raw), &manifest)
		versions = append(versions, map[string]any{
			"id": record.ID, "version": record.Digest, "active": record.Active,
			"directory":             record.Directory,
			"draft_directory":       filepath.Join(r.P.Dir, "adapters", record.ID, "work"),
			"state_directory":       filepath.Join(r.P.Dir, "adapters", record.ID, "state"),
			"credential_env_prefix": adapterEnvPrefix(record.ID),
			"description":           manifest.Description,
			"tools":                 manifest.Allow, "read_only": manifest.ReadOnly,
			"created_ms": record.CreatedMS, "activated_ms": record.ActivatedMS,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return map[string]any{
		"count": len(versions), "versions": versions,
		"server_prefix":         settings.AccessAdapter + ":",
		"credential_env_prefix": adapterEnvPrefix(""),
		"runtime":               map[string]any{"python": r.adapterPython(), "command_alias": "python-runtime"},
	}, nil
}

func adapterEnvPrefix(id string) string {
	if id == "" {
		return "CTFAGENT_ADAPTER_<ID>_"
	}
	var name strings.Builder
	name.WriteString("CTFAGENT_ADAPTER_")
	for _, char := range strings.ToUpper(id) {
		if char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			name.WriteRune(char)
		} else {
			name.WriteByte('_')
		}
	}
	name.WriteByte('_')
	return name.String()
}

func digestAdapterDraft(dir string) (string, []string, int64, error) {
	var files []string
	var total int64
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == dir {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("adapter draft cannot contain symlinks")
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil || !filepath.IsLocal(relative) {
			return errors.New("adapter draft contains an invalid path")
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("adapter draft contains a non-regular file")
		}
		if len(files) >= maxAdapterFiles {
			return errors.New("adapter draft exceeds 512 files")
		}
		total += info.Size()
		if total > maxAdapterBytes {
			return errors.New("adapter draft exceeds 32 MiB")
		}
		files = append(files, filepath.ToSlash(relative))
		return nil
	})
	if err != nil {
		return "", nil, 0, err
	}
	sort.Strings(files)
	hash := sha256.New()
	for _, relative := range files {
		path := filepath.Join(dir, filepath.FromSlash(relative))
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", nil, 0, err
		}
		_, _ = io.WriteString(hash, relative)
		_, _ = hash.Write([]byte{0})
		_, _ = hash.Write(raw)
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil)), files, total, nil
}

func copyAdapterVersion(source, target string, files []string, total int64) error {
	base := filepath.Dir(target)
	if err := os.MkdirAll(base, 0700); err != nil {
		return err
	}
	temp, err := os.MkdirTemp(base, ".adapter-version-*")
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(temp)
		}
	}()
	var copied int64
	for _, relative := range files {
		sourcePath := filepath.Join(source, filepath.FromSlash(relative))
		targetPath := filepath.Join(temp, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
			return err
		}
		in, err := os.Open(sourcePath)
		if err != nil {
			return err
		}
		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			in.Close()
			return err
		}
		written, copyErr := io.Copy(out, in)
		copied += written
		err = errors.Join(copyErr, in.Close(), out.Sync(), out.Close())
		if err != nil || copied > total {
			return errors.New("adapter draft changed while it was copied")
		}
	}
	if err := os.Rename(temp, target); err != nil {
		if _, statErr := os.Stat(target); statErr == nil {
			_ = os.RemoveAll(temp)
			ok = true
			return nil
		}
		return err
	}
	ok = true
	return nil
}

func (r *Engine) openAdapterClient(ctx context.Context, id string, manifest adapterManifest, directory string) (*contest.Client, error) {
	if manifest.Command == "python-runtime" {
		manifest.Command = r.adapterPython()
	}
	stateDir := filepath.Join(r.P.Dir, "adapters", id, "state")
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	envValues := map[string]string{}
	for destination, source := range manifest.Secrets {
		resolution, err := settings.ResolveSecret(r.Config.Root, source)
		if err != nil {
			return nil, err
		}
		if resolution.Value == "" {
			return nil, fmt.Errorf("adapter credential %s is not configured", source)
		}
		envValues[destination] = resolution.Value
	}
	commandArgs := append([]string(nil), manifest.Args...)
	envValues["CTFAGENT_ADAPTER_ID"] = id
	envValues["CTFAGENT_ADAPTER_CODE_DIR"] = directory
	envValues["CTFAGENT_ADAPTER_STATE_DIR"] = stateDir
	envValues["PYTHONDONTWRITEBYTECODE"] = "1"
	return contest.Open(ctx, contest.Config{
		Command: manifest.Command, Args: commandArgs, WorkDir: directory, EnvValue: envValues,
	})
}

func lockAdapterVersion(dir string) error {
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		return os.Chmod(path, 0400)
	}); err != nil {
		return err
	}
	return nil
}

func (r *Engine) adapterPython() string {
	if r.Config.Tools.Runtime != nil && strings.TrimSpace(r.Config.Tools.Runtime.Python) != "" {
		return r.Config.Tools.Runtime.Python
	}
	return "python3"
}

func (r *Engine) activeAdapter(id string) (adapterRecord, bool, error) {
	var record adapterRecord
	var raw string
	var active int
	err := r.P.DB.QueryRow(`SELECT id,digest,directory,manifest,active,created_ms,activated_ms
 FROM project_adapters WHERE id=? AND active=1`, id).Scan(
		&record.ID, &record.Digest, &record.Directory, &raw, &active, &record.CreatedMS, &record.ActivatedMS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return record, false, nil
	}
	if err != nil {
		return record, false, err
	}
	if json.Unmarshal([]byte(raw), &record.Manifest) != nil {
		return record, false, errors.New("active adapter manifest is corrupt")
	}
	record.Active = active != 0
	record.Manifest.normalize(id)
	if err := record.Manifest.validate(id, r.Config.Root); err != nil {
		return record, false, err
	}
	if relative, err := filepath.Rel(r.P.Dir, record.Directory); err != nil || !filepath.IsLocal(relative) ||
		!strings.HasPrefix(filepath.ToSlash(relative), "adapters/") {
		return record, false, errors.New("active adapter directory is outside the project")
	}
	return record, true, nil
}

func (r *Engine) adapterPlatformKeys() []string {
	rows, err := r.P.DB.Query("SELECT id FROM project_adapters WHERE active=1 ORDER BY id")
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			out = append(out, settings.PlatformKey(settings.AccessAdapter, id))
		}
	}
	return out
}

func (r *Engine) PlatformKeys() []string {
	out := r.Config.PlatformKeys()
	out = append(out, r.adapterPlatformKeys()...)
	sort.Strings(out)
	return slices.Compact(out)
}

func (r *Engine) PlatformExists(key string) bool {
	kind, id := settings.SplitPlatformKey(key)
	if kind == settings.AccessAdapter {
		_, ok, err := r.activeAdapter(id)
		return err == nil && ok
	}
	return r.Config.PlatformExists(key)
}
