package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/Hylfrd/Crashaholic/internal/contest"
)

type platformProfilePreflight struct {
	Checked bool   `json:"checked"`
	Method  string `json:"method,omitempty"`
	Items   int    `json:"items,omitempty"`
	Note    string `json:"note,omitempty"`
}

// preflightPlatformProfile validates a candidate against the real service
// before it becomes active. Only the declared read-only snapshot operation is
// called; a failed candidate never replaces the current working profile.
func (r *Engine) preflightPlatformProfile(ctx context.Context, server string, profile contest.Profile) (platformProfilePreflight, error) {
	binding := profile.Bindings.Snapshot
	if binding == nil {
		return platformProfilePreflight{
			Checked: false,
			Note:    "profile 尚未绑定只读题目列表 snapshot；本次只完成静态校验，绑定后再保存或验证连接即可执行真实预检",
		}, nil
	}
	client, err := openProfileClient(r.platformAccessConfig(server), server, profile)
	if err != nil {
		return platformProfilePreflight{}, fmt.Errorf("无法执行平台只读预检：%w", err)
	}
	defer client.Close()
	callCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	items, err := collectSnapshotItems(callCtx, client, platformSourceBindingFromContest(binding))
	if err != nil {
		return platformProfilePreflight{}, err
	}
	return platformProfilePreflight{
		Checked: true, Method: binding.Method, Items: len(items),
		Note: "只读题目列表预检成功",
	}, nil
}

// inspectPlatformProfile returns the saved profile together with any
// validation problems. Main uses it to repair a profile that is currently
// rejected by runtime instead of being locked out of the bad object.
func (r *Engine) inspectPlatformProfile(server string) (contest.Profile, bool, string, error) {
	raw, found, err := r.readPlatformProfileRaw(server)
	if err != nil || !found {
		return contest.Profile{}, found, "", err
	}
	var profile contest.Profile
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		return contest.Profile{}, true, "platform profile JSON 无效：" + err.Error(), nil
	}
	profile.Normalize()
	var problems []string
	if err := profile.CanonicalizeHTTPAuth(); err != nil {
		problems = append(problems, err.Error())
	}
	if err := profile.Validate(); err != nil {
		problems = append(problems, err.Error())
	} else if err := validateProfileBindings(profile); err != nil {
		problems = append(problems, err.Error())
	}
	return profile, true, strings.Join(problems, "；"), nil
}

func (r *Engine) readPlatformProfileRaw(server string) ([]byte, bool, error) {
	path, err := r.globalPlatformProfilePath(server)
	if err != nil {
		return nil, false, err
	}
	if file, readErr := os.ReadFile(path); readErr == nil {
		return file, true, nil
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return nil, false, readErr
	}
	var raw string
	err = r.P.DB.QueryRow("SELECT profile FROM platform_profiles WHERE server=?", server).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return []byte(raw), true, nil
}
