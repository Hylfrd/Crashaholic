// Package vpn stores project-local OpenVPN client configurations and manages
// a bounded, script-free OpenVPN client process.
package vpn

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

const maxConfigBytes = 1 << 20

// Summary is safe to return to a model: it contains no addresses, credentials
// or inline certificate material.
type Summary struct {
	SHA256          string `json:"sha256"`
	Bytes           int64  `json:"bytes"`
	Protocol        string `json:"protocol"`
	RemoteCount     int    `json:"remote_count"`
	CertificateAuth bool   `json:"certificate_auth"`
	TLSAuth         bool   `json:"tls_auth"`
}

var safeDirectives = map[string]bool{
	"auth": true, "auth-nocache": true, "bind": true, "block-outside-dns": true,
	"cipher": true, "client": true, "compat-mode": true, "connect-retry": true, "connect-retry-max": true,
	"connect-timeout": true, "data-ciphers": true, "data-ciphers-fallback": true,
	"dev": true, "dev-type": true, "dhcp-option": true, "dns": true, "explicit-exit-notify": true, "float": true,
	"fragment": true, "hand-window": true, "http-proxy": true, "ignore-unknown-option": true,
	"inactive": true, "keepalive": true, "key-direction": true, "mssfix": true,
	"mute": true, "nobind": true, "ping": true, "ping-exit": true, "ping-restart": true,
	"ping-timer-rem": true, "persist-key": true, "persist-tun": true, "proto": true, "pull": true, "pull-filter": true,
	"rcvbuf": true, "redirect-gateway": true, "register-dns": true, "remote": true,
	"remote-cert-eku": true, "remote-cert-tls": true, "remote-random": true,
	"remote-random-hostname": true, "reneg-sec": true, "resolv-retry": true,
	"route": true, "route-ipv6": true, "route-metric": true, "route-nopull": true,
	"sndbuf": true, "socket-flags": true, "socks-proxy": true, "tls-cipher": true,
	"tls-ciphersuites": true, "tls-client": true, "tls-version-max": true,
	"tls-version-min": true, "topology": true, "tun-mtu": true, "tun-mtu-extra": true,
	"verb": true, "verify-x509-name": true,
}

var allowedBlocks = map[string]bool{
	"ca": true, "cert": true, "key": true, "tls-auth": true, "tls-crypt": true, "tls-crypt-v2": true,
}

var dangerousDirectives = map[string]bool{
	"askpass": true, "auth-user-pass": true, "auth-user-pass-verify": true,
	"chroot": true, "client-connect": true, "client-disconnect": true,
	"config": true, "daemon": true, "dev-node": true, "down": true, "down-pre": true,
	"group": true, "ipchange": true, "iproute": true, "learn-address": true,
	"log": true, "log-append": true, "management": true, "management-client-user": true,
	"management-client-group": true, "plugin": true, "route-pre-down": true,
	"route-up": true, "script-security": true, "setenv": true, "tls-verify": true,
	"up": true, "user": true, "writepid": true,
}

type directive struct {
	name string
	line string
	args []string
}

type block struct {
	name    string
	content string
}

func parseConfig(raw []byte) (Summary, []byte, error) {
	if len(raw) == 0 || len(raw) > maxConfigBytes {
		return Summary{}, nil, errors.New("OpenVPN 配置为空或超过 1 MiB")
	}
	if strings.ContainsRune(string(raw), '\x00') {
		return Summary{}, nil, errors.New("OpenVPN 配置包含 NUL 字节")
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.TrimPrefix(text, "\ufeff")
	if strings.ContainsRune(text, '\r') {
		return Summary{}, nil, errors.New("OpenVPN 配置包含无效回车符")
	}
	var directives []directive
	var blocks []block
	blockNames := map[string]bool{}
	lines := strings.Split(text, "\n")
	for index := 0; index < len(lines); {
		line := strings.TrimSpace(lines[index])
		index++
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "<") {
			if !strings.HasPrefix(line, "<") || !strings.HasSuffix(line, ">") || strings.HasPrefix(line, "</") {
				return Summary{}, nil, errors.New("OpenVPN 配置包含无效的内联块")
			}
			name := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			if !allowedBlocks[name] {
				return Summary{}, nil, fmt.Errorf("OpenVPN 内联块 <%s> 不允许", name)
			}
			if blockNames[name] {
				return Summary{}, nil, fmt.Errorf("OpenVPN 内联块 <%s> 重复", name)
			}
			end := "</" + name + ">"
			var body []string
			found := false
			for index < len(lines) {
				part := strings.TrimSpace(lines[index])
				index++
				if strings.EqualFold(part, end) {
					found = true
					break
				}
				if strings.HasPrefix(part, "</") || len(part) > 16<<10 {
					return Summary{}, nil, errors.New("OpenVPN 内联块格式无效")
				}
				body = append(body, part)
			}
			if !found || strings.TrimSpace(strings.Join(body, "\n")) == "" {
				return Summary{}, nil, fmt.Errorf("OpenVPN 内联块 <%s> 未闭合或为空", name)
			}
			content := strings.Join(body, "\n")
			if err := validateBlock(name, content); err != nil {
				return Summary{}, nil, err
			}
			blockNames[name] = true
			blocks = append(blocks, block{name: name, content: content})
			continue
		}
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}
		name := strings.ToLower(parts[0])
		if dangerousDirectives[name] || name == "ca" || name == "cert" || name == "key" || name == "tls-auth" || name == "tls-crypt" || name == "tls-crypt-v2" {
			return Summary{}, nil, fmt.Errorf("OpenVPN 指令 %s 不允许，证书和密钥必须使用内联块", name)
		}
		if !safeDirectives[name] {
			return Summary{}, nil, fmt.Errorf("OpenVPN 指令 %s 不在安全白名单中", name)
		}
		if len(line) > 4096 {
			return Summary{}, nil, fmt.Errorf("OpenVPN 指令 %s 过长", name)
		}
		if (name == "remote" && len(parts) < 2) || (name == "proto" && len(parts) != 2) {
			return Summary{}, nil, fmt.Errorf("OpenVPN 指令 %s 参数无效", name)
		}
		directives = append(directives, directive{name: name, line: line, args: parts[1:]})
	}

	var hasClient, hasDev, hasProto, hasRemote, hasRemoteCheck bool
	remoteCount := 0
	protocol := ""
	for _, d := range directives {
		switch d.name {
		case "client", "tls-client":
			hasClient = true
		case "dev":
			hasDev = len(d.args) > 0
		case "proto":
			value := strings.ToLower(d.args[0])
			if !strings.HasPrefix(value, "udp") && !strings.HasPrefix(value, "tcp") {
				return Summary{}, nil, errors.New("OpenVPN proto 只支持 udp 或 tcp")
			}
			hasProto = true
			if protocol == "" {
				protocol = strings.TrimSuffix(strings.TrimSuffix(value, "-client"), "-server")
			}
		case "remote":
			hasRemote = true
			remoteCount++
		case "remote-cert-tls", "verify-x509-name":
			hasRemoteCheck = len(d.args) > 0
		}
	}
	for _, required := range []struct {
		ok    bool
		label string
	}{
		{hasClient, "client 或 tls-client"}, {hasDev, "dev"}, {hasProto, "proto"},
		{hasRemote, "remote"}, {hasRemoteCheck, "remote-cert-tls 或 verify-x509-name"},
		{blockNames["ca"], "<ca>"}, {blockNames["cert"], "<cert>"}, {blockNames["key"], "<key>"},
	} {
		if !required.ok {
			return Summary{}, nil, fmt.Errorf("OpenVPN 配置缺少 %s", required.label)
		}
	}
	if blockNames["tls-crypt"] && blockNames["tls-crypt-v2"] || blockNames["tls-auth"] && blockNames["tls-crypt"] || blockNames["tls-auth"] && blockNames["tls-crypt-v2"] {
		return Summary{}, nil, errors.New("OpenVPN 配置包含互斥的 TLS 控制通道密钥")
	}

	var out strings.Builder
	out.WriteString("# ctfagent project VPN client (validated)\n")
	for _, d := range directives {
		out.WriteString(d.line)
		out.WriteByte('\n')
	}
	for _, b := range blocks {
		out.WriteString("<" + b.name + ">\n")
		out.WriteString(b.content)
		if !strings.HasSuffix(b.content, "\n") {
			out.WriteByte('\n')
		}
		out.WriteString("</" + b.name + ">\n")
	}
	canonical := []byte(out.String())
	sum := sha256.Sum256(canonical)
	return Summary{
		SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(canonical)),
		Protocol: protocol, RemoteCount: remoteCount, CertificateAuth: true,
		TLSAuth: blockNames["tls-auth"] || blockNames["tls-crypt"] || blockNames["tls-crypt-v2"],
	}, canonical, nil
}

func validateBlock(name, content string) error {
	upper := strings.ToUpper(content)
	switch name {
	case "ca", "cert":
		if !strings.Contains(upper, "-----BEGIN CERTIFICATE-----") || !strings.Contains(upper, "-----END CERTIFICATE-----") {
			return fmt.Errorf("OpenVPN 内联块 <%s> 不是有效证书", name)
		}
	case "key":
		if strings.Contains(upper, "ENCRYPTED PRIVATE KEY") {
			return errors.New("OpenVPN 私钥带口令，后台自动接入不支持交互式口令")
		}
		valid := false
		for _, kind := range []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "OPENSSH PRIVATE KEY"} {
			if strings.Contains(upper, "-----BEGIN "+kind+"-----") && strings.Contains(upper, "-----END "+kind+"-----") {
				valid = true
				break
			}
		}
		if !valid {
			return errors.New("OpenVPN 内联块 <key> 不是受支持的私钥")
		}
	case "tls-auth", "tls-crypt", "tls-crypt-v2":
		if !strings.Contains(upper, "-----BEGIN OPENVPN STATIC KEY V1-----") || !strings.Contains(upper, "-----END OPENVPN STATIC KEY V1-----") {
			return fmt.Errorf("OpenVPN 内联块 <%s> 不是有效静态密钥", name)
		}
	}
	return nil
}

// IsConfigName recognizes the only attachment type accepted by vpn_import.
func IsConfigName(name string) bool {
	return strings.EqualFold(filepath.Ext(strings.TrimSpace(name)), ".ovpn")
}

func safeSourceName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	if name == "" || name == "." || len(name) > 255 || strings.ContainsAny(name, "\x00\r\n") {
		return "config.ovpn"
	}
	return name
}
