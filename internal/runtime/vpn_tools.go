package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/norma/tool"
	vpnmanager "github.com/Hylfrd/Crashaholic/internal/vpn"
)

func (r *Engine) vpnTools() []tool.CoreTool {
	return []tool.CoreTool{
		spec("vpn_import", "把用户提供的 OpenVPN 客户端配置导入当前项目。只接受项目上传批次中的 .ovpn 文件，或 .incoming/ 下的项目相对路径；工具不会返回配置正文、私钥、证书、服务器地址或日志。导入会拒绝脚本、插件、management、外部密钥引用等危险指令，并重写为项目私有副本。", []field{
			{name: "upload_ref", optional: true, description: "Main 已持久化上传批次；与 path 二选一。"},
			{name: "file", optional: true, description: "upload_ref 中的 .ovpn 文件名；批次只有一个 .ovpn 时可省略。"},
			{name: "path", optional: true, description: "项目内 .incoming/ 下的受限相对路径；与 upload_ref 二选一，不能是绝对路径或包含 ..。"},
		}, func(a args) (any, error) {
			return r.importProjectVPN(a)
		}),
		spec("vpn_status", "查看当前项目 VPN 的脱敏状态：是否已配置、进程状态、是否完成隧道初始化、PID 和通用诊断。不会返回配置内容、地址、密钥或原始日志。", nil, func(args) (any, error) {
			return r.vpn.Status(), nil
		}),
		spec("vpn_start", "启动当前项目已导入的 OpenVPN 客户端并建立项目 VPN 链路。优先使用随项目打包的版本及私有动态库，缺失时回退系统 OpenVPN。仅在 Linux 可用；进程需要 root 或文件能力授予的 CAP_NET_ADMIN，ctfagent 不会自动 sudo。启动后可用 vpn_status 检查隧道是否完成初始化。", nil, func(args) (any, error) {
			return r.vpn.Start()
		}),
		spec("vpn_stop", "停止当前项目已启动的 OpenVPN 客户端。只终止 PID、启动指纹和项目配置路径都匹配的 openvpn 进程。", nil, func(args) (any, error) {
			return r.vpn.Stop()
		}),
	}
}

func (r *Engine) importProjectVPN(a args) (any, error) {
	ref := strings.TrimSpace(a["upload_ref"])
	rel := strings.TrimSpace(a["path"])
	if (ref == "") == (rel == "") {
		return nil, errors.New("vpn_import 需要且只能提供 upload_ref 或 path")
	}
	var sourcePath, sourceName string
	if ref != "" {
		main, err := r.P.Session(r.P.Info.MainID)
		if err != nil {
			return nil, err
		}
		files, err := r.P.Uploads(main, ref)
		if err != nil {
			return nil, err
		}
		selector := strings.TrimSpace(a["file"])
		var candidates []int
		for index, f := range files {
			if !r.isVPNConfigName(f.Name) {
				continue
			}
			if selector != "" && f.Name != selector {
				continue
			}
			candidates = append(candidates, index)
		}
		if selector != "" && !r.isVPNConfigName(selector) {
			return nil, errors.New("file 必须选择 .ovpn 配置")
		}
		if len(candidates) != 1 {
			return nil, errors.New("上传批次中必须唯一选择一个 .ovpn 配置")
		}
		chosen := files[candidates[0]]
		sourcePath, sourceName = chosen.Path, chosen.Name
	} else {
		normalized := filepath.Clean(filepath.FromSlash(rel))
		if !validPath(normalized) || normalized == "." || filepath.IsAbs(normalized) {
			return nil, errors.New("path 必须是项目内相对路径")
		}
		parts := strings.Split(filepath.ToSlash(normalized), "/")
		if len(parts) < 2 || parts[0] != ".incoming" || !r.isVPNConfigName(parts[len(parts)-1]) {
			return nil, errors.New("path 只允许 .incoming/ 下的 .ovpn 文件")
		}
		root, err := os.OpenRoot(r.P.Dir)
		if err != nil {
			return nil, err
		}
		info, statErr := root.Lstat(normalized)
		_ = root.Close()
		if statErr != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("VPN 配置不是可用的普通项目文件")
		}
		sourcePath, sourceName = filepath.Join(r.P.Dir, normalized), filepath.Base(normalized)
	}
	status, err := r.vpn.ImportFile(sourcePath, sourceName)
	if err != nil {
		return nil, err
	}
	if ref != "" {
		r.P.MarkUploadConsumed(ref)
	}
	return status, nil
}

func (r *Engine) isVPNConfigName(name string) bool {
	return vpnmanager.IsConfigName(name)
}
